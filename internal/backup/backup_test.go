package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"cria/internal/hubcache"
)

// A folder is usable only when it exists, is a directory, and is on another
// volume than the hub cache: an unmounted share leaves its mount point behind on
// the system disk, and the volume is what tells the two apart
// (docs/specs/BACKUP.md, The folder).
func TestCheckRefusesWhatCannotBeTheBackup(t *testing.T) {
	tree := newFolderTree(t)
	notADir := filepath.Join(tree.Dir, "a-file")
	write(t, notADir, []byte("x"))
	onCache := filepath.Join(tree.Cache, "backup")
	mkdir(t, onCache)

	for _, test := range []struct {
		name   string
		dir    string
		cache  string
		reason Reason
		usable bool
	}{
		{name: "a mounted folder on another volume", dir: tree.Dir, cache: tree.Cache, usable: true},
		{name: "a cache not created yet is judged by the folder above it", dir: tree.Dir, cache: filepath.Join(tree.Cache, "not", "yet"), usable: true},
		{name: "a missing folder", dir: filepath.Join(tree.Dir, "gone"), cache: tree.Cache, reason: NotMounted},
		{name: "a file", dir: notADir, cache: tree.Cache, reason: NotMounted},
		{name: "a folder on the cache's own disk", dir: onCache, cache: tree.Cache, reason: OnCacheDisk},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := Check(context.Background(), test.dir, test.cache, tree.disk())
			if test.usable {
				if err != nil {
					t.Fatalf("Check refused a usable folder: %v", err)
				}
				return
			}
			var unusable *UnusableError
			if !errors.As(err, &unusable) {
				t.Fatalf("Check answered %v, want an *UnusableError", err)
			}
			if unusable.Reason != test.reason {
				t.Errorf("the reason is %v, want %v (%v)", unusable.Reason, test.reason, err)
			}
			if _, readErr := Read(context.Background(), test.dir, test.cache, tree.disk()); !errors.As(readErr, &unusable) {
				t.Errorf("Read answered %v for an unusable folder, want the same refusal", readErr)
			}
		})
	}
}

// The words the spec reports an unusable folder in: not mounted, or on the
// cache's own disk.
func TestUnusableFoldersAreReportedInTheSpecsWords(t *testing.T) {
	mounted := &UnusableError{Dir: "/Volumes/models", Reason: NotMounted, Detail: "it does not exist"}
	if !strings.Contains(mounted.Error(), "not mounted") {
		t.Errorf("%q does not say not mounted", mounted.Error())
	}
	same := &UnusableError{Dir: "/Volumes/models", Reason: OnCacheDisk, Cache: "/Users/u/.cache/huggingface/hub"}
	if !strings.Contains(same.Error(), "on the cache's own disk") {
		t.Errorf("%q does not say it is on the cache's own disk", same.Error())
	}
}

