package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"cria/internal/format"
	"cria/internal/hubcache"
)

// Backing up a complete quant leaves its files under files/<revision>/<path>
// with the cache's bytes, a format-2 manifest whose records are verified, and an
// empty partial/; a file the Hub keeps in git is checked against its own bytes.
func TestABackupKeepsTheCachesBytesVerified(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--org--Flash-GGUF").main(revNew)
	first := repo.file(revNew, "Flash-Q8_0-00001-of-00002.gguf", 5000)
	second := repo.file(revNew, "Flash-Q8_0-00002-of-00002.gguf", 3000)
	repo.file(revNew, "Flash-Q4_K_M.gguf", 2000)

	job := w.backup("org/Flash-GGUF:Q8_0")
	if job.Outcome != Succeeded || job.Targets[0].Outcome != Succeeded {
		t.Fatalf("the backup ended %s:\n%s", job.Outcome, outcomes(job))
	}

	dir := filepath.Join(w.Dir, "models--org--Flash-GGUF")
	want := map[string]string{
		"files/" + revNew + "/Flash-Q8_0-00001-of-00002.gguf": sha(first),
		"files/" + revNew + "/Flash-Q8_0-00002-of-00002.gguf": sha(second),
	}
	got := filesUnder(t, filepath.Join(dir, filesDir))
	for rel, sum := range want {
		if got[strings.TrimPrefix(rel, "files/")] != sum {
			t.Errorf("%s is not the cache's bytes", rel)
		}
	}
	if len(got) != len(want) {
		t.Errorf("files/ holds %v, want exactly the quant's two shards", got)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, partialDir)); err != nil || len(entries) != 0 {
		t.Errorf("partial/ is not empty after the backup: %v %v", entries, err)
	}

	doc := manifestOf(t, dir)
	if doc["format"] != float64(criaFormat) || doc["repo"] != "models--org--Flash-GGUF" {
		t.Errorf("the manifest is format %v of %v, want format 2 of the repository", doc["format"], doc["repo"])
	}
	if refs, _ := doc["refs"].(map[string]any); refs["main"] != revNew {
		t.Errorf("the manifest's refs are %v, want the cache's refs/main", doc["refs"])
	}
	read := repoIn(t, readFolder(t, w.folderTree), "org/Flash-GGUF")
	q8 := itemIn(t, read, "Q8_0")
	if !q8.Current.Complete || q8.Current.Revision != revNew || q8.Current.Verified.IsZero() {
		t.Errorf("the kept quant reads %+v, want a complete copy verified at %s", q8.Current, revNew)
	}
	for _, r := range q8.Current.Records {
		if r.SHA256 != want["files/"+revNew+"/"+r.Path] {
			t.Errorf("%s is recorded with SHA-256 %s, not its content's", r.Path, r.SHA256)
		}
	}
	if _, found := read.Item("Q4_K_M"); found {
		t.Error("a quant nobody asked for was backed up")
	}
}

// A file the Hub keeps in git is named by its git object id, so its only
// reference is its own bytes: read from the cache and compared with the copy.
func TestASmallFileIsCheckedAgainstItsOwnBytes(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--mlx-community--Flash-4bit").main(revNew)
	repo.file(revNew, "model.safetensors", 4000)
	repo.small(revNew, "config.json", []byte(`{"quantization": {"bits": 4}}`))

	if job := w.backup("mlx-community/Flash-4bit"); job.Outcome != Succeeded {
		t.Fatalf("the backup ended %s:\n%s", job.Outcome, outcomes(job))
	}
	read := repoIn(t, readFolder(t, w.folderTree), "mlx-community/Flash-4bit")
	if read.Kind != hubcache.KindMLX || !read.Items[0].Current.Complete || len(read.Items[0].Current.Records) != 2 {
		t.Errorf("the MLX repository reads %s with %+v, want it whole and verified", read.Kind, read.Items)
	}
}

