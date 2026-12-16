package cli

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"cria/internal/backup"
	"cria/internal/format"
	"cria/internal/hubcache"
	"cria/internal/procs"
	"cria/internal/serve"
)

// The backup job's verbs: save starts one, stop ends it, and job is the job
// itself — the command line the detached process runs, so `ps` can name it
// (docs/specs/CLI.md).

// backupJobs is the request side of the host's one job.
type backupJobs interface {
	Start(ctx context.Context, request backup.Request) (*backup.Job, error)
	Status() (backup.Status, error)
	Stop() (backup.Status, bool, error)
}

// newJobs is the request side over the real state tree.
func newJobs() (backupJobs, error) {
	root, err := serve.Root()
	if err != nil {
		return nil, err
	}
	return &backup.Jobs{
		Root: root, Disk: backup.SystemDisk(), Now: time.Now,
		Spawn: backup.SpawnSelf, Terminate: procs.System{}.TerminateGroup,
	}, nil
}

// runBackupJob is `cria backup job`: the record a request left, run to its end
// with the lock the request handed down. SIGTERM — what stop sends — and a
// Ctrl-C end it between two chunks, leaving the copy in hand.
func runBackupJob(ctx context.Context) error {
	root, err := serve.Root()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, os.Interrupt)
	defer stop()
	runner := &backup.Runner{
		Root: root, Disk: backup.SystemDisk(), ReadCache: hubcache.Read, Now: time.Now,
		Awake: backup.HoldAwake, Every: time.Second,
	}
	return runner.Run(ctx, backup.InheritedLock())
}

// backupPlaces is the folder backup_dir names and the cache root, or the exit
// code that refuses without them.
func (a *app) backupPlaces() (dir, root string, code int) {
	tree, err := a.tree()
	if err != nil {
		return "", "", a.fail("backup: %v", err)
	}
	dir = tree.Settings.BackupDir
	if dir == "" {
		return "", "", a.fail("backup: backup_dir is not set in %s; set it to the absolute path of a folder on another disk (`cria docs` lists the key)",
			filepath.Join(tree.Root, configFile))
	}
	root, err = a.cacheRoot()
	if err != nil {
		return "", "", a.fail("backup: %v", err)
	}
	return dir, root, exitOK
}

// backupRefusal is the exit code for an error reading or checking the folder:
// an unusable one says why and what clears it.
func (a *app) backupRefusal(err error) int {
	var unusable *backup.UnusableError
	switch {
	case err == nil:
		return exitOK
	case errors.As(err, &unusable):
		return a.fail("backup: %v; %s", unusable, unusable.Remedy())
	}
	return a.fail("backup: %v", err)
}

// jobLine is the job in the listing's second line: what it is doing, or how
// the last one ended; empty when no job ever ran.
func (a *app) jobLine() string {
	jobs, err := a.jobs()
	if err != nil {
		return "job: " + err.Error()
	}
	status, err := jobs.Status()
	switch {
	case err != nil:
		return "job: " + err.Error()
	case status.Job == nil && !status.Running:
		return ""
	}
	return "job: " + status.Describe()
}

