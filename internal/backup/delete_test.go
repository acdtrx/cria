package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"cria/internal/format"
	"cria/internal/hubcache"
)

// The delete's fixtures: a GGUF repository whose Q8_0 is kept at two revisions
// that share one shard — the newer record points at the file the older one
// copied, as a backup after an update does — and whose Q4_K_M is kept at the
// newer one only.
const (
	q8Shared  = "Flash-Q8_0-00001-of-00002.gguf"
	q8Second  = "Flash-Q8_0-00002-of-00002.gguf"
	q4File    = "Flash-Q4_K_M.gguf"
	flashRepo = "models--org--Flash-GGUF"
)

func flashKept(w *jobWorld) *repoFolder {
	w.t.Helper()
	held := w.repo(flashRepo, criaFormat).main(revNew)
	shared := held.kept(revOld, q8Shared, 3000, verifiedEarly)
	held.kept(revOld, q8Second, 2000, verifiedEarly)
	held.alias(revNew, q8Shared, shared)
	held.kept(revNew, q8Second, 2100, verifiedLate)
	held.kept(revNew, q4File, 1500, verifiedLate)
	return held.save()
}

// planDelete plans one delete against the cache as it is now.
func (w *jobWorld) planDelete(target DeleteTarget) *DeletePlan {
	w.t.Helper()
	plan, err := w.jobs().PlanDelete(context.Background(), w.Dir, w.Cache, target)
	if err != nil {
		w.t.Fatalf("planning the delete of %s: %v", target, err)
	}
	return plan
}

// deleteNow plans and carries out one delete.
func (w *jobWorld) deleteNow(target DeleteTarget) (*DeletePlan, Deleted) {
	w.t.Helper()
	plan := w.planDelete(target)
	done, err := w.jobs().Delete(context.Background(), plan)
	if err != nil {
		w.t.Fatalf("deleting %s: %v", target, err)
	}
	return plan, done
}

func flashTarget(kind DeleteKind, label, rev string) DeleteTarget {
	return DeleteTarget{Repo: "org/Flash-GGUF", Type: hubcache.RepoModel, Kind: kind, Label: label, Revision: rev}
}

// Deleting an item's current copy removes its records and the files no other
// record points at; a file another record uses stays, and the confirmation's
// bytes are what came back.
func TestDeletingACurrentCopyKeepsWhatAnotherRecordUses(t *testing.T) {
	w := newJobWorld(t)
	flashKept(w)
	plan, done := w.deleteNow(flashTarget(DeleteCurrent, "Q8_0", revNew))

	held := filesUnder(t, filepath.Join(w.Dir, flashRepo))
	if _, kept := held["files/"+revOld+"/"+q8Shared]; !kept {
		t.Error("the shard the older copy's record still points at was removed")
	}
	if _, kept := held["files/"+revNew+"/"+q8Second]; kept {
		t.Error("the current copy's own shard is still there")
	}
	if plan.Bytes != 2100 || done.Reclaimed != 2100 {
		t.Errorf("the delete planned %d bytes and reclaimed %d, want the current copy's own shard, 2100", plan.Bytes, done.Reclaimed)
	}

	repo := repoIn(t, readFolder(t, w.folderTree), "org/Flash-GGUF")
	q8 := itemIn(t, repo, "Q8_0")
	if q8.Current.Revision != revOld || !q8.Current.Complete || len(q8.Older) != 0 {
		t.Errorf("Q8_0 reads %+v after its current copy went, want the older copy alone and whole", q8)
	}
	if q4 := itemIn(t, repo, "Q4_K_M"); !q4.Current.Complete {
		t.Errorf("the other quant was touched: %+v", q4.Current)
	}
}