// A file whose content is already in the repository's folder under another
// revision is not copied: a record points at the existing file. Backing up after
// the cache's revision changed keeps the earlier revision's records and files,
// shown as an older copy.
func TestAnUpdateCopiesOnlyWhatChanged(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--org--Flash-GGUF").main(revOld)
	kept := repo.file(revOld, "Flash-Q8_0-00001-of-00002.gguf", 5000)
	repo.file(revOld, "Flash-Q8_0-00002-of-00002.gguf", 3000)
	if job := w.backup("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
		t.Fatalf("the first backup ended %s:\n%s", job.Outcome, outcomes(job))
	}

	// Upstream re-uploads the second shard; the first is the same bytes.
	repo.same(revNew, "Flash-Q8_0-00001-of-00002.gguf", kept)
	changed := repo.file(revNew, "Flash-Q8_0-00002-of-00002.gguf", 3100)
	repo.main(revNew)
	if job := w.backup("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
		t.Fatalf("the second backup ended %s:\n%s", job.Outcome, outcomes(job))
	}

	dir := filepath.Join(w.Dir, "models--org--Flash-GGUF")
	got := filesUnder(t, filepath.Join(dir, filesDir))
	want := []string{
		revOld + "/Flash-Q8_0-00001-of-00002.gguf",
		revOld + "/Flash-Q8_0-00002-of-00002.gguf",
		revNew + "/Flash-Q8_0-00002-of-00002.gguf",
	}
	var names []string
	for name := range got {
		names = append(names, name)
	}
	if !sameSet(names, want) {
		t.Errorf("files/ holds %q, want %q — the unchanged shard kept once", names, want)
	}
	if got[revNew+"/Flash-Q8_0-00002-of-00002.gguf"] != sha(changed) {
		t.Error("the changed shard is not the cache's new bytes")
	}

	q8 := itemIn(t, repoIn(t, readFolder(t, w.folderTree), "org/Flash-GGUF"), "Q8_0")
	if q8.Current.Revision != revNew || !q8.Current.Complete {
		t.Errorf("the current copy is %s complete=%v, want the new revision whole", q8.Current.Revision, q8.Current.Complete)
	}
	if len(q8.Older) != 1 || q8.Older[0].Revision != revOld || !q8.Older[0].Complete {
		t.Errorf("the older copies are %+v, want the earlier revision kept whole", q8.Older)
	}
	for _, r := range q8.Current.Records {
		if r.Path == "Flash-Q8_0-00001-of-00002.gguf" && r.Location != filesDir+"/"+revOld+"/"+r.Path {
			t.Errorf("the unchanged shard's new record points at %s, want the file already kept", r.Location)
		}
	}

	// A third backup of the same revision changes nothing at all.
	before := snapshotTree(t, w.Dir)
	if job := w.backup("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
		t.Fatalf("the third backup ended %s", job.Outcome)
	}
	if after := snapshotTree(t, w.Dir); !reflect.DeepEqual(before, after) {
		t.Error("backing up what is already kept wrote to the folder")
	}
}

// An item with a missing file refuses at the request; a superseded cache copy
// is never copied — only the files the current revision names.
func TestOnlyTheCurrentCompleteItemIsBackedUp(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--org--Flash-GGUF").main(revNew)
	repo.file(revNew, "Flash-Q8_0-00001-of-00002.gguf", 5000) // its second shard never landed
	old := repo.file(revOld, "Flash-Q4_K_M.gguf", 2000)
	current := repo.file(revNew, "Flash-Q4_K_M.gguf", 2100)

	cache, err := hubcache.Read(w.Cache)
	if err != nil {
		t.Fatal(err)
	}
	var refused *TargetError
	if _, err := ResolveBackup(cache, []string{"org/Flash-GGUF:Q8_0"}); !errors.As(err, &refused) || !strings.Contains(err.Error(), "incomplete") {
		t.Errorf("an item with a missing shard resolved: %v", err)
	}
	if _, err := ResolveBackup(cache, []string{"org/Flash-GGUF"}); err == nil || !strings.Contains(err.Error(), "Q8_0 is incomplete") {
		t.Errorf("a repository with an incomplete item did not refuse whole, naming it: %v", err)
	}

	if job := w.backup("org/Flash-GGUF:Q4_K_M"); job.Outcome != Succeeded {
		t.Fatalf("the backup ended %s:\n%s", job.Outcome, outcomes(job))
	}
	got := filesUnder(t, filepath.Join(w.Dir, "models--org--Flash-GGUF", filesDir))
	want := map[string]string{revNew + "/Flash-Q4_K_M.gguf": sha(current)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("files/ holds %v, want only the current copy %v (the superseded one is %s)", got, want, sha(old))
	}
}

// A cached file whose content does not match its SHA-256 name fails its target
// naming the file, and nothing of it reaches files/.
func TestADamagedCacheFileFailsItsTarget(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--org--Flash-GGUF").main(revNew)
	repo.damaged(revNew, "Flash-Q4_K_M.gguf", 2000)

	job := w.backup("org/Flash-GGUF:Q4_K_M")
	if job.Outcome != Failed || !strings.Contains(job.Targets[0].Reason, "Flash-Q4_K_M.gguf does not match its own SHA-256 name") {
		t.Fatalf("the backup of a damaged file ended %s:\n%s", job.Outcome, outcomes(job))
	}
	dir := filepath.Join(w.Dir, "models--org--Flash-GGUF")
	if kept := filesUnder(t, dir); len(kept) != 0 {
		t.Errorf("a damaged file left %v in the folder", kept)
	}
}

