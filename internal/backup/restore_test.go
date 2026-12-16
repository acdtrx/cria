package backup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"cria/internal/config"
	"cria/internal/hubcache"
)

// cachedNow is the cache as the walk reads it now.
func (w *jobWorld) cachedNow() *hubcache.Cache {
	w.t.Helper()
	cache, err := hubcache.Read(w.Cache)
	if err != nil {
		w.t.Fatalf("reading the cache: %v", err)
	}
	return cache
}

// cachedRepoOf is one repository as the walk reads it now, if the cache holds it.
func (w *jobWorld) cachedRepoOf(id string) (*hubcache.Repo, bool) {
	w.t.Helper()
	return w.cachedNow().Repo(id)
}

// deleteFromCache deletes a quant — or, with an empty one, a repository —
// through cria's own delete path, the one the cache view takes.
func (w *jobWorld) deleteFromCache(id, quant string) {
	w.t.Helper()
	repo, found := w.cachedRepoOf(id)
	if !found {
		w.t.Fatalf("the cache holds no %s to delete", id)
	}
	var plan *hubcache.Plan
	var err error
	if quant == "" {
		plan, err = hubcache.PlanRepo(repo, nil)
	} else {
		plan, err = hubcache.PlanQuant(repo, quant, nil)
	}
	if err != nil {
		w.t.Fatalf("planning the delete of %s %s: %v", id, quant, err)
	}
	if _, err := hubcache.Execute(context.Background(), plan, nil, ""); err != nil {
		w.t.Fatalf("deleting %s %s: %v", id, quant, err)
	}
}

// flashBackedUp is a cache that held org/Flash-GGUF's Q8_0, in two shards, at
// revNew, backed up and then deleted from the cache.
func flashBackedUp(t *testing.T) (*jobWorld, [][]byte) {
	t.Helper()
	w := newJobWorld(t)
	repo := w.cached("models--org--Flash-GGUF").main(revNew)
	shards := [][]byte{
		repo.file(revNew, "Flash-Q8_0-00001-of-00002.gguf", 5000),
		repo.file(revNew, "Flash-Q8_0-00002-of-00002.gguf", 3000),
	}
	if job := w.backup("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
		t.Fatalf("the backup ended %s:\n%s", job.Outcome, outcomes(job))
	}
	w.deleteFromCache("org/Flash-GGUF", "Q8_0")
	if _, found := w.cachedRepoOf("org/Flash-GGUF"); found {
		t.Fatal("the delete left the repository in the cache")
	}
	return w, shards
}

// Restoring a quant into a cache that lacks it leaves it complete at the
// backed-up revision as the walk reads it — real files in the repository's
// blobs/, relative links under snapshots/, refs/main written — and an entry that
// references it reads as cached. The backup is unchanged, and the restored quant
// deletes through cria's own delete path like a downloaded one: the cache is
// clean after.
func TestARestoredQuantIsACachedQuantLikeAnyOther(t *testing.T) {
	w, shards := flashBackedUp(t)
	before := snapshotTree(t, w.Dir)

	if job := w.restore("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
		t.Fatalf("the restore ended %s:\n%s", job.Outcome, outcomes(job))
	}
	if after := snapshotTree(t, w.Dir); !reflect.DeepEqual(before, after) {
		t.Error("the restore changed the backup folder")
	}

	cache := w.cachedNow()
	repo, found := cache.Repo("org/Flash-GGUF")
	if !found {
		t.Fatal("the cache does not hold the restored repository")
	}
	current, _ := repo.Current("Q8_0")
	if !current.Whole || current.Revision != revNew || repo.Revision != revNew || !repo.Complete {
		t.Errorf("the restored quant reads %+v (refs/main %q, complete %v), want it whole at %s", current, repo.Revision, repo.Complete, revNew)
	}
	for i, file := range current.Files {
		blob := filepath.Join(repo.Dir, "blobs", sha(shards[i]))
		if info, err := os.Lstat(blob); err != nil || !info.Mode().IsRegular() {
			t.Errorf("%s's content is not a real file in the repository's blobs/: %v", file.Name, err)
		}
		link := filepath.Join(repo.Dir, "snapshots", revNew, file.Name)
		if target, err := os.Readlink(link); err != nil || filepath.IsAbs(target) {
			t.Errorf("%s is not a relative link: %q %v", file.Name, target, err)
		}
		if data, err := os.ReadFile(link); err != nil || sha(data) != sha(shards[i]) {
			t.Errorf("%s does not read back as the backed-up bytes", file.Name)
		}
	}
	if presence := cache.Presence(config.Entry{Backend: config.BackendLlama, Repo: "org/Flash-GGUF", Quant: "Q8_0"}); !presence.Cached {
		t.Error("an entry that references the restored quant does not read as cached")
	}
	if _, err := os.Stat(filepath.Join(w.Cache, "blobs")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the restore wrote into the cache-wide blob store: %v", err)
	}

	w.deleteFromCache("org/Flash-GGUF", "Q8_0")
	if entries, err := os.ReadDir(w.Cache); err != nil || len(entries) != 0 {
		t.Errorf("deleting the restored quant left %v in the cache (%v)", entries, err)
	}
}