// A format-1 manifest as the script writes it — the shared store's links, the
// store path, its .refs lines, the trees and modes tables — lists every item
// with its size and verified date; the store fields are read past.
func TestReadListsAScriptManifest(t *testing.T) {
	tree := newFolderTree(t)
	repo := tree.repo("models--unsloth--Fake-GGUF", scriptFormat).main(revNew)
	shard1 := repo.kept(revOld, "UD-Q2_K_XL/Fake-UD-Q2_K_XL-00001-of-00002.gguf", 3000, verifiedEarly)
	repo.kept(revOld, "UD-Q2_K_XL/Fake-UD-Q2_K_XL-00002-of-00002.gguf", 2000, verifiedEarly)
	repo.alias(revNew, "UD-Q2_K_XL/Fake-UD-Q2_K_XL-00001-of-00002.gguf", shard1)
	repo.kept(revNew, "UD-Q2_K_XL/Fake-UD-Q2_K_XL-00002-of-00002.gguf", 2100, verifiedLate)
	repo.kept(revNew, "Fake-Q8_0.gguf", 5000, verifiedLate)
	repo.kept(revNew, "README.md", 100, verifiedLate)
	repo.save()

	folder := readFolder(t, tree)
	read := repoIn(t, folder, "unsloth/Fake-GGUF")
	if read.Err != nil {
		t.Fatalf("the manifest did not read: %v", read.Err)
	}
	if read.Kind != hubcache.KindGGUF || read.Type != hubcache.RepoModel {
		t.Errorf("the repository reads as %s %s, want a gguf model", read.Kind, read.Type)
	}

	var labels []string
	for _, i := range read.Items {
		labels = append(labels, i.Label)
	}
	if want := []string{"Q8_0", "UD-Q2_K_XL"}; !reflect.DeepEqual(labels, want) {
		t.Fatalf("the items are %q, want %q — the README belongs to no quant", labels, want)
	}

	q2 := itemIn(t, read, "UD-Q2_K_XL")
	if q2.Current.Revision != revNew || !q2.Current.Complete || q2.Current.Bytes != 5100 {
		t.Errorf("UD-Q2_K_XL's current copy is %s complete=%v %d bytes, want %s complete 5100 bytes",
			q2.Current.Revision, q2.Current.Complete, q2.Current.Bytes, revNew)
	}
	// Its first shard's record took the stamp of the copy it points at, so the
	// copy as a whole was last verified then.
	if want, _ := time.Parse(time.RFC3339, verifiedEarly); !q2.Current.Verified.Equal(want) {
		t.Errorf("UD-Q2_K_XL was verified %v, want %v", q2.Current.Verified, want)
	}
	if len(q2.Older) != 1 || q2.Older[0].Revision != revOld || !q2.Older[0].Complete || q2.Older[0].Bytes != 5000 {
		t.Errorf("UD-Q2_K_XL's older copies are %+v, want the old revision's whole", q2.Older)
	}
	if q8 := itemIn(t, read, "Q8_0"); q8.Current.Bytes != 5000 || len(q8.Older) != 0 {
		t.Errorf("Q8_0 reads %d bytes with %d older copies, want 5000 and none", q8.Current.Bytes, len(q8.Older))
	}

	// The folder's total is what is on disk: the shard both revisions share is
	// there once.
	if want := int64(3000 + 2000 + 2100 + 5000 + 100); folder.Bytes != want || read.Bytes != want {
		t.Errorf("the folder holds %d bytes and the repository %d, want %d", folder.Bytes, read.Bytes, want)
	}
	if folder.Free != 7<<40 {
		t.Errorf("the free space reads %d, want the volume's", folder.Free)
	}
}

// A format-2 manifest — cria's own — reads the same way, and an MLX repository
// is one unit, its kind judged off its config.json the way the walk judges a
// cached one.
func TestReadListsACriaManifest(t *testing.T) {
	tree := newFolderTree(t)
	repo := tree.repo("models--mlx-community--Fake-4bit", criaFormat).main(revMain)
	repo.kept(revMain, "model.safetensors", 4000, verifiedLate)
	config := repo.kept(revMain, "config.json", 10, verifiedLate)
	data := []byte(`{"quantization":{"bits":4}}`)
	write(t, filepath.Join(repo.dir, filepath.FromSlash(config["nas_rel"].(string))), data)
	config["size"], config["sha256"], config["blob"] = len(data), sha(data), sha(data)
	repo.save()

	read := repoIn(t, readFolder(t, tree), "mlx-community/Fake-4bit")
	if read.Err != nil {
		t.Fatalf("the manifest did not read: %v", read.Err)
	}
	if read.Kind != hubcache.KindMLX {
		t.Errorf("the repository reads as %s, want mlx", read.Kind)
	}
	if len(read.Items) != 1 || read.Items[0].Label != "" {
		t.Fatalf("an MLX repository reads as %d items, want one standing for it whole", len(read.Items))
	}
	if whole := read.Items[0].Current; !whole.Complete || whole.Revision != revMain || len(whole.Records) != 2 {
		t.Errorf("the repository's copy is %+v, want both files complete at %s", whole, revMain)
	}
}

