package backup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"cria/internal/format"
	"cria/internal/hubcache"
)

// A backup or a restore runs as a job: a detached cria process that outlives
// the cria that asked for it, as a server does (docs/specs/BACKUP.md, The job).
// Its state is one record under cria's state tree, which the job alone writes
// once it runs, and one lock the job holds for as long as it lives:
//
//	~/.local/state/cria/backup/
//	├── job.json   what the job is doing, or what the last one did
//	├── job.lock   held by the running job; free when none runs
//	└── job.log    the job's own output, for a crash's trace; nothing reads it
//
// The lock is what says a job runs, not the pid: the kernel lets go of it the
// moment the process ends, however it ends, so a record whose job is gone with
// no outcome reads as interrupted, and a recycled pid can never pass for a job.

// The job's files under the state root.
const (
	jobDir    = "backup"
	jobRecord = "job.json"
	jobLock   = "job.lock"
	jobLog    = "job.log"
)

// Op is what a job does.
type Op string

const (
	OpBackup  Op = "backup"
	OpRestore Op = "restore"
)

// Outcome is how a target, or a job, ended. A running one has none.
type Outcome string

const (
	Succeeded Outcome = "succeeded"
	Failed    Outcome = "failed"
	Stopped   Outcome = "stopped"
)

// Target is one unit a job works on: a GGUF quant, or a repository that is one
// unit whole (Label empty), as the cache view selects them.
type Target struct {
	Repo  string            `json:"repo"`
	Type  hubcache.RepoType `json:"type"`
	Label string            `json:"label,omitempty"`
	Bytes int64             `json:"bytes"` // what the unit holds, as the request found it

	Outcome Outcome `json:"outcome,omitempty"`
	Reason  string  `json:"reason,omitempty"` // why it failed
}

// Ref is the target spelled as an entry spells its model: repo, or repo:quant,
// with the Hub namespace in front where it is not a model.
func (t Target) Ref() string {
	id := t.Repo
	if t.Type != hubcache.RepoModel {
		id = string(t.Type) + "s/" + id
	}
	return format.HubReference(id, t.Label)
}

// Job is the job's record (docs/specs/BACKUP.md, The job): what it is doing,
// its targets and their outcomes, the file in hand, bytes done of bytes to do,
// and when it started. The record of the last job stays until the next starts.
type Job struct {
	Op        Op        `json:"op"`
	PID       int       `json:"pid"` // zero until the job has started running
	Started   time.Time `json:"started"`
	Ended     time.Time `json:"ended,omitzero"`
	Dir       string    `json:"dir"`        // the backup folder
	CacheRoot string    `json:"cache_root"` // the hub cache it reads
	Targets   []Target  `json:"targets"`

	Current int    `json:"current"`        // the target in hand, -1 when none is
	File    string `json:"file,omitempty"` // the file in hand, as the repository names it
	Phase   string `json:"phase,omitempty"`
	Done    int64  `json:"done"`
	Total   int64  `json:"total"`

	Outcome Outcome `json:"outcome,omitempty"`
	Reason  string  `json:"reason,omitempty"` // why the job itself stopped early, beyond its targets' reasons
}

// The phases of the file in hand.
const (
	PhaseCopying  = "copying"
	PhaseChecking = "checking"
)

// WorksOn says whether one of the job's targets is in the repository.
func (r *Job) WorksOn(id string, repoType hubcache.RepoType) bool {
	for _, t := range r.Targets {
		if t.Repo == id && t.Type == repoType {
			return true
		}
	}
	return false
}

// Status is what the state tree says of the job right now.
type Status struct {
	Job     *Job // the running job's, or the last one's; nil when no job ever ran
	Running bool // a job holds the lock
}

// State is the one word a status reads as: running, the last job's outcome,
// interrupted for a record whose job is gone without one, or empty when there is
// no record.
func (s Status) State() string {
	switch {
	case s.Running:
		return "running"
	case s.Job == nil:
		return ""
	case s.Job.Outcome == "":
		return "interrupted"
	}
	return string(s.Job.Outcome)
}

// Describe is the job in one line, the same words wherever it is shown: what it
// does, to what, and how far it is — or how the last one ended.
func (s Status) Describe() string {
	r := s.Job
	if r == nil {
		return "no backup job has run"
	}
	var target string
	if r.Current >= 0 && r.Current < len(r.Targets) {
		target = r.Targets[r.Current].Ref()
	}
	if s.Running {
		line := fmt.Sprintf("a %s job is starting", r.Op)
		if target != "" {
			line = runningWord(r.Op) + " " + target
			if r.File != "" {
				line += " · " + r.Phase + " " + r.File
			}
		}
		return line + fmt.Sprintf(" · %s of %s", format.Bytes(r.Done), format.Bytes(r.Total))
	}
	failed := 0
	for _, t := range r.Targets {
		if t.Outcome == Failed {
			failed++
		}
	}
	switch s.State() {
	case "interrupted":
		return fmt.Sprintf("the last %s job was interrupted (started %s)", r.Op, r.Started.Local().Format(time.DateTime))
	case string(Succeeded):
		return fmt.Sprintf("the last %s job succeeded: %s", r.Op, targetCount(len(r.Targets)))
	case string(Stopped):
		return fmt.Sprintf("the last %s job was stopped", r.Op)
	}
	line := fmt.Sprintf("the last %s job failed: %d of %s", r.Op, failed, targetCount(len(r.Targets)))
	if r.Reason != "" {
		line += " — " + r.Reason
	}
	return line
}