// A format-1 manifest whose records describe huggingface_hub's shared blob
// store is restored into the same per-repository layout, with nothing under
// the store.
func TestAScriptBackupIsRestoredIntoTheRepositorysOwnBlobs(t *testing.T) {
	w := newJobWorld(t)
	script := w.repo("models--org--Flash-GGUF", scriptFormat).main(revOld)
	script.kept(revOld, "Flash-Q4_K_M.gguf", 2000, verifiedEarly)
	script.save()

	folder := snapshotTree(t, w.Dir)
	if job := w.restore("org/Flash-GGUF:Q4_K_M"); job.Outcome != Succeeded {
		t.Fatalf("the restore ended %s:\n%s", job.Outcome, outcomes(job))
	}
	if after := snapshotTree(t, w.Dir); !reflect.DeepEqual(folder, after) {
		t.Errorf("the restore changed the script's folder:\nbefore %v\nafter  %v", folder, after)
	}
	repo, found := w.cachedRepoOf("org/Flash-GGUF")
	if !found {
		t.Fatal("the cache does not hold the restored repository")
	}
	if current, _ := repo.Current("Q4_K_M"); !current.Whole || current.Revision != revOld || repo.StoreBytes != 0 {
		t.Errorf("the restored quant reads %+v with %d bytes in the store, want it whole at %s in its own blobs/", current, repo.StoreBytes, revOld)
	}
	blob := filepath.Join(repo.Dir, "blobs", sha(content("Flash-Q4_K_M.gguf", 2000)))
	if info, err := os.Lstat(blob); err != nil || !info.Mode().IsRegular() {
		t.Errorf("the content is not a real file under its SHA-256 in the repository's blobs/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.Cache, "blobs")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the restore wrote into the cache-wide blob store: %v", err)
	}
}