// A copy whose read-back does not match stays out of files/ and is not
// recorded as verified. The destination is what is corrupted, after the copy
// and before the read-back: the read has to come from the copy, not the cache.
func TestACopyThatReadsBackWrongIsNeverKept(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--org--Flash-GGUF").main(revNew)
	repo.file(revNew, "Flash-Q4_K_M.gguf", 2000)
	w.runner.afterCopy = func(path string) {
		file, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if _, err := file.WriteAt([]byte("rot"), 700); err != nil {
			t.Fatal(err)
		}
	}

	job := w.backup("org/Flash-GGUF:Q4_K_M")
	if job.Outcome != Failed || !strings.Contains(job.Targets[0].Reason, "read back different from the cache") {
		t.Fatalf("a copy that read back wrong ended %s:\n%s", job.Outcome, outcomes(job))
	}
	dir := filepath.Join(w.Dir, "models--org--Flash-GGUF")
	if kept := filesUnder(t, filepath.Join(dir, filesDir)); len(kept) != 0 {
		t.Errorf("a copy that read back wrong reached files/: %v", kept)
	}
	if _, err := os.Stat(filepath.Join(dir, manifestName)); err == nil {
		if read := repoIn(t, readFolder(t, w.folderTree), "org/Flash-GGUF"); len(read.Items) != 0 {
			t.Errorf("a copy that read back wrong was recorded: %+v", read.Items)
		}
	}
}

// A backup larger than the folder's free space, with 1 GiB to spare, refuses
// before copying anything.
func TestABackupWithNoRoomRefusesBeforeCopying(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--org--Flash-GGUF").main(revNew)
	repo.file(revNew, "Flash-Q4_K_M.gguf", 2000)
	w.free.Store(roomToSpare + 1999)

	before := snapshotTree(t, w.Dir)
	job := w.backup("org/Flash-GGUF:Q4_K_M")
	if job.Outcome != Failed || !strings.Contains(job.Targets[0].Reason, "with 1.0 GiB to spare") {
		t.Fatalf("a backup with no room ended %s:\n%s", job.Outcome, outcomes(job))
	}
	if after := snapshotTree(t, w.Dir); !reflect.DeepEqual(before, after) {
		t.Errorf("a backup with no room wrote to the folder:\n%v", after)
	}
}

// A job stopped mid-copy leaves an unfinished copy in partial/; the next backup
// of that item continues it, from where it got to, and verifies it whole.
func TestAnUnfinishedCopyIsContinuedAndVerified(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--org--Flash-GGUF").main(revNew)
	data := repo.file(revNew, "Flash-Q4_K_M.gguf", 8192)

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	w.runner.paced = func(done int64) {
		if done >= 5*1024 {
			stop()
		}
	}
	jobs := w.jobs()
	jobs.Spawn = func(lock, _ *os.File) (int, error) { return os.Getpid(), w.runner.Run(ctx, lock) }
	if _, err := jobs.Start(context.Background(), Request{Op: OpBackup, Dir: w.Dir, CacheRoot: w.Cache, Targets: w.targets("org/Flash-GGUF:Q4_K_M")}); err != nil {
		t.Fatal(err)
	}
	status, _ := ReadStatus(w.Root)
	if status.State() != string(Stopped) {
		t.Fatalf("the stopped job reads %q", status.State())
	}
	partial := filepath.Join(w.Dir, "models--org--Flash-GGUF", partialDir, revNew, "Flash-Q4_K_M.gguf")
	if info, err := os.Stat(partial); err != nil || info.Size() != 5*1024 {
		t.Fatalf("the stop left no unfinished copy of 5 KiB: %v", err)
	}

	var from int64 = -1
	w.runner.paced, w.runner.rewind = nil, 2048
	w.runner.resumed = func(at int64) { from = at }
	if job := w.backup("org/Flash-GGUF:Q4_K_M"); job.Outcome != Succeeded {
		t.Fatalf("the next backup ended %s:\n%s", job.Outcome, outcomes(job))
	}
	if from != 3*1024 {
		t.Errorf("the next backup copied from byte %d, want it to continue the unfinished copy at 3 KiB", from)
	}
	kept := filesUnder(t, filepath.Join(w.Dir, "models--org--Flash-GGUF", filesDir))
	if kept[revNew+"/Flash-Q4_K_M.gguf"] != sha(data) {
		t.Error("the continued copy is not the cache's bytes")
	}
	if !itemIn(t, repoIn(t, readFolder(t, w.folderTree), "org/Flash-GGUF"), "Q4_K_M").Current.Complete {
		t.Error("the continued copy is not recorded as verified")
	}
}