func runningWord(op Op) string {
	if op == OpRestore {
		return "restoring"
	}
	return "backing up"
}

func targetCount(n int) string {
	if n == 1 {
		return "1 target"
	}
	return fmt.Sprintf("%d targets", n)
}

// jobPath is one of the job's files under a state root.
func jobPath(root, name string) string { return filepath.Join(root, jobDir, name) }

// ReadStatus reads the job's record and whether a job holds the lock. Both live
// on the local disk, so this is cheap enough for a frame's tick.
func ReadStatus(root string) (Status, error) {
	running, err := lockHeld(root)
	if err != nil {
		return Status{}, err
	}
	record, err := readRecord(root)
	if err != nil {
		return Status{Running: running}, err
	}
	return Status{Job: record, Running: running}, nil
}

// readRecord reads the record strictly (CODING-RULES §16): a record that does
// not decode is refused with its fix, never repaired. No record is nil.
func readRecord(root string) (*Job, error) {
	path := jobPath(root, jobRecord)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read the backup job's record %s: %w", path, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var record Job
	if err := decoder.Decode(&record); err != nil || !record.valid() {
		return nil, fmt.Errorf("the backup job's record %s is not one cria writes; delete it, and stop the pid it names if that still runs", path)
	}
	return &record, nil
}

// valid is the record's own sense: an op cria runs, a target list, a current
// target inside it.
func (r *Job) valid() bool {
	return (r.Op == OpBackup || r.Op == OpRestore) && len(r.Targets) > 0 &&
		r.Current >= -1 && r.Current < len(r.Targets) && r.Dir != "" && !r.Started.IsZero()
}

// writeRecord replaces the record whole: written under a temporary name and
// renamed, so a reader never sees half of one.
func writeRecord(root string, record *Job) error {
	dir := filepath.Join(root, jobDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("cannot create %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	temp := jobPath(root, jobRecord+".tmp")
	if err := os.WriteFile(temp, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("cannot write the backup job's record: %w", err)
	}
	if err := os.Rename(temp, jobPath(root, jobRecord)); err != nil {
		return fmt.Errorf("cannot write the backup job's record: %w", err)
	}
	return nil
}

// takeLock opens the lock file and takes it, without waiting. busy says another
// holder has it: a job runs.
func takeLock(root string) (lock *os.File, busy bool, err error) {
	if err := os.MkdirAll(filepath.Join(root, jobDir), 0o755); err != nil {
		return nil, false, err
	}
	lock, err = os.OpenFile(jobPath(root, jobLock), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, false, fmt.Errorf("cannot open the backup job's lock: %w", err)
	}
	// A view asking whether a job runs holds the lock shared for an instant
	// (lockHeld), and taking it then fails as if a job held it. Only a job holds
	// it exclusive, which a shared ask would be refused by: so a refusal a shared
	// ask gets past is a reader, and the take is tried again.
	for attempt := 0; ; attempt++ {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return lock, false, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			lock.Close()
			return nil, false, fmt.Errorf("cannot take the backup job's lock: %w", err)
		}
		held, err := lockHeld(root)
		switch {
		case err != nil:
			lock.Close()
			return nil, false, err
		case held:
			lock.Close()
			return nil, true, nil
		case attempt == lockAttempts && deleting(root):
			// A delete from the backup holds the lock shared while it writes.
			lock.Close()
			return nil, false, errors.New("a delete from the backup is running; start the job again when it ends")
		case attempt == lockAttempts:
			lock.Close()
			return nil, false, errors.New("the backup job's lock is being read by another process the whole time; try again")
		}
		time.Sleep(time.Millisecond)
	}
}

// lockAttempts is how often a take that only a reader is in the way of is tried
// again: a reader holds the lock for an instant.
const lockAttempts = 20

// lockHeld says whether a job holds the lock. It asks with a shared lock, taken
// and let go at once, which only an exclusive holder — a job — refuses.
func lockHeld(root string) (bool, error) {
	lock, err := os.Open(jobPath(root, jobLock))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot open the backup job's lock: %w", err)
	}
	defer lock.Close()
	err = syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, syscall.EWOULDBLOCK):
		return true, nil
	}
	return false, fmt.Errorf("cannot ask the backup job's lock: %w", err)
}