// Deleting an older copy leaves the current one whole, the file they share
// included.
func TestDeletingAnOlderCopyLeavesTheCurrentWhole(t *testing.T) {
	w := newJobWorld(t)
	flashKept(w)
	_, done := w.deleteNow(flashTarget(DeleteOlder, "Q8_0", revOld))

	held := filesUnder(t, filepath.Join(w.Dir, flashRepo))
	if _, kept := held["files/"+revOld+"/"+q8Shared]; !kept {
		t.Error("the shard the current copy points at went with the older copy")
	}
	if _, kept := held["files/"+revOld+"/"+q8Second]; kept || done.Reclaimed != 2000 {
		t.Errorf("the older copy's own shard is still there (%v), or the reclaim is %d, want 2000", kept, done.Reclaimed)
	}
	q8 := itemIn(t, repoIn(t, readFolder(t, w.folderTree), "org/Flash-GGUF"), "Q8_0")
	if q8.Current.Revision != revNew || !q8.Current.Complete || len(q8.Older) != 0 {
		t.Errorf("Q8_0 reads %+v, want its current copy whole and no older one", q8)
	}
}

// Deleting a repository's last record removes its folder, what is left in
// partial/ with it; a repository delete removes every record.
func TestDeletingTheLastRecordRemovesTheFolder(t *testing.T) {
	w := newJobWorld(t)
	mlx := w.repo("models--org--Weights", criaFormat).main(revNew)
	mlx.kept(revNew, "model.safetensors", 4000, verifiedLate)
	mlx.kept(revNew, "config.json", 20, verifiedLate)
	mlx.save()
	write(t, filepath.Join(mlx.dir, partialDir, revNew, "tokenizer.json"), content("tok", 300))

	plan, done := w.deleteNow(DeleteTarget{Repo: "org/Weights", Type: hubcache.RepoModel, Kind: DeleteCurrent, Revision: revNew})
	if !plan.Whole || plan.Bytes != 4320 || done.Reclaimed != 4320 {
		t.Errorf("the last copy's delete planned whole=%v %d bytes, reclaimed %d; want the folder, 4320", plan.Whole, plan.Bytes, done.Reclaimed)
	}
	if _, err := os.Lstat(mlx.dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the repository's folder is still there: %v", err)
	}

	flashKept(w)
	w.deleteNow(DeleteTarget{Repo: "org/Flash-GGUF", Type: hubcache.RepoModel, Kind: DeleteRepo})
	if _, err := os.Lstat(filepath.Join(w.Dir, flashRepo)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the deleted repository's folder is still there: %v", err)
	}
}

// A repository folder that holds something cria does not recognise keeps it,
// and itself with it; the plan and the outcome both say so.
func TestARepositoryDeleteLeavesWhatItDoesNotRecognise(t *testing.T) {
	w := newJobWorld(t)
	held := flashKept(w)
	write(t, filepath.Join(held.dir, "notes.txt"), []byte("mine"))

	plan, done := w.deleteNow(DeleteTarget{Repo: "org/Flash-GGUF", Type: hubcache.RepoModel, Kind: DeleteRepo})
	if !slices.Equal(plan.Stays, []string{"notes.txt"}) || len(done.Stays) != 1 || !strings.Contains(done.Stays[0], "notes.txt") {
		t.Errorf("the plan says %q stays and the outcome %q, want notes.txt", plan.Stays, done.Stays)
	}
	left := filesUnder(t, held.dir)
	if len(left) != 1 || left["notes.txt"] == "" {
		t.Errorf("the folder holds %v after the delete, want notes.txt alone", left)
	}
}

