package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cria/internal/backup"
	"cria/internal/config"
	"cria/internal/hubcache"
	"cria/internal/serve"
)

// cacheFile puts one file into the hub cache on disk the way llama-server
// leaves it: its bytes in the repository's blobs/ under their SHA-256 — or under
// another name, for a damaged one — and a relative link in the snapshot.
func (w *backupWorld) cacheFile(t *testing.T, repo, rev, path string, size int, damaged bool) {
	t.Helper()
	data := bytes.Repeat([]byte(rev[:4]+path+"|"), size)[:size]
	sum := sha256.Sum256(data)
	name := hex.EncodeToString(sum[:])
	if damaged {
		other := sha256.Sum256(append(data, 'x'))
		name = hex.EncodeToString(other[:])
	}
	dir := filepath.Join(w.cache, repo)
	blob := filepath.Join(dir, "blobs", name)
	link := filepath.Join(dir, "snapshots", rev, path)
	for _, made := range []string{filepath.Dir(blob), filepath.Dir(link), filepath.Join(dir, "refs")} {
		if err := os.MkdirAll(made, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(blob, data, 0o644); err != nil {
		t.Fatal(err)
	}
	target, _ := filepath.Rel(filepath.Dir(link), blob)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "refs", "main"), []byte(rev), 0o644); err != nil {
		t.Fatal(err)
	}
}

// realJobs makes the world's backups real: the cache on disk walked as it is,
// and a job over a temp state root that runs in this process to its end before
// Start returns — the same Start and Run the detached job takes.
func (w *backupWorld) realJobs(t *testing.T) string {
	t.Helper()
	state := t.TempDir()
	w.app.readCache = hubcache.Read
	runner := &backup.Runner{Root: state, Disk: w.app.backupDisk, ReadCache: hubcache.Read, Now: time.Now}
	jobs := &backup.Jobs{Root: state, Disk: w.app.backupDisk, Now: time.Now,
		Spawn: func(lock, _ *os.File) (int, error) { return os.Getpid(), runner.Run(context.Background(), lock) }}
	w.app.jobs = func() (backupJobs, error) { return jobs, nil }
	return state
}

// recordingJobs is the request side as a fake: what was asked of it, and the
// answers a test sets.
type recordingJobs struct {
	asked    []backup.Request
	started  time.Time // when the job Start starts began
	startErr error
	status   backup.Status
	stopped  bool
}

func (r *recordingJobs) Start(_ context.Context, request backup.Request) (*backup.Job, error) {
	r.asked = append(r.asked, request)
	return &backup.Job{Op: request.Op, Targets: request.Targets, Started: r.started}, r.startErr
}
func (r *recordingJobs) Status() (backup.Status, error) { return r.status, nil }
func (r *recordingJobs) Stop() (backup.Status, bool, error) {
	return r.status, r.stopped, nil
}

// cria backup save --wait backs up every target, reports each one's outcome,
// and exits 0 only when every one succeeded: with one failing the others still
// complete and it exits 1.
func TestBackupSaveWaitReportsEachTarget(t *testing.T) {
	world := newBackupWorld(t, nil)
	world.realJobs(t)
	repo := "models--org--Flash-GGUF"
	world.cacheFile(t, repo, listRevNew, "Flash-Q4_K_M.gguf", 3000, false)
	world.cacheFile(t, repo, listRevNew, "Flash-Q6_K.gguf", 3000, true)
	world.cacheFile(t, repo, listRevNew, "Flash-Q8_0.gguf", 3000, false)

	if code := world.app.run([]string{"backup", "save", "org/Flash-GGUF:q8_0", "--wait"}, "dev"); code != exitOK {
		t.Fatalf("a backup of a sound quant exited %d; stdout %q stderr %q", code, world.out.String(), world.err.String())
	}
	if !strings.Contains(world.out.String(), "org/Flash-GGUF:Q8_0  succeeded") {
		t.Errorf("the wait did not report the target:\n%s", world.out.String())
	}

	world.out.Reset()
	if code := world.app.run([]string{"backup", "save", "--wait", "org/Flash-GGUF"}, "dev"); code != exitFailure {
		t.Fatalf("a backup with one damaged quant exited %d, want 1:\n%s", code, world.out.String())
	}
	out := world.out.String()
	for _, want := range []string{
		"org/Flash-GGUF:Q4_K_M  succeeded",
		"org/Flash-GGUF:Q6_K  failed: Flash-Q6_K.gguf does not match its own SHA-256 name",
		"org/Flash-GGUF:Q8_0  succeeded",
		"the last backup job failed: 1 of 3 targets",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the wait does not say %q:\n%s", want, out)
		}
	}
	world.out.Reset()
	if code := world.app.run([]string{"backup"}, "dev"); code != exitOK || !strings.Contains(world.out.String(), "job: the last backup job failed") {
		t.Errorf("the listing after the job does not report it (exit %d):\n%s", code, world.out.String())
	}
}