// The current copy is the revision refs/main names when it holds the item, and
// otherwise the most recently verified revision that does — the case where
// refs/main moved on to a revision that never held this quant included.
func TestTheCurrentCopyFollowsTheSpecsRule(t *testing.T) {
	tree := newFolderTree(t)
	// refs/main names the older revision, so the newer one is the older copy.
	pinned := tree.repo("models--org--Pinned-GGUF", criaFormat).main(revOld)
	pinned.kept(revOld, "Pinned-Q4_K_M.gguf", 1000, verifiedEarly)
	pinned.kept(revNew, "Pinned-Q4_K_M.gguf", 1100, verifiedLate)
	pinned.save()
	// refs/main names a revision that holds only Q8: Q4's current copy is the
	// most recently verified of the two revisions that hold it.
	moved := tree.repo("models--org--Moved-GGUF", criaFormat).main(revMain)
	moved.kept(revMain, "Moved-Q8_0.gguf", 2000, verifiedLate)
	moved.kept(revOld, "Moved-Q4_K_M.gguf", 1000, verifiedEarly)
	moved.kept(revNew, "Moved-Q4_K_M.gguf", 1100, verifiedLate)
	moved.save()
	// Two revisions verified at the same second — the second's record points at
	// the first's file and took its stamp: the one the manifest lists later wins,
	// whatever the revisions' names.
	tied := tree.repo("models--org--Tied-GGUF", criaFormat).main(revMain)
	tied.kept(revMain, "Tied-Q8_0.gguf", 2000, verifiedLate)
	first := tied.kept(revOld, "Tied-Q4_K_M.gguf", 1000, verifiedLate)
	tied.alias(revNew, "Tied-Q4_K_M.gguf", first)
	tied.save()

	folder := readFolder(t, tree)
	for _, test := range []struct {
		repo, label, current, older string
	}{
		{"org/Pinned-GGUF", "Q4_K_M", revOld, revNew},
		{"org/Moved-GGUF", "Q4_K_M", revNew, revOld},
		{"org/Tied-GGUF", "Q4_K_M", revNew, revOld},
	} {
		unit := itemIn(t, repoIn(t, folder, test.repo), test.label)
		if unit.Current.Revision != test.current {
			t.Errorf("%s:%s's current copy is %s, want %s", test.repo, test.label, unit.Current.Revision, test.current)
		}
		if len(unit.Older) != 1 || unit.Older[0].Revision != test.older {
			t.Errorf("%s:%s's older copies are %v, want %s", test.repo, test.label, unit.Older, test.older)
		}
	}
}