// The confirmation says the only copy for a copy the cache does not hold
// whole at that revision, and nothing for one it does.
func TestTheOnlyCopyIsNamed(t *testing.T) {
	w := newJobWorld(t)
	flashKept(w)
	cached := w.cached(flashRepo).main(revNew)
	for _, name := range []string{q8Shared, q8Second} {
		cached.same(revNew, name, content(name, map[string]int{q8Shared: 3000, q8Second: 2100}[name]))
	}

	if only := w.planDelete(flashTarget(DeleteCurrent, "Q8_0", revNew)).Only; len(only) != 0 {
		t.Errorf("the cache holds Q8_0 whole at %s, yet the plan names %q as the only copy", revNew, only)
	}
	for _, test := range []struct {
		target DeleteTarget
		want   []string
	}{
		{flashTarget(DeleteCurrent, "Q4_K_M", revNew), []string{"org/Flash-GGUF:Q4_K_M at " + format.ShortRevision(revNew)}},
		{flashTarget(DeleteOlder, "Q8_0", revOld), []string{"org/Flash-GGUF:Q8_0 at " + format.ShortRevision(revOld)}},
		{DeleteTarget{Repo: "org/Flash-GGUF", Type: hubcache.RepoModel, Kind: DeleteRepo},
			[]string{"org/Flash-GGUF:Q4_K_M at " + format.ShortRevision(revNew), "org/Flash-GGUF:Q8_0 at " + format.ShortRevision(revOld)}},
	} {
		if only := w.planDelete(test.target).Only; !slices.Equal(only, test.want) {
			t.Errorf("%s: the plan names %q as the only copy, want %q", test.target, only, test.want)
		}
	}
}

// A delete refuses while a job works on the repository — at the plan and at
// the execute — and, as it takes the job's lock while it writes, while any job
// runs; a job cannot start while a delete writes.
func TestADeleteAndAJobExcludeEachOther(t *testing.T) {
	w := newJobWorld(t)
	flashKept(w)
	target := flashTarget(DeleteCurrent, "Q8_0", revNew)
	plan := w.planDelete(target)

	lock, busy, err := takeLock(w.Root)
	if err != nil || busy {
		t.Fatalf("cannot take the job's lock: %v %v", busy, err)
	}
	for _, test := range []struct {
		repo string
		says string
	}{
		{"org/Flash-GGUF", "the running backup job works on it"},
		{"org/Other-GGUF", "a delete from the backup waits for it to end"},
	} {
		job := &Job{Op: OpBackup, Started: time.Now(), Dir: w.Dir, Current: 0,
			Targets: []Target{{Repo: test.repo, Type: hubcache.RepoModel, Label: "Q8_0"}}}
		if err := writeRecord(w.Root, job); err != nil {
			t.Fatal(err)
		}
		if _, err := w.jobs().PlanDelete(context.Background(), w.Dir, w.Cache, target); err == nil || !strings.Contains(err.Error(), test.says) {
			t.Errorf("a plan while a job works on %s: %v, want %q", test.repo, err, test.says)
		}
		if _, err := w.jobs().Delete(context.Background(), plan); err == nil || !strings.Contains(err.Error(), test.says) {
			t.Errorf("a delete while a job works on %s: %v, want %q", test.repo, err, test.says)
		}
	}
	lock.Close()
	if held := filesUnder(t, filepath.Join(w.Dir, flashRepo)); len(held) != 5 {
		t.Errorf("a refused delete changed the folder: %v", held)
	}

	jobs := w.jobs()
	var started error
	jobs.interrupt = func(step string) error {
		if step == "records" {
			// The delete's hold on the locks outlives a collection, as the
			// job's must.
			for range 3 {
				runtime.GC()
				time.Sleep(10 * time.Millisecond)
			}
			_, started = w.jobs().Start(context.Background(), Request{Op: OpBackup, Dir: w.Dir, CacheRoot: w.Cache,
				Targets: []Target{{Repo: "org/Other-GGUF", Type: hubcache.RepoModel}}})
		}
		return nil
	}
	if _, err := jobs.Delete(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if started == nil || !strings.Contains(started.Error(), "a delete from the backup is running") {
		t.Errorf("a job started mid-delete: %v", started)
	}
	if status, _ := readStatus(w.Root); status.Running {
		t.Error("the delete's hold on the lock still reads as a job running")
	}
}

// Interrupted at any step, a delete leaves no record that points at a missing
// file: whatever it had done, every record left still counts.
func TestAnInterruptedDeleteLeavesNoRecordPointingAtAMissingFile(t *testing.T) {
	for _, target := range []DeleteTarget{
		flashTarget(DeleteCurrent, "Q8_0", revNew),
		flashTarget(DeleteOlder, "Q8_0", revOld),
		{Repo: "org/Flash-GGUF", Type: hubcache.RepoModel, Kind: DeleteRepo},
	} {
		for stop := 0; ; stop++ {
			w := newJobWorld(t)
			flashKept(w)
			write(t, filepath.Join(w.Dir, flashRepo, partialDir, revNew, q4File), content("p", 700))
			plan := w.planDelete(target)
			jobs, steps := w.jobs(), 0
			jobs.interrupt = func(string) error {
				if steps++; steps > stop {
					return errors.New("interrupted")
				}
				return nil
			}
			_, err := jobs.Delete(context.Background(), plan)

			folder := readFolder(t, w.folderTree)
			for _, repo := range folder.Repos {
				if repo.Err != nil {
					t.Errorf("%s, stopped after %d steps: the manifest no longer reads: %v", target, stop, repo.Err)
				}
				for _, unit := range repo.Items {
					for _, held := range unit.Copies() {
						for _, r := range held.Records {
							if !r.Counts() {
								t.Errorf("%s, stopped after %d steps: %s at %s: %s", target, stop, r.Path, held.Revision, r.Problem)
							}
						}
					}
				}
			}
			if err == nil {
				break
			}
		}
	}
}

// A manifest that changed since the plan in a way that changes what is removed
// refuses the delete, removing nothing.
func TestADeleteRefusesWhenTheBackupChanged(t *testing.T) {
	w := newJobWorld(t)
	held := flashKept(w)
	plan := w.planDelete(flashTarget(DeleteOlder, "Q8_0", revOld))

	// Another host backs up a revision whose record points at the shard the
	// plan would remove.
	second := held.records[1]
	held.alias(revMain, q8Second, second)
	held.save()
	before := filesUnder(t, held.dir)
	_, err := w.jobs().Delete(context.Background(), plan)
	var changed *ChangedError
	if !errors.As(err, &changed) {
		t.Fatalf("a delete against a changed manifest: %v, want it refused", err)
	}
	if after := filesUnder(t, held.dir); len(after) != len(before) {
		t.Errorf("a refused delete removed files: %v", after)
	}
}

// A manifest that cannot be read refuses the delete: it is the only record of
// what the files are.
func TestADeleteRefusesAnUnreadableManifest(t *testing.T) {
	w := newJobWorld(t)
	held := flashKept(w)
	held.writeRaw(manifestName, "{not json")
	_, err := w.jobs().PlanDelete(context.Background(), w.Dir, w.Cache, DeleteTarget{Repo: "org/Flash-GGUF", Type: hubcache.RepoModel, Kind: DeleteRepo})
	if err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Errorf("a delete over an unreadable manifest: %v", err)
	}
}