// A folder whose volume changes mid-job — the share unmounted, its mount point
// back on the system disk — stops the job there, with no further write, and the
// targets after it are not started.
func TestAVolumeChangeStopsTheJobWithNoFurtherWrite(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--org--Flash-GGUF").main(revNew)
	repo.file(revNew, "Flash-Q4_K_M.gguf", 8192)
	repo.file(revNew, "Flash-Q8_0.gguf", 4096)

	var atChange map[string]string
	w.runner.paced = func(done int64) {
		if done >= 3*1024 && atChange == nil {
			atChange = snapshotTree(t, w.Dir)
			w.volume.Store(1)
		}
	}
	job := w.backup("org/Flash-GGUF")
	if job.Outcome != Failed || !strings.Contains(job.Reason, "no longer on the volume") {
		t.Fatalf("the job over a changed volume ended %s (%s):\n%s", job.Outcome, job.Reason, outcomes(job))
	}
	if job.Targets[1].Outcome != "" {
		t.Errorf("the target after the change was started: %+v", job.Targets[1])
	}
	if after := snapshotTree(t, w.Dir); !reflect.DeepEqual(atChange, after) {
		t.Errorf("the job wrote to the folder after its volume changed")
	}
}

// With several targets and one failing, the others complete and the outcome is
// failure.
func TestOneFailingTargetCostsOnlyItself(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--org--Flash-GGUF").main(revNew)
	repo.file(revNew, "Flash-Q4_K_M.gguf", 2000)
	repo.damaged(revNew, "Flash-Q6_K.gguf", 2000)
	repo.file(revNew, "Flash-Q8_0.gguf", 2000)

	job := w.backup("org/Flash-GGUF")
	if job.Outcome != Failed {
		t.Fatalf("the job ended %s, want failed", job.Outcome)
	}
	for i, want := range []Outcome{Succeeded, Failed, Succeeded} {
		if job.Targets[i].Outcome != want {
			t.Errorf("%s ended %s, want %s:\n%s", job.Targets[i].Ref(), job.Targets[i].Outcome, want, outcomes(job))
		}
	}
	read := repoIn(t, readFolder(t, w.folderTree), "org/Flash-GGUF")
	for _, label := range []string{"Q4_K_M", "Q8_0"} {
		if !itemIn(t, read, label).Current.Complete {
			t.Errorf("%s was not backed up beside the failing target", label)
		}
	}
}

// save --all takes exactly the complete items with no verified copy of their
// current revision.
func TestSaveAllTakesWhatHasNoVerifiedCopy(t *testing.T) {
	w := newJobWorld(t)
	gguf := w.cached("models--org--Flash-GGUF").main(revNew)
	gguf.file(revNew, "Flash-Q4_K_M.gguf", 2000)
	gguf.file(revNew, "Flash-Q8_0.gguf", 2000)
	gguf.file(revNew, "Flash-Q6_K-00001-of-00002.gguf", 2000) // incomplete
	mlx := w.cached("models--mlx-community--Flash-4bit").main(revNew)
	mlx.file(revNew, "model.safetensors", 3000)
	if job := w.backup("org/Flash-GGUF:Q4_K_M"); job.Outcome != Succeeded {
		t.Fatal(outcomes(job))
	}

	cache, err := hubcache.Read(w.Cache)
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, target := range ResolveAll(cache, readFolder(t, w.folderTree)) {
		refs = append(refs, target.Ref())
	}
	if want := []string{"mlx-community/Flash-4bit", "org/Flash-GGUF:Q8_0"}; !reflect.DeepEqual(refs, want) {
		t.Errorf("save --all takes %q, want %q", refs, want)
	}
}

