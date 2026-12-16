package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"cria/internal/format"
	"cria/internal/hubcache"
)

// The request side of a job: what a key or a command asks for, checked on what
// cria can tell without the share, and the detached process that does it
// (docs/specs/BACKUP.md, The job). Everything that needs the share — room, a
// manifest that cannot be read, a record that does not count — is the job's to
// find, so a key never waits on the folder.

// RunningError refuses a request while a job runs: one job at a time per host.
type RunningError struct{ Status Status }

func (e *RunningError) Error() string {
	return "a backup job is already running — " + e.Status.Describe() + "; wait for it, or stop it with `cria backup stop`"
}

// Jobs starts, reads and stops the host's one job.
type Jobs struct {
	Root string // cria's state root
	Disk Disk
	Now  func() time.Time
	// Spawn starts the job's process detached, handing it the lock and its log.
	Spawn func(lock, log *os.File) (pid int, err error)
	// Terminate asks a process group to end (procs.System.TerminateGroup): the
	// job leads one of its own.
	Terminate func(pgid int) error

	// ReadCache walks the hub cache, for a delete's plan to say whether a copy is
	// the only one; nil walks it with hubcache.Read.
	ReadCache func(root string) (*hubcache.Cache, error)

	interrupt func(step string) error // a test's stop between a delete's steps; nil runs it through
}

// Request is one job asked for.
type Request struct {
	Op        Op
	Dir       string // the backup folder backup_dir names
	CacheRoot string
	Targets   []Target
}

// Start starts a job and returns its record as it was handed to the job. It
// refuses, starting nothing, when the folder is not usable or a job runs.
func (j *Jobs) Start(ctx context.Context, request Request) (*Job, error) {
	if len(request.Targets) == 0 {
		return nil, errors.New("nothing to " + string(request.Op))
	}
	// The lock first: it is local, where the folder's check asks the share, and a
	// share that hangs must not hang a request a running job refuses anyway.
	lock, busy, err := takeLock(j.Root)
	if err != nil {
		return nil, err
	}
	if busy {
		status, _ := readStatus(j.Root)
		status.Running = true
		return nil, &RunningError{Status: status}
	}
	// The lock goes to the job; this process lets go of its own copy of it once
	// the job holds it, or at once when it could not be started.
	defer lock.Close()
	if err := Check(ctx, request.Dir, request.CacheRoot, j.Disk); err != nil {
		return nil, err
	}

	job := &Job{
		Op: request.Op, Started: j.Now().UTC(), Dir: request.Dir, CacheRoot: request.CacheRoot,
		Targets: request.Targets, Current: -1,
	}
	for _, t := range job.Targets {
		job.Total += t.Bytes
	}
	if err := writeRecord(j.Root, job); err != nil {
		return nil, err
	}
	log, err := os.Create(jobPath(j.Root, jobLog))
	if err != nil {
		return nil, fmt.Errorf("cannot create the backup job's log: %w", err)
	}
	defer log.Close()
	if _, err := j.Spawn(lock, log); err != nil {
		job.Outcome, job.Reason, job.Ended = Failed, "the job could not be started: "+err.Error(), j.Now().UTC()
		_ = writeRecord(j.Root, job)
		return nil, fmt.Errorf("cannot start the backup job: %w", err)
	}
	return job, nil
}

// Status is the job as the state tree has it now.
func (j *Jobs) Status() (Status, error) { return readStatus(j.Root) }

// Stop asks the running job to end, and says whether one was running. The copy
// in hand stays as an unfinished copy, and the next job on it continues it.
func (j *Jobs) Stop() (Status, bool, error) {
	status, err := readStatus(j.Root)
	if err != nil || !status.Running {
		return status, false, err
	}
	if status.Job == nil || status.Job.PID == 0 {
		return status, true, errors.New("the backup job is still starting; stop it again in a moment")
	}
	if err := j.Terminate(status.Job.PID); err != nil {
		return status, true, err
	}
	return status, true, nil
}

// SpawnSelf starts this binary as the job: `cria backup job`, in a session of
// its own like a server, so a closing terminal reaches it no more than closing
// cria does. The lock is its fourth file (fd 3); its output goes to the log.
func SpawnSelf(lock, log *os.File) (int, error) {
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	return spawnDetached(exec.Command(self, "backup", "job"), lock, log)
}

