package backup

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"

	"cria/internal/hubcache"
)

// Runner is what a job runs with. The exported fields are the world — the
// state root its record lives under, the disk, the cache walk, the clock and
// the hold on idle sleep — and production wires them once; the unexported ones
// are a test's view inside a copy, nil otherwise.
type Runner struct {
	Root      string // cria's state root
	Disk      Disk
	ReadCache func(root string) (*hubcache.Cache, error)
	Now       func() time.Time
	// Awake holds off idle sleep for as long as the job runs, on macOS, where a
	// sleeping Mac drops the share (docs/specs/BACKUP.md, The job). It returns
	// the hold's release; nil holds nothing.
	Awake func(pid int) (release func())
	// Every is how often a copy's progress is written to the record.
	Every time.Duration
	// Served is the servers running now, which a restore asks before each
	// target: a server started on a missing model is fetching the same files.
	// nil runs none.
	Served func() ([]hubcache.Served, error)

	rewind    int64                          // resumeBack when zero
	chunk     int                            // the copy's chunk; chunkBytes when zero
	afterCopy func(path string)              // between a copy and its read-back
	paced     func(done int64)               // after every chunk written
	resumed   func(from int64)               // where a copy started
	openSrc   func(string) (*os.File, error) // how a cached file is opened; os.Open when nil
	synced    func(path string)              // after a restore flushed a file or a directory
}

func (r *Runner) rewindBytes() int64 {
	if r.rewind > 0 {
		return r.rewind
	}
	return resumeBack
}

func (r *Runner) chunkSize() int {
	if r.chunk > 0 {
		return r.chunk
	}
	return chunkBytes
}

func (r *Runner) openSource(path string) (*os.File, error) {
	if r.openSrc != nil {
		return r.openSrc(path)
	}
	return os.Open(path)
}

// errVolumeChanged stops a job whose folder is no longer on the volume it
// started on: a share unmounted mid-run leaves its mount point on the system
// disk, and nothing more is written there (docs/specs/BACKUP.md, The folder).
var errVolumeChanged = errors.New("the backup folder is no longer on the volume the job started on — the share was unmounted, or something else is mounted there; nothing more was written")

// jobState is one running job: its record, and what it has noted.
type jobState struct {
	runner  *Runner
	ctx     context.Context
	job     *Job
	volume  uint64
	written time.Time // when the record was last written for progress
}

func (st *jobState) now() time.Time { return st.runner.Now().UTC() }

// guard runs before every write into the folder.
func (st *jobState) guard() error {
	volume, err := st.runner.Disk.Volume(st.job.Dir)
	if err != nil || volume != st.volume {
		return errVolumeChanged
	}
	return nil
}

// save writes the record, as the job's every change of state does.
func (st *jobState) save() {
	st.written = st.now()
	// A record that cannot be written leaves the views a stale one; the job's
	// work does not depend on it, so it goes on.
	_ = writeRecord(st.runner.Root, st.job)
}

func (st *jobState) setFile(name, phase string) {
	st.job.File, st.job.Phase = name, phase
	st.save()
}

// progress notes how many of the job's bytes are done, writing the record no
// more often than Every.
func (st *jobState) progress(done int64) {
	st.job.Done = done
	if st.now().Sub(st.written) >= st.runner.Every {
		st.save()
	}
}

func (st *jobState) advance(bytes int64) { st.progress(st.job.Done + bytes) }

// Run is the job: the record a request left, worked through target by target.
// lock is the job's lock, handed down by the request that started it and held
// until the process ends. A target that fails is recorded with its reason and
// the job goes on; a stop, or a folder whose volume changed, ends it there.
func (r *Runner) Run(ctx context.Context, lock *os.File) error {
	if err := holdsJobLock(r.Root, lock); err != nil {
		return err
	}
	// The lock is what says the job runs, and an *os.File nothing refers to any
	// more is closed by its finalizer at the next collection — the flock with it,
	// a second into any real copy. Closing it here, as the last thing Run does,
	// keeps it referenced, and held, until the job's outcome is written.
	defer lock.Close()
	job, err := readRecord(r.Root)
	if err != nil {
		return err
	}
	if job == nil || job.PID != 0 || job.Outcome != "" {
		return errors.New("there is no backup job waiting to run; start one with `cria backup save`")
	}
	st := &jobState{runner: r, ctx: ctx, job: job}
	job.PID, job.Current = os.Getpid(), -1

	end := func(outcome Outcome, reason string) error {
		job.Outcome, job.Reason = outcome, reason
		job.Current, job.File, job.Phase = -1, "", ""
		job.Ended = st.now()
		return writeRecord(r.Root, job)
	}

	if err := Check(ctx, job.Dir, job.CacheRoot, r.Disk); err != nil {
		return end(Failed, err.Error())
	}
	if st.volume, err = r.Disk.Volume(job.Dir); err != nil {
		return end(Failed, err.Error())
	}
	work := st.backupTarget
	if job.Op == OpRestore {
		work = st.restoreTarget
	}
	st.save()
	if r.Awake != nil {
		defer r.Awake(job.PID)()
	}

	outcome, reason := Succeeded, ""
	for i := range job.Targets {
		target := &job.Targets[i]
		job.Current = i
		st.save()
		err := work(target)
		switch {
		case err == nil:
			target.Outcome = Succeeded
			continue
		case ctx.Err() != nil:
			target.Outcome, target.Reason = Stopped, "stopped; the copy in hand stays and the next "+string(job.Op)+" continues it"
			return end(Stopped, "")
		case errors.Is(err, errVolumeChanged):
			target.Outcome, target.Reason = Failed, err.Error()
			return end(Failed, err.Error())
		}
		target.Outcome, target.Reason = Failed, err.Error()
		outcome = Failed
	}
	return end(outcome, reason)
}

// holdsJobLock checks that lock is the job's lock, held: the process was
// started by a request, which handed it down, and not typed by hand.
func holdsJobLock(root string, lock *os.File) error {
	refuse := errors.New("`cria backup job` is the backup job's own command line; start a backup with `cria backup save`")
	if lock == nil {
		return refuse
	}
	held, err := lock.Stat()
	if err != nil {
		return refuse
	}
	named, err := os.Stat(jobPath(root, jobLock))
	if err != nil || !os.SameFile(held, named) {
		return refuse
	}
	// Taking a lock this open file already holds succeeds; taking one another
	// holds does not.
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return refuse
	}
	return nil
}