// A record counts as a copy only while its file is there at the recorded size
// and it is verified; a script record carrying a note copied bytes that were
// already damaged. Any of them leaves its item incomplete, never backed up.
func TestARecordThatIsNoCopyLeavesItsItemIncomplete(t *testing.T) {
	tree := newFolderTree(t)
	repo := tree.repo("models--org--Broken-GGUF", scriptFormat).main(revMain)

	repo.kept(revMain, "Broken-Q2_K.gguf", 1000, verifiedLate)
	if err := os.Remove(filepath.Join(repo.dir, filesDir, revMain, "Broken-Q2_K.gguf")); err != nil {
		t.Fatal(err)
	}
	repo.kept(revMain, "Broken-Q3_K_M.gguf", 1000, verifiedLate)["size"] = 999
	repo.kept(revMain, "Broken-Q4_K_M.gguf", 1000, "")
	repo.kept(revMain, "Broken-Q5_K_M.gguf", 1000, verifiedLate)["note"] = "local file does not match the hash in its name; copied as it is"
	repo.kept(revMain, "Broken-Q6_K-00001-of-00002.gguf", 1000, verifiedLate)
	repo.kept(revMain, "Broken-Q8_0.gguf", 1000, verifiedLate)
	repo.save()

	read := repoIn(t, readFolder(t, tree), "org/Broken-GGUF")
	for _, test := range []struct {
		label, problem string
	}{
		{"Q2_K", "missing"},
		{"Q3_K_M", "the record says"},
		{"Q4_K_M", "never read back"},
		{"Q5_K_M", "damaged"},
		{"Q6_K", ""}, // its records count; its shard series does not
	} {
		unit := itemIn(t, read, test.label)
		if unit.Current.Complete {
			t.Errorf("%s reads as complete, want incomplete", test.label)
		}
		if got := unit.Current.Records[0].Problem; !strings.Contains(got, test.problem) || (test.problem == "" && got != "") {
			t.Errorf("%s's record reads %q, want it to say %q", test.label, got, test.problem)
		}
	}
	if unit := itemIn(t, read, "Q4_K_M"); !unit.Current.Verified.IsZero() {
		t.Errorf("an item with an unverified record carries the verified date %v", unit.Current.Verified)
	}
	if unit := itemIn(t, read, "Q8_0"); !unit.Current.Complete {
		t.Errorf("the one sound item reads as incomplete: %+v", unit.Current.Records)
	}
}

// An unreadable manifest.json falls back to manifest.json.prev; with neither
// readable the repository is reported as unreadable, and the others still list.
// A folder holding finished copies and no manifest at all is unreadable too:
// nothing says what those files are.
func TestAnUnreadableManifestFallsBackAndCostsOnlyItsRepository(t *testing.T) {
	tree := newFolderTree(t)

	fallback := tree.repo("models--org--Fallback-GGUF", criaFormat).main(revMain)
	fallback.kept(revMain, "Fallback-Q4_K_M.gguf", 1000, verifiedLate)
	fallback.manifest = manifestPrevName
	fallback.save()
	fallback.writeRaw(manifestName, `{"format": 2, "repo": "models--org--Fall`)

	tree.repo("models--org--Lost-GGUF", criaFormat).
		writeRaw(manifestName, "not json").
		writeRaw(manifestPrevName, `{"format": 3, "repo": "models--org--Lost-GGUF", "files": []}`)

	orphan := tree.repo("models--org--Orphan-GGUF", criaFormat)
	orphan.kept(revMain, "Orphan-Q4_K_M.gguf", 1000, verifiedLate)

	climbing := tree.repo("models--org--Climbing-GGUF", criaFormat)
	climbing.kept(revMain, "Climbing-Q4_K_M.gguf", 1000, verifiedLate)["path"] = "../../escape.gguf"
	climbing.save()

	sound := tree.repo("models--org--Sound-GGUF", criaFormat).main(revMain)
	sound.kept(revMain, "Sound-Q4_K_M.gguf", 1000, verifiedLate)
	sound.save()

	// Something that is no repository at all: a folder cria never wrote.
	mkdir(t, filepath.Join(tree.Dir, "models--org--Empty-GGUF", partialDir))
	mkdir(t, filepath.Join(tree.Dir, "photos"))

	folder := readFolder(t, tree)
	var ids []string
	for _, repo := range folder.Repos {
		ids = append(ids, repo.ID)
	}
	if want := []string{"org/Climbing-GGUF", "org/Fallback-GGUF", "org/Lost-GGUF", "org/Orphan-GGUF", "org/Sound-GGUF"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("the read lists %q, want %q", ids, want)
	}

	if read := repoIn(t, folder, "org/Fallback-GGUF"); read.Err != nil || !read.FromPrev || len(read.Items) != 1 {
		t.Errorf("the repository with a good second copy reads err=%v fromPrev=%v items=%d, want it read from manifest.json.prev",
			read.Err, read.FromPrev, len(read.Items))
	}
	for _, test := range []struct{ id, says string }{
		{"org/Lost-GGUF", "format 3"},
		{"org/Orphan-GGUF", "no manifest.json"},
		{"org/Climbing-GGUF", "not a plain relative path"},
	} {
		read := repoIn(t, folder, test.id)
		if read.Err == nil || !strings.Contains(read.Err.Error(), test.says) {
			t.Errorf("%s reads err=%v, want it unreadable saying %q", test.id, read.Err, test.says)
		}
		if len(read.Items) != 0 {
			t.Errorf("%s is unreadable and still lists items", test.id)
		}
	}
	if read := repoIn(t, folder, "org/Sound-GGUF"); read.Err != nil || !itemIn(t, read, "Q4_K_M").Current.Complete {
		t.Errorf("a sound repository beside unreadable ones did not read whole: %v", read.Err)
	}
}