// spawnDetached starts a command as the job.
func spawnDetached(cmd *exec.Cmd, lock, log *os.File) (int, error) {
	cmd.Stdin = nil
	cmd.Stdout, cmd.Stderr = log, log
	cmd.ExtraFiles = []*os.File{lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	// The job reparents once this cria exits; its record and its lock say what
	// became of it, so no exit status is collected.
	_ = cmd.Process.Release()
	return pid, nil
}

// InheritedLock is the lock a request handed the job: its fourth file. It is
// marked close-on-exec as the job takes it, so no process the job starts —
// caffeinate, or anything later — holds "a job runs" after the job is gone.
// The file closes its descriptor when it is collected: Runner.Run holds it to
// the end.
func InheritedLock() *os.File {
	syscall.CloseOnExec(3)
	return os.NewFile(3, "job.lock")
}

// targetError refuses a request's target by what the cache says of it.
type targetError struct {
	Ref    string
	Reason string
}

func (e *targetError) Error() string { return e.Ref + ": " + e.Reason }

// ResolveBackup reads the targets a request names, as an entry spells its
// model — repo, or repo:quant, with datasets/ or spaces/ in front for those
// namespaces — against the cache. A GGUF repository named without a quant is
// every item in it, and refuses whole when any of them is incomplete (settled
// 2026-12-16, user). Only a complete item is backed up.
func ResolveBackup(cache *hubcache.Cache, refs []string) ([]Target, error) {
	var targets []Target
	seen := map[Target]bool{}
	add := func(t Target) {
		key := Target{Repo: t.Repo, Type: t.Type, Label: t.Label}
		if !seen[key] {
			seen[key] = true
			targets = append(targets, t)
		}
	}
	for _, ref := range refs {
		repoType, id, quant := parseRef(ref)
		repo := findRepo(cache, id, repoType)
		if repo == nil {
			return nil, &targetError{Ref: ref, Reason: "the cache holds no such repository"}
		}
		switch {
		case repo.Kind == hubcache.KindGGUF && quant == "":
			var incomplete, spread []string
			for _, item := range repo.Items {
				switch current, _ := repo.Current(item.Label); {
				case current.Spread:
					spread = append(spread, item.Label+" ("+leftOutNames(current)+")")
				case !current.Whole:
					incomplete = append(incomplete, item.Label)
				}
			}
			if reason := notWholeItems(incomplete, spread); reason != "" {
				return nil, &targetError{Ref: ref, Reason: reason}
			}
			if len(repo.Items) == 0 {
				return nil, &targetError{Ref: ref, Reason: "the repository holds no quant"}
			}
			for _, item := range repo.Items {
				add(Target{Repo: repo.ID, Type: repo.Type, Label: item.Label, Bytes: unitBytes(repo, item.Label)})
			}
		case repo.Kind == hubcache.KindGGUF:
			labels := make([]string, len(repo.Items))
			for i := range repo.Items {
				labels[i] = repo.Items[i].Label
			}
			at, found := hubcache.MatchQuant(labels, quant)
			if !found {
				return nil, &targetError{Ref: ref, Reason: "the cache holds no such quant of it; it holds " + strings.Join(labels, ", ")}
			}
			item := repo.Items[at]
			if current, _ := repo.Current(item.Label); !current.Whole {
				return nil, &targetError{Ref: ref, Reason: notWhole(current)}
			}
			add(Target{Repo: repo.ID, Type: repo.Type, Label: item.Label, Bytes: unitBytes(repo, item.Label)})
		case quant != "":
			return nil, &targetError{Ref: ref, Reason: "the repository is one unit, backed up whole; name it without a quant"}
		default:
			if current, _ := repo.Current(""); !current.Whole {
				return nil, &targetError{Ref: ref, Reason: notWhole(current)}
			}
			add(Target{Repo: repo.ID, Type: repo.Type, Bytes: unitBytes(repo, "")})
		}
	}
	return targets, nil
}

// ResolveAll is `save --all`: every complete item in the cache whose current
// revision has no verified copy in the folder yet, in the cache's own order.
func ResolveAll(cache *hubcache.Cache, folder *Folder) []Target {
	var targets []Target
	for i := range cache.Repos {
		repo := &cache.Repos[i]
		labels := []string{""}
		if repo.Kind == hubcache.KindGGUF {
			labels = labels[:0]
			for _, item := range repo.Items {
				labels = append(labels, item.Label)
			}
		}
		for _, label := range labels {
			if !wholeUnit(repo, label) {
				continue
			}
			if _, backed := folder.CopyOf(repo, label); backed {
				continue
			}
			targets = append(targets, Target{Repo: repo.ID, Type: repo.Type, Label: label, Bytes: unitBytes(repo, label)})
		}
	}
	sort.SliceStable(targets, func(i, j int) bool { return targets[i].Ref() < targets[j].Ref() })
	return targets
}

// wholeUnit says whether the cache's current revision names the unit whole:
// the only unit a backup takes (docs/specs/BACKUP.md, Backup).
func wholeUnit(repo *hubcache.Repo, label string) bool {
	current, found := repo.Current(label)
	return found && current.Whole
}

// unitBytes is what a backup of the unit copies at most: each file its current
// revision names.
func unitBytes(repo *hubcache.Repo, label string) int64 {
	current, _ := repo.Current(label)
	var bytes int64
	for _, file := range current.Files {
		bytes += file.Bytes
	}
	return bytes
}

// notWhole says why the cache holds no whole copy of a unit to back up.
//
// A spread unit is refused in the words of what cria can tell: the cache holds
// files of it its current revision does not name. An update stopped half-way
// looks so, and so do updates that finished — a file upstream re-cut into
// shards or back, a file upstream dropped and still named by an older
// snapshot — and refusing them all is the safe side: a backup of the current
// revision alone could leave out a file the model needs.
func notWhole(current hubcache.CurrentUnit) string {
	if current.Spread {
		return fmt.Sprintf("the cache holds files of it that its current revision %s does not name (%s), so cria cannot tell which copy of it is the model; %s",
			format.ShortRevision(current.Revision), leftOutNames(current), refetchWords)
	}
	return "it is incomplete in the cache; wait for the download, or delete the unfinished copy"
}

// refetchWords is what clears a spread refusal.
const refetchWords = "delete it and download it again, and the fresh copy can be backed up"

// leftOutNames is the files a spread unit's current revision does not name, each
// name once.
func leftOutNames(current hubcache.CurrentUnit) string {
	var names []string
	for _, file := range current.LeftOut {
		if !slices.Contains(names, file.Name) {
			names = append(names, file.Name)
		}
	}
	return strings.Join(names, ", ")
}

// notWholeItems is a GGUF repository's refusal, naming its items that are not
// whole; empty when every one is.
func notWholeItems(incomplete, spread []string) string {
	var parts []string
	if len(incomplete) > 0 {
		parts = append(parts, fmt.Sprintf("%s %s incomplete in the cache", strings.Join(incomplete, ", "), isAre(len(incomplete))))
	}
	if len(spread) > 0 {
		parts = append(parts, fmt.Sprintf("the cache holds files of %s that %s current revision does not name", strings.Join(spread, ", "), itsTheir(len(spread))))
	}
	switch {
	case len(parts) == 0:
		return ""
	case len(spread) == 0:
		return parts[0] + "; wait for the download, or delete what is unfinished, and back the repository up then"
	}
	return strings.Join(parts, "; ") + "; delete those quants and download them again, and the fresh copies can be backed up"
}

func itsTheir(n int) string {
	if n == 1 {
		return "its"
	}
	return "their"
}

// parseRef splits a target as an entry spells it.
func parseRef(ref string) (hubcache.RepoType, string, string) {
	repoType := hubcache.RepoModel
	for _, namespace := range []hubcache.RepoType{hubcache.RepoDataset, hubcache.RepoSpace} {
		if rest, ok := strings.CutPrefix(ref, string(namespace)+"s/"); ok {
			repoType, ref = namespace, rest
		}
	}
	id, quant, _ := strings.Cut(ref, ":")
	return repoType, id, quant
}

func isAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}