// Nothing outside the repository's folder is removed, a link is never followed,
// and a folder that leaves its volume mid-delete stops it there.
func TestADeleteStaysInsideTheFolder(t *testing.T) {
	w := newJobWorld(t)
	held := flashKept(w)
	outside := filepath.Join(t.TempDir(), "elsewhere")
	write(t, filepath.Join(outside, q4File), []byte("not the backup's"))
	revDir := filepath.Join(held.dir, filesDir, revMain)
	if err := os.Symlink(outside, revDir); err != nil {
		t.Fatal(err)
	}
	rec := held.kept(revNew, "Flash-Q2_K.gguf", 10, verifiedLate)
	rec["nas_rel"] = filesDir + "/" + revMain + "/" + q4File
	held.save()

	_, done := w.deleteNow(DeleteTarget{Repo: "org/Flash-GGUF", Type: hubcache.RepoModel, Kind: DeleteRepo})
	if data, err := os.ReadFile(filepath.Join(outside, q4File)); err != nil || string(data) != "not the backup's" {
		t.Errorf("the delete reached through a link: %v", err)
	}
	if !slices.ContainsFunc(done.Stays, func(s string) bool { return strings.Contains(s, "link") }) {
		t.Errorf("the outcome does not say the link stays: %q", done.Stays)
	}

	w = newJobWorld(t)
	held = flashKept(w)
	plan := w.planDelete(flashTarget(DeleteCurrent, "Q8_0", revNew))
	jobs := w.jobs()
	jobs.interrupt = func(step string) error {
		w.volume.Store(3)
		return nil
	}
	if _, err := jobs.Delete(context.Background(), plan); !errors.Is(err, errVolumeChanged) {
		t.Errorf("a delete whose folder left its volume: %v", err)
	}
	if _, kept := filesUnder(t, held.dir)["files/"+revNew+"/"+q8Second]; !kept {
		t.Error("a file was removed after the folder left its volume")
	}
}