// What cria can tell without the share refuses the request, starting nothing:
// an unknown target, an incomplete item — a repository with one refuses whole,
// naming it — an unusable folder, a job already running.
func TestBackupSaveRefusesBeforeStartingAJob(t *testing.T) {
	world := newBackupWorld(t, nil)
	world.app.readCache = hubcache.Read
	repo := "models--org--Flash-GGUF"
	world.cacheFile(t, repo, listRevNew, "Flash-Q4_K_M.gguf", 3000, false)
	world.cacheFile(t, repo, listRevNew, "Flash-Q8_0-00001-of-00002.gguf", 3000, false)
	jobs := &recordingJobs{}
	world.app.jobs = func() (backupJobs, error) { return jobs, nil }

	for _, test := range []struct {
		args []string
		says string
	}{
		{[]string{"org/Other-GGUF:Q4_K_M"}, "org/Other-GGUF:Q4_K_M: the cache holds no such repository"},
		{[]string{"org/Flash-GGUF:Q2_K"}, "no such quant of it; it holds Q4_K_M, Q8_0"},
		{[]string{"org/Flash-GGUF:Q8_0"}, "it is incomplete in the cache"},
		{[]string{"org/Flash-GGUF"}, "Q8_0 is incomplete in the cache"},
	} {
		world.err.Reset()
		if code := world.app.run(append([]string{"backup", "save"}, test.args...), "dev"); code != exitFailure || !strings.Contains(world.err.String(), test.says) {
			t.Errorf("save %q exited %d saying %q, want 1 and %q", test.args, code, world.err.String(), test.says)
		}
	}
	if len(jobs.asked) != 0 {
		t.Errorf("a refused request started a job: %+v", jobs.asked)
	}

	jobs.startErr = &backup.RunningError{Status: backup.Status{Running: true, Job: &backup.Job{
		Op: backup.OpBackup, PID: 4242, Current: 0, Targets: []backup.Target{{Repo: "org/Big-GGUF", Type: hubcache.RepoModel, Label: "Q4_K_M"}},
	}}}
	world.err.Reset()
	if code := world.app.run([]string{"backup", "save", "org/Flash-GGUF:Q4_K_M"}, "dev"); code != exitFailure || !strings.Contains(world.err.String(), "already running — backing up org/Big-GGUF:Q4_K_M") {
		t.Errorf("a save while a job runs exited %d saying %q", code, world.err.String())
	}

	// The folder check is the request side's own, run before anything starts.
	world.app.backupDisk.Volume = func(string) (uint64, error) { return 1, nil }
	world.realJobs(t)
	world.err.Reset()
	if code := world.app.run([]string{"backup", "save", "org/Flash-GGUF:Q4_K_M"}, "dev"); code != exitFailure || !strings.Contains(world.err.String(), "on the cache's own disk") {
		t.Errorf("a save onto the cache's disk exited %d saying %q", code, world.err.String())
	}
}

// save --all takes exactly the complete items with no verified copy of their
// current revision, and with none says so and starts nothing.
func TestBackupSaveAllTakesWhatHasNoCopy(t *testing.T) {
	world := newBackupWorld(t, nil)
	world.realJobs(t)
	repo := "models--org--Flash-GGUF"
	world.cacheFile(t, repo, listRevNew, "Flash-Q4_K_M.gguf", 3000, false)
	world.cacheFile(t, repo, listRevNew, "Flash-Q8_0.gguf", 3000, false)
	world.cacheFile(t, repo, listRevNew, "Flash-Q6_K-00001-of-00002.gguf", 3000, false)
	if code := world.app.run([]string{"backup", "save", "org/Flash-GGUF:Q4_K_M", "--wait"}, "dev"); code != exitOK {
		t.Fatalf("the first backup exited %d: %s", code, world.err.String())
	}

	world.out.Reset()
	if code := world.app.run([]string{"backup", "save", "--all", "--wait"}, "dev"); code != exitOK {
		t.Fatalf("save --all exited %d: %s", code, world.err.String())
	}
	if !strings.Contains(world.out.String(), "started a backup of org/Flash-GGUF:Q8_0 (") {
		t.Errorf("save --all did not take exactly the quant with no copy:\n%s", world.out.String())
	}
	world.out.Reset()
	if code := world.app.run([]string{"backup", "save", "--all"}, "dev"); code != exitOK || !strings.Contains(world.out.String(), "nothing to back up") {
		t.Errorf("save --all with everything kept exited %d:\n%s", code, world.out.String())
	}
}

