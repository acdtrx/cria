package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"cria/internal/hubcache"
	"cria/internal/procs"
)

// The job as a process. These tests run the test binary itself as the two
// processes a real backup involves: the cria that asks for the job and exits,
// and the detached job it leaves behind, which holds the lock and writes the
// record. Each child reads its world from the environment; a gate file holds the
// job mid-copy until the test lets it go, so nothing here waits on a timer — the
// test reads the record, as another cria would, to know where the job got to.

// childEnv names which child a test binary is being run as.
const childEnv = "CRIA_BACKUP_TEST_CHILD"

func TestMain(m *testing.M) {
	switch os.Getenv(childEnv) {
	case "job":
		os.Exit(childJob())
	case "requester":
		os.Exit(childRequester())
	}
	os.Exit(m.Run())
}

// childLife is the longest a gated child waits at its gate.
const childLife = 2 * time.Minute

// childWorld is a child's world as the test handed it down.
type childWorld struct {
	root, cache, dir, gate string
	gateAt                 int64
	refs                   []string
}

func childFromEnv() childWorld {
	at, _ := strconv.ParseInt(os.Getenv("CRIA_TEST_GATE_AT"), 10, 64)
	return childWorld{
		root: os.Getenv("CRIA_TEST_ROOT"), cache: os.Getenv("CRIA_TEST_CACHE"), dir: os.Getenv("CRIA_TEST_DIR"),
		gate: os.Getenv("CRIA_TEST_GATE"), gateAt: at, refs: strings.Fields(os.Getenv("CRIA_TEST_REFS")),
	}
}

func (c childWorld) disk() Disk {
	return Disk{
		Volume: func(path string) (uint64, error) {
			if within(c.cache, path) {
				return 1, nil
			}
			return 2, nil
		},
		Free: func(string) (int64, error) { return 7 << 40, nil },
	}
}