// A file the cache already holds at the revision is left as it is and not
// read; an existing refs/main is left as it is.
func TestARestoreLeavesWhatTheCacheHolds(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--org--Flash-GGUF").main(revMain)
	repo.file(revMain, "Flash-Q4_K_M.gguf", 2000)
	repo.file(revNew, "Flash-Q8_0-00001-of-00002.gguf", 5000)
	repo.file(revNew, "Flash-Q8_0-00002-of-00002.gguf", 3000)
	if job := w.backup("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
		t.Fatal(outcomes(job))
	}
	// The second shard goes, its link and its blob, as if never downloaded.
	cached, _ := w.cachedRepoOf("org/Flash-GGUF")
	q8, _ := cached.Item("Q8_0")
	second := q8.Files[1]
	for _, gone := range append([]string{second.Blob}, second.Links...) {
		if err := os.Remove(gone); err != nil {
			t.Fatal(err)
		}
	}

	first := q8.Files[0].Links[0]
	linkBefore, err := os.Lstat(first)
	if err != nil {
		t.Fatal(err)
	}
	var opened []string
	w.runner.openSrc = func(path string) (*os.File, error) {
		opened = append(opened, filepath.Base(path))
		return os.Open(path)
	}
	if job := w.restore("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
		t.Fatalf("the restore ended %s:\n%s", job.Outcome, outcomes(job))
	}
	if want := []string{"Flash-Q8_0-00002-of-00002.gguf"}; !reflect.DeepEqual(opened, want) {
		t.Errorf("the restore read %q from the backup, want only the missing shard", opened)
	}
	if linkAfter, err := os.Lstat(first); err != nil || !os.SameFile(linkBefore, linkAfter) {
		t.Errorf("the restore replaced the link to the shard the cache held: %v", err)
	}
	after, _ := w.cachedRepoOf("org/Flash-GGUF")
	if current, _ := after.Current("Q8_0"); !current.Whole || after.Revision != revMain {
		t.Errorf("the quant reads %+v with refs/main %q, want it whole and refs/main left at %s", current, after.Revision, revMain)
	}
}

// What the request can tell refuses there, naming the reason: a record that
// does not count, naming the file; a server running from the repository; the
// cache holding the item at another revision, naming it. The job refuses the
// same when it finds them itself, before writing anything.
func TestARestoreRefusesWhatItCannotPutBackWhole(t *testing.T) {
	w := newJobWorld(t)
	held := w.repo("models--org--Flash-GGUF", criaFormat).main(revOld)
	held.kept(revOld, "Flash-Q4_K_M.gguf", 2000, verifiedEarly)
	held.kept(revOld, "Flash-Q8_0.gguf", 3000, "") // never read back
	held.kept(revOld, "Flash-Q6_K.gguf", 3000, verifiedEarly)
	held.save()
	w.cached("models--org--Flash-GGUF").main(revNew).file(revNew, "Flash-Q6_K.gguf", 3100)
	cache := w.cachedNow()
	folder := readFolder(t, w.folderTree)

	for _, test := range []struct {
		refs   []string
		served []hubcache.Served
		says   string
	}{
		{[]string{"org/Flash-GGUF:Q8_0"}, nil, "Flash-Q8_0.gguf (it was never read back)"},
		{[]string{"org/Flash-GGUF"}, nil, "restored whole or not at all — Q6_K: the cache holds it at revision 22222222"},
		{[]string{"org/Flash-GGUF:Q6_K"}, nil, "the cache holds it at revision 22222222, and the backup's copy is 11111111"},
		{[]string{"org/Flash-GGUF:Q4_K_M"}, []hubcache.Served{{Entry: "flash", Repo: "org/Flash-GGUF", Quant: "Q6_K"}}, "flash is running from it; stop it first"},
		{[]string{"org/Other-GGUF"}, nil, "the backup holds no such repository"},
	} {
		_, err := ResolveRestore(folder, cache, test.served, test.refs)
		var refused *targetError
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), test.says) {
			t.Errorf("restoring %q answered %v, want a refusal saying %q", test.refs, err, test.says)
		}
	}

	// The job asks again: a server started since the request, a record that
	// stopped counting since the folder was read.
	cacheBefore := snapshotTree(t, w.Cache)
	w.runner.Served = func() ([]hubcache.Served, error) {
		return []hubcache.Served{{Entry: "flash", Repo: "org/Flash-GGUF"}}, nil
	}
	job := w.runOp(OpRestore, []Target{{Repo: "org/Flash-GGUF", Type: hubcache.RepoModel, Label: "Q4_K_M", Bytes: 2000}})
	if job.Targets[0].Outcome != Failed || !strings.Contains(job.Targets[0].Reason, "flash is running from it") {
		t.Errorf("the job under a running server ended %s: %s", job.Targets[0].Outcome, job.Targets[0].Reason)
	}
	w.runner.Served = nil
	job = w.runOp(OpRestore, []Target{{Repo: "org/Flash-GGUF", Type: hubcache.RepoModel, Label: "Q8_0", Bytes: 3000}})
	if job.Targets[0].Outcome != Failed || !strings.Contains(job.Targets[0].Reason, "Flash-Q8_0.gguf (it was never read back)") {
		t.Errorf("the job over a record that does not count ended %s: %s", job.Targets[0].Outcome, job.Targets[0].Reason)
	}
	if after := snapshotTree(t, w.Cache); !reflect.DeepEqual(cacheBefore, after) {
		t.Error("a refused restore wrote to the cache")
	}
}