// cria backup stop ends the running job and says whether there was one; the
// listing reports a running job's progress.
func TestBackupStopAndTheRunningJob(t *testing.T) {
	world := newBackupWorld(t, &hubcache.Cache{})
	jobs := &recordingJobs{}
	world.app.jobs = func() (backupJobs, error) { return jobs, nil }

	if code := world.app.run([]string{"backup", "stop"}, "dev"); code != exitOK || !strings.Contains(world.out.String(), "no backup job is running") {
		t.Errorf("stop with no job exited %d: %q", code, world.out.String())
	}
	jobs.status = backup.Status{Running: true, Job: &backup.Job{
		Op: backup.OpBackup, PID: 4242, Current: 0, File: "Flash-Q4_K_M.gguf", Phase: backup.PhaseCopying, Done: 1 << 30, Total: 4 << 30,
		Targets: []backup.Target{{Repo: "org/Flash-GGUF", Type: hubcache.RepoModel, Label: "Q4_K_M"}},
	}}
	jobs.stopped = true
	world.out.Reset()
	if code := world.app.run([]string{"backup", "stop"}, "dev"); code != exitOK || !strings.Contains(world.out.String(), "asked the job to stop: backing up org/Flash-GGUF:Q4_K_M") {
		t.Errorf("stop with a job exited %d: %q", code, world.out.String())
	}
	world.out.Reset()
	if code := world.app.run([]string{"backup"}, "dev"); code != exitOK ||
		!strings.Contains(world.out.String(), "job: backing up org/Flash-GGUF:Q4_K_M · copying Flash-Q4_K_M.gguf · 1.0 GiB of 4.0 GiB") {
		t.Errorf("the listing does not report the running job:\n%s", world.out.String())
	}
}

// The verbs' command lines: what cannot be routed is a usage error, and the
// job's own verb is left out of help.
func TestBackupVerbsCommandLines(t *testing.T) {
	world := newBackupWorld(t, &hubcache.Cache{})
	for _, args := range [][]string{
		{"backup", "save"},
		{"backup", "save", "--all", "org/Flash-GGUF"},
		{"backup", "save", "--force", "org/Flash-GGUF"},
		{"backup", "stop", "now"},
		{"backup", "restore"},
		{"backup", "restore", "--force", "org/Flash-GGUF"},
		{"backup", "restore-everything"},
	} {
		if code := world.app.run(args, "dev"); code != exitUsage {
			t.Errorf("%q exited %d, want 2", args, code)
		}
	}
	if strings.Contains(helpPage, "backup job") || !strings.Contains(helpPage, "save <repo[:quant]>... or --all, restore <repo[:quant]>..., stop") {
		t.Error("help names the job's own verb, or not the ones a person types")
	}
	world.err.Reset()
	if code := world.app.run([]string{"backup", "job"}, "dev"); code != exitFailure {
		t.Errorf("a typed backup job exited %d, want it refused", code)
	}
}

// --wait follows the job it started: a record of another job — this one ended,
// and the next began before the wait looked — is not this job's outcome.
func TestBackupSaveWaitFollowsItsOwnJob(t *testing.T) {
	world := newBackupWorld(t, nil)
	world.app.readCache = hubcache.Read
	world.cacheFile(t, "models--org--Flash-GGUF", listRevNew, "Flash-Q4_K_M.gguf", 3000, false)
	ours := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	jobs := &recordingJobs{started: ours, status: backup.Status{Job: &backup.Job{
		Op: backup.OpBackup, Started: ours.Add(time.Minute), Outcome: backup.Succeeded, Current: -1,
		Targets: []backup.Target{{Repo: "org/Other-GGUF", Type: hubcache.RepoModel, Label: "Q8_0", Outcome: backup.Succeeded}},
	}}}
	world.app.jobs = func() (backupJobs, error) { return jobs, nil }

	if code := world.app.run([]string{"backup", "save", "org/Flash-GGUF:Q4_K_M", "--wait"}, "dev"); code != exitFailure ||
		!strings.Contains(world.err.String(), "another has started since") {
		t.Errorf("a wait that found another job's record exited %d: %q\n%s", code, world.err.String(), world.out.String())
	}
}