// A record that does not count still keeps the file it names: "no remaining
// record points at it" is judged over every record, malformed ones included.
func TestAFileAMalformedRecordNamesStays(t *testing.T) {
	w := newJobWorld(t)
	held := flashKept(w)
	stray := held.alias(revMain, q8Second, held.records[1])
	stray["verified"] = "last tuesday"
	held.save()

	_, done := w.deleteNow(flashTarget(DeleteOlder, "Q8_0", revOld))
	if _, kept := filesUnder(t, held.dir)["files/"+revOld+"/"+q8Second]; !kept || done.Reclaimed != 0 {
		t.Errorf("the file a malformed record names was removed (kept %v, reclaimed %d)", kept, done.Reclaimed)
	}
}

// caseFolds says whether the disk under dir takes two names that differ only in
// case for one file, as APFS and SMB shares do by default.
func caseFolds(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, "CaseProbe")
	write(t, probe, []byte("probe"))
	defer os.Remove(probe)
	_, err := os.Lstat(filepath.Join(dir, "caseprobe"))
	return err == nil
}

// On a disk that folds case, a record whose location differs from another's
// only in case names the same file: deleting the other's copy keeps it.
func TestADeleteKeepsAFileARecordNamesInAnotherCase(t *testing.T) {
	w := newJobWorld(t)
	if !caseFolds(t, w.Dir) {
		t.Skip("the temp dir's disk is case-sensitive: two spellings are two files there, so this case cannot arise")
	}
	held := w.repo(flashRepo, criaFormat).main(revNew)
	older := held.kept(revOld, q4File, 1500, verifiedEarly)
	current := held.alias(revNew, q4File, older)
	current["nas_rel"] = filesDir + "/" + revOld + "/" + strings.ToLower(q4File)
	held.save()

	_, done := w.deleteNow(flashTarget(DeleteOlder, "Q4_K_M", revOld))
	q4 := itemIn(t, repoIn(t, readFolder(t, w.folderTree), "org/Flash-GGUF"), "Q4_K_M")
	if !q4.Current.Complete || done.Reclaimed != 0 {
		t.Errorf("the current copy reads %+v after the older copy went, reclaiming %d; want it whole and nothing reclaimed", q4.Current, done.Reclaimed)
	}
}

// A record whose file is a hard link to the file another record names keeps
// that file: one file, two names, and the bytes are not freed by either going.
func TestADeleteKeepsAFileHardLinkedUnderAnotherName(t *testing.T) {
	w := newJobWorld(t)
	held := w.repo(flashRepo, criaFormat).main(revNew)
	held.kept(revOld, q4File, 1500, verifiedEarly)
	current := held.kept(revNew, q4File, 1500, verifiedLate)
	older := filepath.Join(held.dir, filesDir, revOld, q4File)
	linked := filepath.Join(held.dir, filepath.FromSlash(current["nas_rel"].(string)))
	if err := os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(older, linked); err != nil {
		t.Fatal(err)
	}
	current["sha256"], current["blob"] = sha(content(q4File, 1500)), sha(content(q4File, 1500))
	held.save()

	plan, done := w.deleteNow(flashTarget(DeleteOlder, "Q4_K_M", revOld))
	if _, err := os.Lstat(older); err != nil || len(plan.Files) != 0 || done.Reclaimed != 0 {
		t.Errorf("the older name of a hard-linked file went (%v), planned %q, reclaimed %d", err, plan.Files, done.Reclaimed)
	}
}