// childJob is `cria backup job` over the handed-down world: it stops on SIGTERM
// as the real one does, and holds at the gate once it has copied gateAt bytes.
func childJob() int {
	c := childFromEnv()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	runner := &Runner{Root: c.root, Disk: c.disk(), ReadCache: hubcache.Read, Now: time.Now, chunk: 1024}
	if holder := os.Getenv("CRIA_TEST_HOLDER"); holder != "" {
		// A child of the job that outlives it, as caffeinate may for a moment:
		// it must not hold the job's lock. Its pid goes where the test can end it.
		runner.Awake = func(int) func() {
			child := exec.Command("sleep", "60")
			if err := child.Start(); err == nil {
				_ = os.WriteFile(holder, []byte(strconv.Itoa(child.Process.Pid)), 0o644)
			}
			return func() {}
		}
	}
	// The gate holds for as long as a test can run and no longer, so a test that
	// dies on -timeout leaves no child polling for a gate that never opens.
	giveUp := time.Now().Add(childLife)
	collected := os.Getenv("CRIA_TEST_COLLECTED")
	runner.paced = func(done int64) {
		if collected != "" && done >= c.gateAt {
			// A real copy runs long enough to be collected many times over:
			// collect here, and let finalizers run, before saying so.
			for range 5 {
				runtime.GC()
				time.Sleep(10 * time.Millisecond)
			}
			_ = os.WriteFile(collected, nil, 0o644)
			collected = ""
		}
		for c.gate != "" && done >= c.gateAt && ctx.Err() == nil {
			if _, err := os.Stat(c.gate); err == nil || time.Now().After(giveUp) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if err := runner.Run(ctx, InheritedLock()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// childRequester is the cria that asks for a backup and exits: it starts the
// job as SpawnSelf would — this binary, detached — and returns.
func childRequester() int {
	c := childFromEnv()
	cache, err := hubcache.Read(c.cache)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	targets, err := ResolveBackup(cache, c.refs)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	jobs := &Jobs{Root: c.root, Disk: c.disk(), Now: time.Now, Spawn: func(lock, log *os.File) (int, error) {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), childEnv+"=job")
		return spawnDetached(cmd, lock, log)
	}}
	if _, err := jobs.Start(context.Background(), Request{Op: OpBackup, Dir: c.dir, CacheRoot: c.cache, Targets: targets}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// detached asks for a backup of refs from a cria process that exits once the
// job has started, the job holding at the gate after gateAt bytes. It returns
// once the requester is gone, and makes sure no job outlives the test.
func detached(t *testing.T, w *jobWorld, gate string, gateAt int64, refs ...string) {
	t.Helper()
	detachedWith(t, w, nil, gate, gateAt, refs...)
}

// detachedWith is detached with more of the child's environment.
func detachedWith(t *testing.T, w *jobWorld, env []string, gate string, gateAt int64, refs ...string) {
	t.Helper()
	requester := exec.Command(os.Args[0])
	requester.Env = append(append(os.Environ(), env...), childEnv+"=requester",
		"CRIA_TEST_ROOT="+w.Root, "CRIA_TEST_CACHE="+w.Cache, "CRIA_TEST_DIR="+w.Dir,
		"CRIA_TEST_GATE="+gate, "CRIA_TEST_GATE_AT="+strconv.FormatInt(gateAt, 10),
		"CRIA_TEST_REFS="+strings.Join(refs, " "))
	if out, err := requester.CombinedOutput(); err != nil {
		t.Fatalf("the requesting cria failed: %v\n%s", err, out)
	}
	t.Cleanup(func() { endJob(t, w.Root) })
}

// endJob kills a job still running at the end of a test and waits for its lock
// to come free, so no process outlives the test. A record with no outcome is a
// job that may still run whatever the lock says — a lock lost while the job
// goes on is the very failure a test may be catching — so its group is ended
// too.
func endJob(t *testing.T, root string) {
	status, err := readStatus(root)
	if status.Job != nil && status.Job.PID > 0 && status.Job.Outcome == "" {
		_ = procs.System{}.KillGroup(status.Job.PID)
	}
	if err != nil || !status.Running {
		return
	}
	awaitStatus(t, root, "the job to die", func(s Status) bool { return !s.Running })
}

// awaitStatus reads the record, as another cria would, until it says what the
// test waits for.
func awaitStatus(t *testing.T, root, what string, done func(Status) bool) Status {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		status, err := readStatus(root)
		if err == nil && done(status) {
			return status
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(jobPath(root, jobLog))
			t.Fatalf("waited for %s; the status reads %+v (%v); the job's log:\n%s", what, status, err, log)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The job outlives the cria that started it, in a session of its own; another
// cria reads its progress from the record; stop ends it and leaves the
// unfinished copy.
func TestTheJobOutlivesTheCriaThatStartedIt(t *testing.T) {
	w := newJobWorld(t)
	w.cached("models--org--Flash-GGUF").main(revNew).file(revNew, "Flash-Q4_K_M.gguf", 8192)
	gate := filepath.Join(t.TempDir(), "gate")

	detached(t, w, gate, 2048, "org/Flash-GGUF:Q4_K_M")
	status := awaitStatus(t, w.Root, "the job to copy 2 KiB", func(s Status) bool {
		return s.Running && s.Job != nil && s.Job.Done >= 2048
	})
	job := status.Job
	if job.File != "Flash-Q4_K_M.gguf" || job.Phase != PhaseCopying || job.Total != 8192 || job.Current != 0 {
		t.Errorf("the record reads file %q phase %q, %d of %d, target %d; want the quant's file being copied",
			job.File, job.Phase, job.Done, job.Total, job.Current)
	}
	if pgid, err := syscall.Getpgid(job.PID); err != nil || pgid != job.PID {
		t.Errorf("the job %d leads no process group of its own (pgid %d, %v)", job.PID, pgid, err)
	}
	if !strings.HasPrefix(status.Describe(), "backing up org/Flash-GGUF:Q4_K_M · copying Flash-Q4_K_M.gguf") {
		t.Errorf("the running job reads %q", status.Describe())
	}

	jobs := &Jobs{Root: w.Root, Terminate: procs.System{}.TerminateGroup}
	if _, was, err := jobs.Stop(); err != nil || !was {
		t.Fatalf("stop answered was=%v err=%v, want it to find the running job", was, err)
	}
	final := awaitStatus(t, w.Root, "the job to stop", func(s Status) bool { return !s.Running })
	if final.State() != string(Stopped) || final.Job.Targets[0].Outcome != Stopped {
		t.Errorf("the stopped job reads %q:\n%s", final.State(), outcomes(final.Job))
	}
	partial := filepath.Join(w.Dir, "models--org--Flash-GGUF", partialDir, revNew, "Flash-Q4_K_M.gguf")
	if info, err := os.Stat(partial); err != nil || info.Size() < 2048 || info.Size() >= 8192 {
		t.Errorf("stop did not leave the unfinished copy: %v", err)
	}
	if _, was, err := jobs.Stop(); was || err != nil {
		t.Errorf("a second stop found a job: was=%v err=%v", was, err)
	}
}

// A job killed mid-copy leaves a record whose process is gone with no outcome,
// which reads as interrupted, and an unfinished copy; the next backup of that
// item continues it and verifies it.
func TestAJobKilledMidCopyIsInterruptedAndContinued(t *testing.T) {
	w := newJobWorld(t)
	data := w.cached("models--org--Flash-GGUF").main(revNew).file(revNew, "Flash-Q4_K_M.gguf", 8192)
	gate := filepath.Join(t.TempDir(), "gate")

	detached(t, w, gate, 3072, "org/Flash-GGUF:Q4_K_M")
	status := awaitStatus(t, w.Root, "the job to copy 3 KiB", func(s Status) bool {
		return s.Running && s.Job != nil && s.Job.Done >= 3072
	})
	if err := (procs.System{}).KillGroup(status.Job.PID); err != nil {
		t.Fatal(err)
	}
	killed := awaitStatus(t, w.Root, "the lock to come free", func(s Status) bool { return !s.Running })
	if killed.State() != "interrupted" || !strings.Contains(killed.Describe(), "interrupted") {
		t.Errorf("a killed job reads %q: %q", killed.State(), killed.Describe())
	}

	var from int64 = -1
	w.runner.rewind = 1024
	w.runner.resumed = func(at int64) { from = at }
	job := w.backup("org/Flash-GGUF:Q4_K_M")
	if job.Outcome != Succeeded {
		t.Fatalf("the next backup ended %s:\n%s", job.Outcome, outcomes(job))
	}
	if from != 2048 {
		t.Errorf("the next backup copied from byte %d, want it to continue the unfinished 3 KiB at 2 KiB", from)
	}
	kept := filesUnder(t, filepath.Join(w.Dir, "models--org--Flash-GGUF", filesDir))
	if kept[revNew+"/Flash-Q4_K_M.gguf"] != sha(data) {
		t.Error("the continued copy is not the cache's bytes")
	}
}

// A second request refuses while a detached job runs, naming it, and starts
// nothing.
func TestASecondRequestRefusesWhileTheDetachedJobRuns(t *testing.T) {
	w := newJobWorld(t)
	w.cached("models--org--Flash-GGUF").main(revNew).file(revNew, "Flash-Q4_K_M.gguf", 8192)
	detached(t, w, filepath.Join(t.TempDir(), "gate"), 1024, "org/Flash-GGUF:Q4_K_M")
	awaitStatus(t, w.Root, "the job to start copying", func(s Status) bool { return s.Running && s.Job != nil && s.Job.Done >= 1024 })

	spawned := false
	jobs := w.jobs()
	jobs.Spawn = func(*os.File, *os.File) (int, error) { spawned = true; return 0, nil }
	_, err := jobs.Start(context.Background(), Request{Op: OpBackup, Dir: w.Dir, CacheRoot: w.Cache, Targets: w.targets("org/Flash-GGUF:Q4_K_M")})
	var refused *RunningError
	if !errors.As(err, &refused) || spawned || !strings.Contains(err.Error(), "backing up org/Flash-GGUF:Q4_K_M") {
		t.Errorf("a second request answered %v (spawned %v), want a refusal naming the running job", err, spawned)
	}
}

// The job's lock goes no further than the job: a process the job starts —
// caffeinate, on macOS — does not inherit it, so the lock comes free the moment
// the job ends, whatever it left running.
func TestTheJobsLockEndsWithTheJob(t *testing.T) {
	w := newJobWorld(t)
	w.cached("models--org--Flash-GGUF").main(revNew).file(revNew, "Flash-Q4_K_M.gguf", 2048)
	holder := filepath.Join(t.TempDir(), "holder")
	t.Cleanup(func() {
		if data, err := os.ReadFile(holder); err == nil {
			if pid, err := strconv.Atoi(string(data)); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})

	detachedWith(t, w, []string{"CRIA_TEST_HOLDER=" + holder}, "", 0, "org/Flash-GGUF:Q4_K_M")
	ended := awaitStatus(t, w.Root, "the job to record its outcome", func(s Status) bool { return s.Job != nil && s.Job.Outcome != "" })
	if ended.Job.Outcome != Succeeded {
		t.Fatalf("the job ended %s:\n%s", ended.Job.Outcome, outcomes(ended.Job))
	}
	if _, err := os.Stat(holder); err != nil {
		t.Fatalf("the job started no child: %v", err)
	}
	pid := ended.Job.PID
	deadline := time.Now().Add(20 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the job %d did not exit", pid)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if status, err := readStatus(w.Root); err != nil || status.Running {
		t.Errorf("with the job gone and its child still running, the lock reads running=%v (%v)", status.Running, err)
	}
}

// A job runs long enough for the collector to run many times, and the lock it
// was handed is held all the while: after collections a second process still
// reads it running, a second request still refuses, and stop still reaches it.
func TestTheJobHoldsItsLockThroughAGarbageCollection(t *testing.T) {
	w := newJobWorld(t)
	w.cached("models--org--Flash-GGUF").main(revNew).file(revNew, "Flash-Q4_K_M.gguf", 8192)
	gate, collected := filepath.Join(t.TempDir(), "gate"), filepath.Join(t.TempDir(), "collected")
	detachedWith(t, w, []string{"CRIA_TEST_COLLECTED=" + collected}, gate, 2048, "org/Flash-GGUF:Q4_K_M")
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(collected); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the job did not say it had collected garbage")
		}
		time.Sleep(5 * time.Millisecond)
	}

	status, err := readStatus(w.Root)
	if err != nil || !status.Running {
		t.Fatalf("after collections the job reads running=%v (%v): %q", status.Running, err, status.Describe())
	}
	spawned := false
	jobs := w.jobs()
	jobs.Spawn = func(*os.File, *os.File) (int, error) { spawned = true; return 0, nil }
	jobs.Terminate = procs.System{}.TerminateGroup
	_, err = jobs.Start(context.Background(), Request{Op: OpBackup, Dir: w.Dir, CacheRoot: w.Cache, Targets: w.targets("org/Flash-GGUF:Q4_K_M")})
	var refused *RunningError
	if !errors.As(err, &refused) || spawned {
		t.Errorf("a second request after collections answered %v (spawned %v), want it refused", err, spawned)
	}
	if _, was, err := jobs.Stop(); err != nil || !was {
		t.Fatalf("stop after collections answered was=%v err=%v, want it to reach the job", was, err)
	}
	final := awaitStatus(t, w.Root, "the job to stop", func(s Status) bool { return !s.Running && s.Job != nil && s.Job.Outcome != "" })
	if final.State() != string(Stopped) {
		t.Errorf("the stopped job reads %q", final.State())
	}
}