// Rewriting a format-1 manifest yields format 2 with every field it does not use
// preserved: the script's records, their store fields, its trees and modes and
// anything else it wrote.
func TestRewritingAScriptManifestKeepsEveryField(t *testing.T) {
	w := newJobWorld(t)
	script := w.repo("models--org--Flash-GGUF", scriptFormat).main(revOld)
	script.kept(revOld, "Flash-Q4_K_M.gguf", 1000, verifiedEarly)
	script.extra["x-written-by"] = "chunky-model-nas.py"
	script.save()
	dir := filepath.Join(w.Dir, "models--org--Flash-GGUF")
	before := manifestOf(t, dir)

	repo := w.cached("models--org--Flash-GGUF").main(revNew)
	repo.file(revNew, "Flash-Q8_0.gguf", 2000)
	if job := w.backup("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
		t.Fatalf("the backup ended %s:\n%s", job.Outcome, outcomes(job))
	}
	after := manifestOf(t, dir)
	if after["format"] != float64(criaFormat) {
		t.Errorf("the rewritten manifest is format %v, want 2", after["format"])
	}
	for field, value := range before {
		switch field {
		case "format", "files", "refs", "updated":
			continue
		}
		if !reflect.DeepEqual(after[field], value) {
			t.Errorf("the field %q was %v and is now %v", field, value, after[field])
		}
	}
	files, _ := after["files"].([]any)
	if len(files) != 2 || !reflect.DeepEqual(files[0], before["files"].([]any)[0]) {
		t.Errorf("the script's record did not survive as it was:\nbefore %v\nafter  %v", before["files"], files)
	}
	if prev := manifestOf(t, dir); !reflect.DeepEqual(prev, after) {
		t.Error("manifest.json changed between two reads")
	}
	prevData, _ := os.ReadFile(filepath.Join(dir, manifestPrevName))
	data, _ := os.ReadFile(filepath.Join(dir, manifestName))
	if string(prevData) != string(data) {
		t.Error("manifest.json.prev is not a second copy of manifest.json")
	}
}

// An unreadable manifest refuses the backup and is left untouched — the second
// copy included — and so is a folder of finished copies with no manifest.
func TestAnUnreadableManifestRefusesTheBackup(t *testing.T) {
	w := newJobWorld(t)
	w.repo("models--org--Lost-GGUF", criaFormat).
		writeRaw(manifestName, "not json").
		writeRaw(manifestPrevName, `{"format": 2, "repo": "models--org--Lost-GGUF", "files": []}`)
	orphan := w.repo("models--org--Orphan-GGUF", criaFormat)
	orphan.kept(revNew, "Orphan-Q4_K_M.gguf", 1000, verifiedLate)
	w.cached("models--org--Lost-GGUF").main(revNew).file(revNew, "Lost-Q4_K_M.gguf", 2000)
	w.cached("models--org--Orphan-GGUF").main(revNew).file(revNew, "Orphan-Q4_K_M.gguf", 2000)

	before := snapshotTree(t, w.Dir)
	job := w.backup("org/Lost-GGUF:Q4_K_M", "org/Orphan-GGUF:Q4_K_M")
	if job.Targets[0].Outcome != Failed || !strings.Contains(job.Targets[0].Reason, "manifest.json cannot be read") {
		t.Errorf("the unreadable manifest's target ended %s: %s", job.Targets[0].Outcome, job.Targets[0].Reason)
	}
	if job.Targets[1].Outcome != Failed || !strings.Contains(job.Targets[1].Reason, "no manifest.json") {
		t.Errorf("the orphaned files' target ended %s: %s", job.Targets[1].Outcome, job.Targets[1].Reason)
	}
	if after := snapshotTree(t, w.Dir); !reflect.DeepEqual(before, after) {
		t.Error("a refused backup changed the folder")
	}
}

// A second job refuses while one runs, naming it.
func TestASecondJobRefusesWhileOneRuns(t *testing.T) {
	w := newJobWorld(t)
	w.cached("models--org--Flash-GGUF").main(revNew).file(revNew, "Flash-Q4_K_M.gguf", 2000)
	targets := w.targets("org/Flash-GGUF:Q4_K_M")

	running := &Job{Op: OpBackup, PID: 4242, Started: w.runner.Now(), Dir: w.Dir, CacheRoot: w.Cache, Targets: targets, Current: 0, File: "Flash-Q4_K_M.gguf", Phase: PhaseCopying}
	if err := writeRecord(w.Root, running); err != nil {
		t.Fatal(err)
	}
	lock, busy, err := takeLock(w.Root)
	if err != nil || busy {
		t.Fatalf("the test could not take the lock: %v", err)
	}
	defer lock.Close()

	// The share is not asked: one that hangs must not hang a request the
	// running job refuses anyway.
	jobs := w.jobs()
	asked := false
	jobs.Disk.Volume = func(string) (uint64, error) { asked = true; return 0, errors.New("the share hangs") }
	_, err = jobs.Start(context.Background(), Request{Op: OpBackup, Dir: w.Dir, CacheRoot: w.Cache, Targets: targets})
	var refused *RunningError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "backing up org/Flash-GGUF:Q4_K_M") {
		t.Errorf("a second request answered %v, want a refusal naming the running job", err)
	}
	if asked {
		t.Error("a request a running job refuses asked the share first")
	}
	if record, _ := readRecord(w.Root); record.PID != 4242 {
		t.Error("the refused request touched the running job's record")
	}
}