// No read path writes: the folder's tree is identical before and after a read,
// the unreadable manifests included.
func TestReadingTheFolderWritesNothing(t *testing.T) {
	tree := newFolderTree(t)
	repo := tree.repo("models--unsloth--Fake-GGUF", scriptFormat).main(revNew)
	repo.kept(revNew, "Fake-Q8_0.gguf", 5000, verifiedLate)
	repo.kept(revOld, "Fake-Q8_0.gguf", 4000, "")
	repo.save()
	tree.repo("models--org--Lost-GGUF", criaFormat).writeRaw(manifestName, "not json")
	mkdir(t, filepath.Join(tree.Dir, "models--unsloth--Fake-GGUF", partialDir, revNew))
	// The fallback: manifest.json unreadable, its second copy read instead.
	fallback := tree.repo("models--org--Fallback-GGUF", criaFormat).main(revMain)
	fallback.kept(revMain, "Fallback-Q4_K_M.gguf", 1000, verifiedLate)
	fallback.manifest = manifestPrevName
	fallback.save()
	fallback.writeRaw(manifestName, `{"format": 2, "repo": "models--org--Fall`)

	before := snapshotTree(t, tree.Dir)
	if read := repoIn(t, readFolder(t, tree), "org/Fallback-GGUF"); !read.FromPrev {
		t.Fatal("the fallback fixture was not read from manifest.json.prev")
	}
	if after := snapshotTree(t, tree.Dir); !reflect.DeepEqual(before, after) {
		t.Errorf("reading the folder changed it:\nbefore %v\nafter  %v", before, after)
	}
}

// A folder inside one repository that cannot be listed costs that repository
// alone: it is listed as unreadable, and the others still are. Only the backup
// folder itself, and its free space, fail the whole read.
func TestAnUnreadableSubfolderCostsOnlyItsRepository(t *testing.T) {
	tree := newFolderTree(t)
	locked := tree.repo("models--org--Locked-GGUF", criaFormat).main(revMain)
	locked.kept(revMain, "Locked-Q4_K_M.gguf", 1000, verifiedLate)
	locked.save()
	partial := filepath.Join(locked.dir, partialDir, revMain)
	write(t, filepath.Join(partial, "Locked-Q8_0.gguf"), content("partial", 10))
	if err := os.Chmod(partial, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(partial, 0o755) })

	sound := tree.repo("models--org--Sound-GGUF", criaFormat).main(revMain)
	sound.kept(revMain, "Sound-Q4_K_M.gguf", 1000, verifiedLate)
	sound.save()

	folder := readFolder(t, tree)
	if read := repoIn(t, folder, "org/Locked-GGUF"); read.Err == nil || len(read.Items) != 0 {
		t.Errorf("a repository with a folder that cannot be listed reads err=%v with %d items, want it unreadable", read.Err, len(read.Items))
	}
	if read := repoIn(t, folder, "org/Sound-GGUF"); read.Err != nil || !itemIn(t, read, "Q4_K_M").Current.Complete {
		t.Errorf("the sound repository beside it did not read whole: %v", read.Err)
	}
}