// backupSave is `cria backup save <repo[:quant]>... [--wait]` and `save --all
// [--wait]`: start a backup job. What cria can tell without the share refuses
// here, starting nothing; what needs the share is the job's to find. --all is
// the one form that reads the folder, since what it takes is what the folder
// does not hold yet.
func (a *app) backupSave(args []string) int {
	var wait, all bool
	var unknown string
	refs := args[:0:0]
	for _, arg := range args {
		switch {
		case arg == "--wait":
			wait = true
		case arg == "--all":
			all = true
		case strings.HasPrefix(arg, "-"):
			if unknown == "" {
				unknown = arg
			}
		default:
			refs = append(refs, arg)
		}
	}
	args = refs
	switch {
	case unknown != "":
		return a.usage("backup save: unknown flag %s; usage: %s", unknown, backupSynopsis)
	case all && len(args) > 0:
		return a.usage("backup save: --all takes no targets; usage: %s", backupSynopsis)
	case !all && len(args) == 0:
		return a.usage("backup save: name what to back up, or --all; usage: %s", backupSynopsis)
	}

	dir, root, code := a.backupPlaces()
	if code != exitOK {
		return code
	}
	cache, err := a.readCache(root)
	if err != nil {
		return a.fail("backup save: %v", err)
	}

	var targets []backup.Target
	if all {
		folder, err := backup.Read(context.Background(), dir, root, a.backupDisk)
		if code := a.backupRefusal(err); code != exitOK {
			return code
		}
		if targets = backup.ResolveAll(cache, folder); len(targets) == 0 {
			a.printf("nothing to back up: every complete item in the cache has a verified copy\n")
			return exitOK
		}
	} else if targets, err = backup.ResolveBackup(cache, args); err != nil {
		return a.fail("backup save: %v", err)
	}

	jobs, err := a.jobs()
	if err != nil {
		return a.fail("backup save: %v", err)
	}
	started, err := jobs.Start(context.Background(), backup.Request{Op: backup.OpBackup, Dir: dir, CacheRoot: root, Targets: targets})
	if err != nil {
		return a.backupRefusal(err)
	}
	var total int64
	named := make([]string, len(targets))
	for i, t := range targets {
		named[i], total = t.Ref(), total+t.Bytes
	}
	a.printf("started a backup of %s (%s) into %s\n", strings.Join(named, ", "), format.Bytes(total), dir)
	if !wait {
		a.printf("cria backup shows its progress; cria backup stop ends it\n")
		return exitOK
	}
	return a.awaitJob(jobs, started)
}

// awaitJob is --wait: the record, read until the job ends, then each target's
// outcome. Exit 0 only when every target succeeded. It follows the job this
// command started, by when it started: a record of another job means this one
// ended and the next is not its outcome.
func (a *app) awaitJob(jobs backupJobs, started *backup.Job) int {
	for {
		status, err := jobs.Status()
		if err != nil {
			return a.fail("backup: %v", err)
		}
		if !status.Running && status.Job == nil {
			return a.fail("backup: the job's record is gone; cria backup says what the folder holds now")
		}
		if status.Job != nil && !status.Job.Started.Equal(started.Started) {
			return a.fail("backup: the job this command started has ended and another has started since; cria backup says what the folder holds now")
		}
		// The job holds its lock from the moment it is spawned, so a free lock
		// is a job that ended — with its outcome, or interrupted without one.
		if !status.Running && status.Job != nil {
			for _, t := range status.Job.Targets {
				word := string(t.Outcome)
				if word == "" {
					word = "not started"
				}
				if t.Reason != "" {
					word += ": " + t.Reason
				}
				a.printf("  %s  %s\n", t.Ref(), word)
			}
			a.printf("%s\n", status.Describe())
			if status.State() == string(backup.Succeeded) {
				return exitOK
			}
			return exitFailure
		}
		time.Sleep(a.poll)
	}
}

// backupStop is `cria backup stop`: end the running job, and say whether there
// was one. The copy in hand stays, and the next backup of it continues it.
func (a *app) backupStop(args []string) int {
	if len(args) > 0 {
		return a.usage("backup stop: takes no arguments; usage: %s", backupSynopsis)
	}
	jobs, err := a.jobs()
	if err != nil {
		return a.fail("backup stop: %v", err)
	}
	status, was, err := jobs.Stop()
	switch {
	case err != nil:
		return a.fail("backup stop: %v", err)
	case !was:
		a.printf("no backup job is running\n")
		return exitOK
	}
	a.printf("asked the job to stop: %s; the copy in hand stays, and the next backup continues it\n", status.Describe())
	return exitOK
}

// backupJob is `cria backup job`, the job's own command line.
func (a *app) backupJob(args []string) int {
	if len(args) > 0 {
		return a.usage("backup job: takes no arguments")
	}
	if err := a.runJob(context.Background()); err != nil {
		return a.fail("backup job: %v", err)
	}
	return exitOK
}