// `cria backup job` typed by hand is refused: only a request hands the job its
// lock.
func TestTheJobRefusesToRunWithoutItsLock(t *testing.T) {
	w := newJobWorld(t)
	stray, err := os.CreateTemp(t.TempDir(), "not-the-lock")
	if err != nil {
		t.Fatal(err)
	}
	defer stray.Close()
	for _, lock := range []*os.File{nil, stray} {
		if err := w.runner.Run(context.Background(), lock); err == nil || !strings.Contains(err.Error(), "cria backup save") {
			t.Errorf("the job ran with lock %v: %v", lock, err)
		}
	}
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]int{}
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		seen[s]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

// A file whose content is already kept gets a record pointing at that very
// content, found as its step runs: the steps before it move the records, and a
// twin taken from the plan pointed at whatever record had moved into its place.
// The reviewer's case: [0] the new revision's first shard, never verified and
// with no file; [1] the old revision's second shard, verified; [2] another old
// file of the same size, verified. Copying the first shard replaces record [0],
// and the second shard's record must still point at the second shard.
func TestATwinIsTheRecordOfTheSameContent(t *testing.T) {
	w := newJobWorld(t)
	const first, second = "Flash-Q8_0-00001-of-00002.gguf", "Flash-Q8_0-00002-of-00002.gguf"
	repo := w.cached("models--org--Flash-GGUF").main(revNew)
	shard1 := repo.file(revNew, first, 5000)
	repo.same(revNew, second, content(second, 3000))

	kept := w.repo("models--org--Flash-GGUF", criaFormat).main(revNew)
	kept.record(revNew, first, shard1, filesDir+"/"+revNew+"/"+first, "")
	kept.kept(revOld, second, 3000, verifiedEarly)
	kept.kept(revOld, "notes.bin", 3000, verifiedEarly)
	kept.save()

	if job := w.backup("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
		t.Fatalf("the backup ended %s:\n%s", job.Outcome, outcomes(job))
	}
	q8 := itemIn(t, repoIn(t, readFolder(t, w.folderTree), "org/Flash-GGUF"), "Q8_0")
	if q8.Current.Revision != revNew || !q8.Current.Complete {
		t.Fatalf("the quant reads %+v, want it whole at the new revision", q8.Current)
	}
	for _, r := range q8.Current.Records {
		if r.Path == second && r.Location != filesDir+"/"+revOld+"/"+second {
			t.Errorf("the second shard's record points at %s, want the file of its own content", r.Location)
		}
	}
}

// Two files of one target with the same content are kept once: the second
// finds the first, copied earlier in the same target, as its twin.
func TestTwinsInsideOneTargetAreKeptOnce(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--org--Flash-4bit").main(revNew)
	data := repo.file(revNew, "model.safetensors", 4000)
	repo.same(revNew, "copy/model.safetensors", data)
	repo.small(revNew, "config.json", []byte(`{"quantization": {"bits": 4}}`))

	if job := w.backup("org/Flash-4bit"); job.Outcome != Succeeded {
		t.Fatalf("the backup ended %s:\n%s", job.Outcome, outcomes(job))
	}
	kept := filesUnder(t, filepath.Join(w.Dir, "models--org--Flash-4bit", filesDir))
	copies := 0
	for _, sum := range kept {
		if sum == sha(data) {
			copies++
		}
	}
	if copies != 1 {
		t.Errorf("files/ holds %d copies of the one content, want 1: %v", copies, kept)
	}
	read := repoIn(t, readFolder(t, w.folderTree), "org/Flash-4bit")
	if !read.Items[0].Current.Complete || len(read.Items[0].Current.Records) != 3 {
		t.Errorf("the repository reads %+v, want all three files recorded and whole", read.Items[0].Current)
	}
}

// Backing up what a script's manifest already holds, verified, changes nothing:
// the manifest stays format 1, byte for byte.
func TestANoOpBackupLeavesAScriptManifestAsItIs(t *testing.T) {
	w := newJobWorld(t)
	const quant = "Flash-Q4_K_M.gguf"
	script := w.repo("models--org--Flash-GGUF", scriptFormat)
	script.refs["main"] = revNew // as the cache's refs/main holds it
	script.kept(revNew, quant, 2000, verifiedEarly)
	script.save()
	w.cached("models--org--Flash-GGUF").main(revNew).same(revNew, quant, content(quant, 2000))

	before := snapshotTree(t, w.Dir)
	if job := w.backup("org/Flash-GGUF:Q4_K_M"); job.Outcome != Succeeded {
		t.Fatalf("the backup ended %s:\n%s", job.Outcome, outcomes(job))
	}
	if after := snapshotTree(t, w.Dir); !reflect.DeepEqual(before, after) {
		t.Errorf("a backup of what the script already kept rewrote the folder:\nbefore %v\nafter  %v", before, after)
	}
}