// The script saves the manifest before the first finished copy, so an
// interrupted first backup leaves a manifest with no records and bytes in
// partial/. It is a repository of the folder all the same: listed, with what it
// occupies, and no item.
func TestAFirstBackupWithNoFinishedCopyIsListed(t *testing.T) {
	tree := newFolderTree(t)
	started := tree.repo("models--org--Started-GGUF", scriptFormat).main(revMain)
	started.save()
	write(t, filepath.Join(started.dir, partialDir, revMain, "Started-Q4_K_M.gguf"), content("partial", 700))

	folder := readFolder(t, tree)
	read := repoIn(t, folder, "org/Started-GGUF")
	if read.Err != nil || len(read.Items) != 0 || read.Bytes != 700 {
		t.Errorf("the started repository reads err=%v items=%d bytes=%d, want no item and its 700 bytes", read.Err, len(read.Items), read.Bytes)
	}
	if folder.Bytes != 700 {
		t.Errorf("the folder holds %d bytes, want the partial copy's 700", folder.Bytes)
	}
}

// A record whose nas_rel climbs out of files/ is malformed, and the location it
// states is not kept: nothing downstream may act on it.
func TestAClimbingLocationIsNeverKept(t *testing.T) {
	tree := newFolderTree(t)
	repo := tree.repo("models--org--Climbing-GGUF", criaFormat).main(revMain)
	repo.kept(revMain, "Climbing-Q4_K_M.gguf", 1000, verifiedLate)["nas_rel"] = "files/../../../etc/passwd"
	repo.kept(revMain, "Climbing-Q8_0.gguf", 1000, verifiedLate)["size"] = "big"
	repo.save()

	read := repoIn(t, readFolder(t, tree), "org/Climbing-GGUF")
	for _, label := range []string{"Q4_K_M", "Q8_0"} {
		r := itemIn(t, read, label).Current.Records[0]
		if r.Location != "" || r.Counts() || !strings.Contains(r.Problem, "is not one a backup writes") {
			t.Errorf("%s's malformed record reads location %q problem %q, want no location and the malformed field named", label, r.Location, r.Problem)
		}
	}
}

// Nothing under a repository folder is followed through a link: a folder of
// finished copies that is a link reads as no copy, and a manifest that is a link
// is not read.
func TestLinksInARepositoryFolderAreNeverFollowed(t *testing.T) {
	tree := newFolderTree(t)
	elsewhere := filepath.Join(filepath.Dir(tree.Dir), "elsewhere")
	data := content("Linked-Q4_K_M.gguf", 1000)
	write(t, filepath.Join(elsewhere, "Linked-Q4_K_M.gguf"), data)

	linked := tree.repo("models--org--Linked-GGUF", criaFormat).main(revMain)
	linked.record(revMain, "Linked-Q4_K_M.gguf", data, filesDir+"/"+revMain+"/Linked-Q4_K_M.gguf", verifiedLate)
	linked.save()
	mkdir(t, filepath.Join(linked.dir, filesDir))
	if err := os.Symlink(elsewhere, filepath.Join(linked.dir, filesDir, revMain)); err != nil {
		t.Fatal(err)
	}

	pointed := tree.repo("models--org--Pointed-GGUF", criaFormat)
	if err := os.Symlink(filepath.Join(linked.dir, manifestName), filepath.Join(pointed.dir, manifestName)); err != nil {
		t.Fatal(err)
	}

	folder := readFolder(t, tree)
	r := itemIn(t, repoIn(t, folder, "org/Linked-GGUF"), "Q4_K_M").Current.Records[0]
	if r.Counts() || !strings.Contains(r.Problem, "link") {
		t.Errorf("a copy reached through a linked folder reads problem %q, want it to count as no copy", r.Problem)
	}
	if read := repoIn(t, folder, "org/Pointed-GGUF"); read.Err == nil || len(read.Items) != 0 {
		t.Errorf("a manifest that is a link was read: err=%v items=%d", read.Err, len(read.Items))
	}
}