// A restore refuses before copying when the cache's disk has no room for what
// it would copy with 20 GiB to spare.
func TestARestoreWithNoRoomRefusesBeforeCopying(t *testing.T) {
	w, _ := flashBackedUp(t)
	w.free.Store(cacheRoomToSpare + 7999)
	before := snapshotTree(t, w.Cache)
	job := w.restore("org/Flash-GGUF:Q8_0")
	if job.Outcome != Failed || !strings.Contains(job.Targets[0].Reason, "with 20.0 GiB to spare") {
		t.Fatalf("a restore with no room ended %s:\n%s", job.Outcome, outcomes(job))
	}
	if after := snapshotTree(t, w.Cache); !reflect.DeepEqual(before, after) {
		t.Error("a restore with no room wrote to the cache")
	}
	w.free.Store(cacheRoomToSpare + 8000)
	if job := w.restore("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
		t.Errorf("a restore with exactly the room it needs ended %s:\n%s", job.Outcome, outcomes(job))
	}
}

// A copy whose read-back does not match is not given its real name and nothing
// links to it; a backup file that no longer matches its record is named as
// damaged.
func TestARestoredCopyThatReadsBackWrongIsNeverLinked(t *testing.T) {
	t.Run("the copy reads back wrong", func(t *testing.T) {
		w, _ := flashBackedUp(t)
		w.runner.afterCopy = func(path string) {
			if !strings.HasSuffix(path, hubcache.RestoringSuffix) {
				t.Errorf("the copy was not made under the unfinished name: %s", path)
			}
			file, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if _, err := file.WriteAt([]byte("rot"), 100); err != nil {
				t.Fatal(err)
			}
		}
		job := w.restore("org/Flash-GGUF:Q8_0")
		if job.Outcome != Failed || !strings.Contains(job.Targets[0].Reason, "read back different from the backup") {
			t.Fatalf("a restore that read back wrong ended %s:\n%s", job.Outcome, outcomes(job))
		}
		if kept := filesUnder(t, w.Cache); len(kept) != 0 {
			t.Errorf("a restore that read back wrong left %v in the cache", kept)
		}
		if repo, found := w.cachedRepoOf("org/Flash-GGUF"); found && len(repo.Files) != 0 {
			t.Errorf("something links to the bad copy: %v", repo.Files)
		}
	})
	t.Run("the backup's file is damaged", func(t *testing.T) {
		w, _ := flashBackedUp(t)
		kept := filepath.Join(w.Dir, "models--org--Flash-GGUF", filesDir, revNew, "Flash-Q8_0-00001-of-00002.gguf")
		file, err := os.OpenFile(kept, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = file.WriteAt([]byte("rot"), 100)
		file.Close()
		job := w.restore("org/Flash-GGUF:Q8_0")
		if job.Outcome != Failed || !strings.Contains(job.Targets[0].Reason, "the backup's copy of Flash-Q8_0-00001-of-00002.gguf does not match its record") {
			t.Fatalf("a restore from a damaged file ended %s:\n%s", job.Outcome, outcomes(job))
		}
		if kept := filesUnder(t, w.Cache); len(kept) != 0 {
			t.Errorf("a restore from a damaged file left %v in the cache", kept)
		}
	})
}

// An unfinished restore shows in the cache as an unfinished download, can be
// deleted there, and is continued by the next restore of that item.
func TestAnUnfinishedRestoreIsAnUnfinishedDownload(t *testing.T) {
	stopped := func(t *testing.T, w *jobWorld) {
		t.Helper()
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		w.runner.paced = func(done int64) {
			if done >= 3*1024 {
				stop()
			}
		}
		jobs := w.jobs()
		jobs.Spawn = func(lock, _ *os.File) (int, error) { return os.Getpid(), w.runner.Run(ctx, lock) }
		if _, err := jobs.Start(context.Background(), Request{Op: OpRestore, Dir: w.Dir, CacheRoot: w.Cache, Targets: w.restoreTargets("org/Flash-GGUF:Q8_0")}); err != nil {
			t.Fatal(err)
		}
		w.runner.paced = nil
		if status, _ := readStatus(w.Root); status.State() != string(Stopped) {
			t.Fatalf("the stopped restore reads %q", status.State())
		}
	}

	t.Run("deleted in the cache view", func(t *testing.T) {
		w, _ := flashBackedUp(t)
		stopped(t, w)
		repo, found := w.cachedRepoOf("org/Flash-GGUF")
		if !found || len(repo.Partials) != 1 || !strings.HasSuffix(repo.Partials[0].Path, hubcache.RestoringSuffix) || repo.PartialBytes != 3*1024 {
			t.Fatalf("the cache reads the unfinished restore as %+v", repo)
		}
		plan, err := hubcache.PlanPartials(repo, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hubcache.Execute(context.Background(), plan, nil, ""); err != nil {
			t.Fatal(err)
		}
		if after, found := w.cachedRepoOf("org/Flash-GGUF"); found && len(after.Partials) != 0 {
			t.Errorf("the unfinished restore is still there: %+v", after.Partials)
		}
	})
	t.Run("continued by the next restore", func(t *testing.T) {
		w, shards := flashBackedUp(t)
		stopped(t, w)
		var from int64 = -1
		w.runner.rewind = 1024
		w.runner.resumed = func(at int64) {
			if from < 0 {
				from = at
			}
		}
		if job := w.restore("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
			t.Fatalf("the next restore ended %s:\n%s", job.Outcome, outcomes(job))
		}
		if from != 2048 {
			t.Errorf("the next restore copied from byte %d, want it to continue the unfinished 3 KiB at 2 KiB", from)
		}
		repo, _ := w.cachedRepoOf("org/Flash-GGUF")
		if current, _ := repo.Current("Q8_0"); !current.Whole || len(repo.Partials) != 0 {
			t.Errorf("the continued restore reads %+v with partials %v", current, repo.Partials)
		}
		data, err := os.ReadFile(filepath.Join(repo.Dir, "snapshots", revNew, "Flash-Q8_0-00001-of-00002.gguf"))
		if err != nil || sha(data) != sha(shards[0]) {
			t.Error("the continued shard is not the backed-up bytes")
		}
	})
}

// Nothing a restore creates leaves the repository's cache folder: a blobs/ or
// snapshots/ that is a link to elsewhere refuses, and so does a blob under its
// name that is a link out of the cache. A blob already there under its name — a
// real file, or a link into the cache's own store — is linked, not copied.
func TestARestoreNeverWritesThroughALink(t *testing.T) {
	for _, linked := range []string{"blobs", "snapshots", "snapshots/" + revNew} {
		t.Run(linked+" is a link", func(t *testing.T) {
			w, _ := flashBackedUp(t)
			elsewhere := t.TempDir()
			repoDir := filepath.Join(w.Cache, "models--org--Flash-GGUF")
			mkdir(t, filepath.Dir(filepath.Join(repoDir, linked)))
			if err := os.Symlink(elsewhere, filepath.Join(repoDir, linked)); err != nil {
				t.Fatal(err)
			}
			job := w.restore("org/Flash-GGUF:Q8_0")
			if reason := job.Targets[0].Reason; job.Outcome != Failed || !strings.Contains(reason, errThroughCacheLink.Error()) || strings.Contains(reason, "a backup never holds") {
				t.Errorf("a restore through a linked %s/ ended %s:\n%s", linked, job.Outcome, outcomes(job))
			}
			if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
				t.Errorf("the restore wrote through the link: %v", entries)
			}
		})
	}

	t.Run("a blob that leads out of the cache", func(t *testing.T) {
		w, shards := flashBackedUp(t)
		outside := filepath.Join(t.TempDir(), "elsewhere")
		write(t, outside, shards[0])
		blobs := filepath.Join(w.Cache, "models--org--Flash-GGUF", "blobs")
		mkdir(t, blobs)
		if err := os.Symlink(outside, filepath.Join(blobs, sha(shards[0]))); err != nil {
			t.Fatal(err)
		}
		job := w.restore("org/Flash-GGUF:Q8_0")
		if job.Outcome != Failed || !strings.Contains(job.Targets[0].Reason, "link") {
			t.Errorf("a restore beside a blob linked out of the cache ended %s:\n%s", job.Outcome, outcomes(job))
		}
	})

	t.Run("a blob already there", func(t *testing.T) {
		w, shards := flashBackedUp(t)
		blobs := filepath.Join(w.Cache, "models--org--Flash-GGUF", "blobs")
		write(t, filepath.Join(blobs, sha(shards[0])), shards[0])
		store := filepath.Join(w.Cache, "blobs", "ab", "stored")
		write(t, store, shards[1])
		if err := os.Symlink("../../blobs/ab/stored", filepath.Join(blobs, sha(shards[1]))); err != nil {
			t.Fatal(err)
		}
		var opened int
		w.runner.openSrc = func(path string) (*os.File, error) { opened++; return os.Open(path) }
		if job := w.restore("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
			t.Fatalf("the restore ended %s:\n%s", job.Outcome, outcomes(job))
		}
		if opened != 0 {
			t.Errorf("the restore read %d files from the backup, want none: both blobs were there", opened)
		}
		repo, _ := w.cachedRepoOf("org/Flash-GGUF")
		if current, _ := repo.Current("Q8_0"); !current.Whole {
			t.Errorf("the linked quant reads %+v, want it whole", current)
		}
	})
}

// A restore makes the hub cache's own folder when it is missing, and nothing
// above it: a cache set on a disk that is not mounted refuses, writing nothing.
func TestARestoreBuildsNoPathToAMissingCache(t *testing.T) {
	w, _ := flashBackedUp(t)
	targets := w.restoreTargets("org/Flash-GGUF:Q8_0")
	restoreInto := func(root string) *Job {
		t.Helper()
		if _, err := w.jobs().Start(context.Background(), Request{Op: OpRestore, Dir: w.Dir, CacheRoot: root, Targets: targets}); err != nil {
			t.Fatal(err)
		}
		status, _ := readStatus(w.Root)
		return status.Job
	}

	unmounted := filepath.Join(w.Cache, "Ext", "hf", "hub")
	job := restoreInto(unmounted)
	if reason := job.Targets[0].Reason; job.Outcome != Failed || !strings.Contains(reason, "is not there") ||
		!strings.Contains(reason, "mount the disk it is on") || !strings.Contains(reason, "create the folder") {
		t.Errorf("a restore into a cache on a missing disk ended %s:\n%s", job.Outcome, outcomes(job))
	}
	if _, err := os.Stat(filepath.Join(w.Cache, "Ext")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the restore built the path to the missing cache: %v", err)
	}

	fresh := filepath.Join(w.Cache, "hub")
	if job := restoreInto(fresh); job.Outcome != Succeeded {
		t.Errorf("a restore into a cache whose own folder is missing ended %s:\n%s", job.Outcome, outcomes(job))
	}
}

// What a restore names and links is flushed before it counts as done: refs/main
// itself, and the directories the blob's rename, the links and refs/main live
// in.
func TestARestoreFlushesWhatItNamesAndLinks(t *testing.T) {
	w, _ := flashBackedUp(t)
	synced := map[string]bool{}
	w.runner.synced = func(path string) { synced[path] = true }
	if job := w.restore("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
		t.Fatalf("the restore ended %s:\n%s", job.Outcome, outcomes(job))
	}
	repoDir := filepath.Join(w.Cache, "models--org--Flash-GGUF")
	for _, want := range []string{
		filepath.Join(repoDir, "blobs"),
		filepath.Join(repoDir, "snapshots", revNew),
		filepath.Join(repoDir, "refs", "main"),
		filepath.Join(repoDir, "refs"),
	} {
		if !synced[want] {
			t.Errorf("%s was not flushed; flushed: %v", want, synced)
		}
	}
}

// A record whose blob name is a SHA-256 other than its own content's is not one
// a backup writes: its item does not count, and is never restored.
func TestABlobNameThatIsAnotherHashDoesNotCount(t *testing.T) {
	w := newJobWorld(t)
	held := w.repo("models--org--Flash-GGUF", criaFormat).main(revOld)
	rec := held.kept(revOld, "Flash-Q4_K_M.gguf", 2000, verifiedEarly)
	rec["blob"] = strings.Repeat("ab", 32)
	held.save()
	q4 := itemIn(t, repoIn(t, readFolder(t, w.folderTree), "org/Flash-GGUF"), "Q4_K_M")
	if q4.Current.Complete || !strings.Contains(q4.Current.Records[0].Problem, "blob") {
		t.Errorf("a record naming another hash as its blob reads %+v, want it not to count", q4.Current)
	}
}

// A file deep in the snapshot, under a git blob's 40-digit name, is restored
// with a link as deep as its path: the walk reads the repository complete, and
// cria's own delete removes it clean.
func TestANestedFileIsRestoredLikeADownloadedOne(t *testing.T) {
	w := newJobWorld(t)
	held := w.repo("models--org--Nested", criaFormat).main(revNew)
	held.kept(revNew, "model.safetensors", 4000, verifiedEarly)
	notes := held.kept(revNew, "sub/dir/notes.json", 30, verifiedEarly)
	gitBlob := strings.Repeat("c4", 20)
	notes["blob"] = gitBlob
	held.save()

	if job := w.restore("org/Nested"); job.Outcome != Succeeded {
		t.Fatalf("the restore ended %s:\n%s", job.Outcome, outcomes(job))
	}
	repo, found := w.cachedRepoOf("org/Nested")
	if !found {
		t.Fatal("the cache does not hold the restored repository")
	}
	if current, _ := repo.Current(""); !repo.Complete || !current.Whole || len(current.Files) != 2 {
		t.Errorf("the restored repository reads complete %v, current %+v", repo.Complete, current)
	}
	link := filepath.Join(repo.Dir, "snapshots", revNew, "sub", "dir", "notes.json")
	if target, err := os.Readlink(link); err != nil || target != "../../../../blobs/"+gitBlob {
		t.Errorf("the nested file links to %q (%v)", target, err)
	}
	if data, err := os.ReadFile(link); err != nil || !bytes.Equal(data, content("sub/dir/notes.json", 30)) {
		t.Errorf("the nested file reads wrong through its link: %v", err)
	}

	w.deleteFromCache("org/Nested", "")
	if _, err := os.Lstat(repo.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("deleting the restored repository left %s: %v", repo.Dir, err)
	}
}