// The room a backup needs is what it still has to copy: content already kept
// counts nothing — in the folder, or earlier in the same target — and a copy
// being continued counts only what the copier will not keep of it.
func TestTheRoomCheckCountsOnlyWhatIsLeftToCopy(t *testing.T) {
	t.Run("a continued copy", func(t *testing.T) {
		w := newJobWorld(t)
		data := w.cached("models--org--Flash-GGUF").main(revNew).file(revNew, "Flash-Q4_K_M.gguf", 8192)
		write(t, filepath.Join(w.Dir, "models--org--Flash-GGUF", partialDir, revNew, "Flash-Q4_K_M.gguf"), data[:7000])
		w.runner.rewind = 2048
		// 7000 bytes, back 2048, from a whole KiB: 4 KiB kept, 4 KiB to copy.
		w.free.Store(roomToSpare + 4096)
		if job := w.backup("org/Flash-GGUF:Q4_K_M"); job.Outcome != Succeeded {
			t.Errorf("a continued copy that fits ended %s:\n%s", job.Outcome, outcomes(job))
		}
	})
	t.Run("content already in the folder", func(t *testing.T) {
		w := newJobWorld(t)
		repo := w.cached("models--org--Flash-GGUF").main(revOld)
		shard := repo.file(revOld, "Flash-Q8_0-00001-of-00002.gguf", 5000)
		repo.file(revOld, "Flash-Q8_0-00002-of-00002.gguf", 3000)
		if job := w.backup("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
			t.Fatal(outcomes(job))
		}
		repo.same(revNew, "Flash-Q8_0-00001-of-00002.gguf", shard)
		repo.file(revNew, "Flash-Q8_0-00002-of-00002.gguf", 3100)
		repo.main(revNew)
		w.free.Store(roomToSpare + 3100)
		if job := w.backup("org/Flash-GGUF:Q8_0"); job.Outcome != Succeeded {
			t.Errorf("an update with room for what changed ended %s:\n%s", job.Outcome, outcomes(job))
		}
	})
	t.Run("the same content twice in one target", func(t *testing.T) {
		w := newJobWorld(t)
		repo := w.cached("models--org--Flash-4bit").main(revNew)
		data := repo.file(revNew, "model.safetensors", 4000)
		repo.same(revNew, "copy/model.safetensors", data)
		w.free.Store(roomToSpare + 4000)
		if job := w.backup("org/Flash-4bit"); job.Outcome != Succeeded {
			t.Errorf("a target holding one content twice, with room for it once, ended %s:\n%s", job.Outcome, outcomes(job))
		}
	})
}

// A unit is the files its current revision names. An MLX repository re-sharded
// upstream holds the old series under the old snapshot and the new one under
// refs/main, both on disk: it is backed up as the new one, is taken by --all and
// is marked backed up after. An update stopped half-way refuses, saying so.
func TestAUnitIsWhatItsCurrentRevisionNames(t *testing.T) {
	w := newJobWorld(t)
	mlx := w.cached("models--mlx-community--Resharded-4bit").main(revNew)
	for i := 1; i <= 4; i++ {
		mlx.file(revOld, fmt.Sprintf("model-%05d-of-00004.safetensors", i), 1000)
	}
	mlx.file(revNew, "model-00001-of-00002.safetensors", 2000)
	mlx.file(revNew, "model-00002-of-00002.safetensors", 2000)
	config := []byte(`{"quantization": {"bits": 4}}`)
	mlx.small(revOld, "config.json", config)
	mlx.small(revNew, "config.json", config)

	gguf := w.cached("models--org--Half-GGUF").main(revNew)
	gguf.file(revOld, "Half-Q8_0-00001-of-00002.gguf", 2000)
	gguf.file(revOld, "Half-Q8_0-00002-of-00002.gguf", 2000)
	gguf.file(revNew, "Half-Q8_0-00001-of-00002.gguf", 2100)

	cache, err := hubcache.Read(w.Cache)
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, target := range ResolveAll(cache, readFolder(t, w.folderTree)) {
		refs = append(refs, target.Ref())
	}
	if want := []string{"mlx-community/Resharded-4bit"}; !reflect.DeepEqual(refs, want) {
		t.Errorf("save --all takes %q, want %q", refs, want)
	}
	for _, ref := range []string{"org/Half-GGUF:Q8_0", "org/Half-GGUF"} {
		if _, err := ResolveBackup(cache, []string{ref}); err == nil || !strings.Contains(err.Error(), "current revision") ||
			!strings.Contains(err.Error(), "does not name") || !strings.Contains(err.Error(), "Half-Q8_0-00002-of-00002.gguf") ||
			!strings.Contains(err.Error(), "download") || strings.Contains(err.Error(), "incomplete") {
			t.Errorf("%s resolved as %v, want a refusal saying its files are spread over revisions", ref, err)
		}
	}

	if job := w.backup("mlx-community/Resharded-4bit"); job.Outcome != Succeeded {
		t.Fatalf("the re-sharded repository's backup ended %s:\n%s", job.Outcome, outcomes(job))
	}
	kept := filesUnder(t, filepath.Join(w.Dir, "models--mlx-community--Resharded-4bit", filesDir))
	var names []string
	for name := range kept {
		names = append(names, name)
	}
	want := []string{revNew + "/config.json", revNew + "/model-00001-of-00002.safetensors", revNew + "/model-00002-of-00002.safetensors"}
	if !sameSet(names, want) {
		t.Errorf("files/ holds %q, want the current revision's files %q", names, want)
	}
	repo, _ := cache.Repo("mlx-community/Resharded-4bit")
	if _, backed := readFolder(t, w.folderTree).CopyOf(repo, ""); !backed {
		t.Error("the backed-up repository is not marked backed up")
	}
}