// cria backup restore --wait puts a backed-up quant back into the cache and
// exits 0; it refuses, starting nothing, while a server runs from that
// repository, naming the server.
func TestBackupRestorePutsTheQuantBack(t *testing.T) {
	world := newBackupWorld(t, nil)
	world.realJobs(t)
	repo := "models--org--Flash-GGUF"
	world.cacheFile(t, repo, listRevNew, "Flash-Q4_K_M.gguf", 3000, false)
	if code := world.app.run([]string{"backup", "save", "org/Flash-GGUF:Q4_K_M", "--wait"}, "dev"); code != exitOK {
		t.Fatalf("the backup exited %d: %s", code, world.err.String())
	}
	if err := os.RemoveAll(filepath.Join(world.cache, repo)); err != nil {
		t.Fatal(err)
	}

	fake := &fakeServers{snapshots: serve.StatusListing{Servers: []serve.Status{{Record: serve.Record{EntryID: "flash", Repo: "org/Flash-GGUF"}, Phase: serve.PhaseRunning}}}}
	world.app.servers = func() (servers, error) { return fake, nil }
	world.err.Reset()
	if code := world.app.run([]string{"backup", "restore", "org/Flash-GGUF:Q4_K_M"}, "dev"); code != exitFailure || !strings.Contains(world.err.String(), "flash is running from it; stop it first") {
		t.Errorf("a restore beside a running server exited %d: %q", code, world.err.String())
	}
	if _, err := os.Stat(filepath.Join(world.cache, repo)); !os.IsNotExist(err) {
		t.Error("a refused restore wrote to the cache")
	}

	fake.snapshots = serve.StatusListing{}
	world.out.Reset()
	if code := world.app.run([]string{"backup", "restore", "org/Flash-GGUF:Q4_K_M", "--wait"}, "dev"); code != exitOK {
		t.Fatalf("the restore exited %d: %s\n%s", code, world.err.String(), world.out.String())
	}
	for _, want := range []string{"started a restore of org/Flash-GGUF:Q4_K_M", "org/Flash-GGUF:Q4_K_M  succeeded"} {
		if !strings.Contains(world.out.String(), want) {
			t.Errorf("the restore does not say %q:\n%s", want, world.out.String())
		}
	}
	cache, err := hubcache.Read(world.cache)
	if err != nil {
		t.Fatal(err)
	}
	if presence := cache.Presence(config.Entry{Backend: config.BackendLlama, Repo: "org/Flash-GGUF", Quant: "Q4_K_M"}); !presence.Cached {
		t.Error("the restored quant does not read as cached")
	}
}

// A request that reads the share — save --all, a restore — asks the local lock
// first: while a job runs it refuses at once, never reading the share.
func TestARequestThatReadsTheShareAsksTheLockFirst(t *testing.T) {
	world := newBackupWorld(t, nil)
	jobs := &recordingJobs{status: backup.Status{Running: true, Job: &backup.Job{
		Op: backup.OpBackup, PID: 4242, Targets: []backup.Target{{Repo: "org/Big-GGUF", Type: hubcache.RepoModel, Label: "Q4_K_M"}},
	}}}
	world.app.jobs = func() (backupJobs, error) { return jobs, nil }
	read := false
	world.app.backupDisk.Volume = func(string) (uint64, error) { read = true; return 2, nil }
	world.app.backupDisk.Free = func(string) (int64, error) { read = true; return 3 << 40, nil }

	for _, args := range [][]string{{"backup", "save", "--all"}, {"backup", "restore", "org/Flash-GGUF:Q4_K_M"}} {
		world.err.Reset()
		if code := world.app.run(args, "dev"); code != exitFailure || !strings.Contains(world.err.String(), "already running — backing up org/Big-GGUF:Q4_K_M") {
			t.Errorf("%q while a job runs exited %d saying %q", args, code, world.err.String())
		}
	}
	if read || len(jobs.asked) != 0 {
		t.Errorf("a request refused on the lock read the share (%v) or started a job (%d)", read, len(jobs.asked))
	}
}