// Whether a copy is the only one is judged on the cache as it is when the plan
// is made: a quant deleted from the cache a moment ago — which the asking
// frame's last walk still holds — leaves its backup copy the only one.
func TestTheOnlyCopyIsJudgedOnTheCacheAsItIsNow(t *testing.T) {
	w := newJobWorld(t)
	flashKept(w)
	cached := w.cached(flashRepo).main(revNew)
	cached.same(revNew, q4File, content(q4File, 1500))
	target := flashTarget(DeleteCurrent, "Q4_K_M", revNew)
	if only := w.planDelete(target).Only; len(only) != 0 {
		t.Fatalf("the cache holds Q4_K_M whole, yet the plan names %q as the only copy", only)
	}

	w.deleteFromCache("org/Flash-GGUF", "Q4_K_M")
	if only := w.planDelete(target).Only; !slices.Equal(only, []string{"org/Flash-GGUF:Q4_K_M at " + format.ShortRevision(revNew)}) {
		t.Errorf("after the cache's copy went the plan names %q as the only copy", only)
	}
}

// A remaining record whose file cria cannot look at — reached through a linked
// folder, or under a folder it may not read — may be the very file the delete
// plans under another name: the delete refuses, naming it, and removes nothing.
func TestADeleteRefusesWhenARemainingRecordCannotBeLookedAt(t *testing.T) {
	for _, test := range []struct {
		name   string
		bend   func(t *testing.T, held *repoFolder, current map[string]any)
		undo   func(held *repoFolder)
		reason string
	}{
		{"a linked folder", func(t *testing.T, held *repoFolder, current map[string]any) {
			if err := os.Symlink(revOld, filepath.Join(held.dir, filesDir, revMain)); err != nil {
				t.Fatal(err)
			}
			current["nas_rel"] = filesDir + "/" + revMain + "/" + q4File
		}, func(*repoFolder) {}, "link"},
		{"an unreadable folder", func(t *testing.T, held *repoFolder, current map[string]any) {
			if os.Geteuid() == 0 {
				t.Skip("root reads a folder whatever its mode")
			}
			current["nas_rel"] = filesDir + "/" + revMain + "/" + q4File
			dir := filepath.Join(held.dir, filesDir, revMain)
			write(t, filepath.Join(dir, q4File), content(q4File, 1500))
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
		}, func(held *repoFolder) { _ = os.Chmod(filepath.Join(held.dir, filesDir, revMain), 0o755) }, "permission denied"},
		// A malformed record is never looked at as a copy, yet keeps its file all
		// the same: the unreadable folder refuses the delete through it too.
		{"an unreadable folder, by a malformed record", func(t *testing.T, held *repoFolder, current map[string]any) {
			if os.Geteuid() == 0 {
				t.Skip("root reads a folder whatever its mode")
			}
			current["nas_rel"], current["verified"] = filesDir+"/"+revMain+"/"+q4File, "last tuesday"
			dir := filepath.Join(held.dir, filesDir, revMain)
			write(t, filepath.Join(dir, q4File), content(q4File, 1500))
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
		}, func(held *repoFolder) { _ = os.Chmod(filepath.Join(held.dir, filesDir, revMain), 0o755) }, "permission denied"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newJobWorld(t)
			held := w.repo(flashRepo, criaFormat).main(revNew)
			older := held.kept(revOld, q4File, 1500, verifiedEarly)
			current := held.alias(revNew, q4File, older)
			test.bend(t, held, current)
			defer test.undo(held)
			held.save()

			_, err := w.jobs().PlanDelete(context.Background(), w.Dir, w.Cache, flashTarget(DeleteOlder, "Q4_K_M", revOld))
			if err == nil || !strings.Contains(err.Error(), "cannot look at") || !strings.Contains(err.Error(), revMain+"/"+q4File) || !strings.Contains(err.Error(), test.reason) {
				t.Errorf("the plan: %v, want a refusal naming the record it cannot look at", err)
			}
			if _, err := os.Lstat(filepath.Join(held.dir, filesDir, revOld, q4File)); err != nil {
				t.Errorf("the planned file went: %v", err)
			}
		})
	}
}