// A view asking whether a job runs holds the lock shared; a request that meets
// such a reader is not refused as if a job ran.
func TestAReaderOfTheLockIsNotARunningJob(t *testing.T) {
	w := newJobWorld(t)
	w.cached("models--org--Flash-GGUF").main(revNew).file(revNew, "Flash-Q4_K_M.gguf", 2000)
	targets := w.targets("org/Flash-GGUF:Q4_K_M")
	if err := os.MkdirAll(filepath.Join(w.Root, jobDir), 0o755); err != nil {
		t.Fatal(err)
	}
	reader, err := os.OpenFile(jobPath(w.Root, jobLock), os.O_RDONLY|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := syscall.Flock(int(reader.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	_, err = w.jobs().Start(context.Background(), Request{Op: OpBackup, Dir: w.Dir, CacheRoot: w.Cache, Targets: targets})
	var refused *RunningError
	if errors.As(err, &refused) {
		t.Errorf("a request beside a reader of the lock was refused as a running job: %v", err)
	}
}

// A copy that reads back wrong is removed only while the folder is still the
// job's: one whose volume changed during the read-back is left as it is.
func TestAMismatchedCopyIsNotRemovedFromAnotherVolume(t *testing.T) {
	w := newJobWorld(t)
	w.cached("models--org--Flash-GGUF").main(revNew).file(revNew, "Flash-Q4_K_M.gguf", 2000)
	var atChange map[string]string
	w.runner.afterCopy = func(path string) {
		if err := os.WriteFile(path, []byte("rot"), 0o644); err != nil {
			t.Fatal(err)
		}
		atChange = snapshotTree(t, w.Dir)
		w.volume.Store(1)
	}
	job := w.backup("org/Flash-GGUF:Q4_K_M")
	if job.Outcome != Failed || !strings.Contains(job.Reason, "no longer on the volume") {
		t.Fatalf("the job ended %s (%s):\n%s", job.Outcome, job.Reason, outcomes(job))
	}
	if after := snapshotTree(t, w.Dir); !reflect.DeepEqual(atChange, after) {
		t.Error("the job removed the copy after the folder's volume changed")
	}
}

// A repository whose current revision names its config and not its weights —
// the weights only the old snapshot names — is not backed up as the config
// alone, and --all does not take it either.
func TestAHalfFetchedRepositoryIsNotBackedUpAsItsConfig(t *testing.T) {
	w := newJobWorld(t)
	repo := w.cached("models--org--Weights").main(revNew)
	repo.small(revOld, "config.json", []byte(`{"v": 1}`))
	repo.file(revOld, "model.safetensors", 4000)
	repo.small(revNew, "config.json", []byte(`{"v": 2}`))

	cache := w.cachedNow()
	if _, err := ResolveBackup(cache, []string{"org/Weights"}); err == nil || !strings.Contains(err.Error(), "its current revision "+format.ShortRevision(revNew)+" does not name (model.safetensors)") {
		t.Errorf("the half-fetched repository resolved as %v, want a refusal", err)
	}
	if all := ResolveAll(cache, readFolder(t, w.folderTree)); len(all) != 0 {
		t.Errorf("save --all takes %v", all)
	}
}
