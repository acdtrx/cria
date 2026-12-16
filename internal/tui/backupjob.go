package tui

import (
	"context"
	"errors"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"

	"cria/internal/backup"
	"cria/internal/format"
	"cria/internal/hubcache"
)

// The backup job as the frame drives it (docs/specs/BACKUP.md, The job): the
// cache view's key starts one, the backup view's header follows it and its key
// stops it, and its end lands on the notice line in whichever view is up.
//
// The job's record and lock are local state, so the frame reads them on its
// tick as it reads the servers' records. Starting one checks the folder — a
// stat of the share — so it runs off the UI thread like every other read of the
// share; nothing a key does waits on it.

// jobs is the request side of the host's one job (internal/backup).
type jobs interface {
	Start(ctx context.Context, request backup.Request) (*backup.Job, error)
	Status() (backup.Status, error)
	Stop() (backup.Status, bool, error)
}

// The answers the job's commands come back with.
type (
	jobMsg struct {
		status backup.Status
		err    error
	}
	jobStartedMsg struct {
		job *backup.Job
		err error
	}
	jobStoppedMsg struct {
		status backup.Status
		was    bool
		err    error
	}
)

// readJob is the tick's look at the job.
func (m model) readJob() tea.Msg {
	status, err := m.host.jobs.Status()
	return jobMsg{status: status, err: err}
}

// jobObserved takes one look. A job this frame saw running that has ended is
// announced, and the folder it wrote to is read again (docs/specs/BACKUP.md,
// The folder: the folder is read when a job ends).
func (m model) jobObserved(msg jobMsg) (model, tea.Cmd) {
	if msg.err != nil {
		m.jobErr = msg.err
		return m, nil
	}
	before := m.job
	// Whether there is a job to stop is the stop key's to know.
	m.job, m.jobErr = msg.status, nil
	m = m.rebindContext()
	if msg.status.Running || msg.status.Job == nil {
		return m, nil
	}
	ended := msg.status.Job.Started
	// A job this frame saw running, or one it started itself: that one may end
	// before any tick sees it run, and is announced all the same.
	seen := before.Running && before.Job != nil && before.Job.Started.Equal(ended)
	ours := !m.ownJob.IsZero() && m.ownJob.Equal(ended)
	if !seen && !ours {
		return m, nil
	}
	m.ownJob = time.Time{}
	m.alert = alert{text: msg.status.Describe(), bad: msg.status.State() != string(backup.Succeeded)}
	if msg.status.State() == string(backup.Failed) {
		m.alert.text += firstFailure(msg.status.Job)
	}
	return m.askFolder()
}

// firstFailure names the first target that failed and why: the line has room
// for one, and the backup view's details are where all of them are.
func firstFailure(job *backup.Job) string {
	for _, t := range job.Targets {
		if t.Outcome == backup.Failed {
			return " — " + t.Ref() + ": " + t.Reason
		}
	}
	return ""
}

// backUpSelected is the cache view's key: back the highlighted row up — a
// quant, or a repository whole, which for a GGUF repository is every quant in it
// and refuses whole when one is incomplete (docs/specs/BACKUP.md, Backup).
func (m model) backUpSelected() (tea.Model, tea.Cmd) {
	selected, ok := m.selectedCacheRow()
	if !ok || m.cache == nil {
		return m, nil
	}
	if m.tree == nil || m.tree.Settings.BackupDir == "" {
		m.alert = alert{text: "no backup folder: set backup_dir in config.toml (cria docs lists the key)", bad: true}
		return m, nil
	}
	ref, ok := backupRef(selected)
	if !ok {
		m.alert = alert{text: "only a quant or a repository is backed up; this row is neither", bad: true}
		return m, nil
	}
	targets, err := backup.ResolveBackup(m.cache, []string{ref})
	if err != nil {
		m.alert = alert{text: err.Error(), bad: true}
		return m, nil
	}

	request := backup.Request{Op: backup.OpBackup, Dir: m.tree.Settings.BackupDir, CacheRoot: m.cache.Root, Targets: targets}
	start := m.host.jobs.Start
	m.alert = alert{text: "starting a backup of " + ref + "…"}
	return m, func() tea.Msg {
		job, err := start(context.Background(), request)
		return jobStartedMsg{job: job, err: err}
	}
}

// restoreSelected is the backup view's key: restore the highlighted row's
// current copy — a quant, or a repository whole, which for a GGUF repository is
// every quant the folder holds of it. What the frame can tell refuses here: the
// folder's last read, the cache's last walk and the servers' last observation;
// the job asks all three again before it copies (docs/specs/BACKUP.md, The job).
func (m model) restoreSelected() (tea.Model, tea.Cmd) {
	selected, ok := m.selectedBackupRow()
	folder := m.folder()
	if !ok || folder == nil || m.tree == nil {
		return m, nil
	}
	if selected.kind == keptOlderRow {
		m.alert = alert{text: "an older copy is never restored: only an item's current copy is", bad: true}
		return m, nil
	}
	if m.cache == nil {
		m.alert = alert{text: "the hub cache has not been read yet; try again in a moment", bad: true}
		return m, nil
	}
	label := ""
	if selected.item != nil {
		label = selected.item.Label
	}
	ref := backup.Target{Repo: selected.repo.ID, Type: selected.repo.Type, Label: label}.Ref()
	targets, err := backup.ResolveRestore(folder, m.cache, m.servedNow(), []string{ref})
	if err != nil {
		m.alert = alert{text: err.Error(), bad: true}
		return m, nil
	}

	request := backup.Request{Op: backup.OpRestore, Dir: folder.Dir, CacheRoot: m.cache.Root, Targets: targets}
	start := m.host.jobs.Start
	m.alert = alert{text: "starting a restore of " + ref + "…"}
	return m, func() tea.Msg {
		job, err := start(context.Background(), request)
		return jobStartedMsg{job: job, err: err}
	}
}

// backupRef is the target a cache row stands for, spelled as an entry spells it.
func backupRef(selected cacheRow) (string, bool) {
	switch selected.kind {
	case itemRow:
		return backup.Target{Repo: selected.repo.ID, Type: selected.repo.Type, Label: selected.item.Label}.Ref(), true
	case repoRow:
		return backup.Target{Repo: selected.repo.ID, Type: selected.repo.Type}.Ref(), true
	}
	return "", false
}

// jobStarted takes the start's answer.
func (m model) jobStarted(msg jobStartedMsg) (model, tea.Cmd) {
	var unusable *backup.UnusableError
	switch {
	case errors.As(msg.err, &unusable):
		m.alert = alert{text: unusable.Error() + "; " + unusable.Remedy(), bad: true}
		return m, nil
	case msg.err != nil:
		m.alert = alert{text: msg.err.Error(), bad: true}
		return m, nil
	}
	m.ownJob = msg.job.Started
	var total int64
	for _, t := range msg.job.Targets {
		total += t.Bytes
	}
	where := "n shows its progress"
	if m.view == viewBackup {
		where = "the header shows its progress"
	}
	m.alert = alert{text: fmt.Sprintf("started a %s of %s (%s); %s", msg.job.Op, targetWords(msg.job.Targets), format.Bytes(total), where)}
	// The job holds its lock from the moment it was spawned: read it now, so
	// the header and the end's notice do not wait a tick to know it runs.
	return m, m.readJob
}

// targetWords names a job's targets, the first and how many more.
func targetWords(targets []backup.Target) string {
	switch len(targets) {
	case 0:
		return "nothing"
	case 1:
		return targets[0].Ref()
	}
	return fmt.Sprintf("%s and %d more", targets[0].Ref(), len(targets)-1)
}

// stopJob is the backup view's key: ask the running job to end. The copy in
// hand stays, and the next backup of it continues it.
func (m model) stopJob() (tea.Model, tea.Cmd) {
	stop := m.host.jobs.Stop
	return m, func() tea.Msg {
		status, was, err := stop()
		return jobStoppedMsg{status: status, was: was, err: err}
	}
}

func (m model) jobStopped(msg jobStoppedMsg) (model, tea.Cmd) {
	switch {
	case msg.err != nil:
		m.alert = alert{text: msg.err.Error(), bad: true}
	case !msg.was:
		m.alert = alert{text: "no backup job is running"}
	default:
		m.alert = alert{text: "asked the job to stop; the copy in hand stays, and the next backup continues it"}
	}
	return m, m.readJob
}

// jobWorksOn is the refusal a cache-view delete meets while the running job
// works on that repository: a backup is reading those files, a restore writing
// them (docs/specs/CACHE.md). It asks the state tree now rather than trusting
// the last tick: the record and the lock are local, and a job started a second
// ago is the one that matters.
func (m model) jobWorksOn(repo *hubcache.Repo) error {
	status, err := m.host.jobs.Status()
	switch {
	case status.Running && status.Job == nil:
		return fmt.Errorf("%s: a backup job is running and its record cannot be read (%v); wait for it, or stop it with z in the backup view", repo.ID, err)
	case !status.Running || !status.Job.WorksOn(repo.ID, repo.Type):
		return nil
	}
	return fmt.Errorf("%s: the running backup job works on it (%s); wait for it, or stop it with z in the backup view",
		repo.ID, status.Describe())
}

// jobHeaderLines is the backup view's header line for the job: what it is
// doing, which target and file, bytes done of bytes to do, the rate and the
// time left — or, with none running, how the last one ended.
func (m model) jobHeaderLines(now time.Time) []string {
	switch {
	case m.jobErr != nil:
		return []string{alarmStyle.Render(m.jobErr.Error())}
	case m.job.Job == nil && !m.job.Running:
		return nil
	case !m.job.Running:
		style := quietStyle
		if m.job.State() != string(backup.Succeeded) {
			style = noticeStyle
		}
		return []string{style.Render(m.job.Describe())}
	}
	line := m.job.Describe()
	if job := m.job.Job; job != nil && job.Done > 0 {
		if elapsed := now.Sub(job.Started); elapsed > time.Second {
			rate := float64(job.Done) / elapsed.Seconds()
			left := time.Duration(float64(job.Total-job.Done) / rate * float64(time.Second))
			line += fmt.Sprintf(" · %s/s · %s left", format.Bytes(int64(rate)), timeLeft(left))
		}
	}
	return []string{backedStyle.Render(line)}
}

// timeLeft is a job's time to go, at the resolution a person plans by.
func timeLeft(left time.Duration) string {
	switch {
	case left < time.Minute:
		return "under a minute"
	case left < time.Hour:
		return fmt.Sprintf("%d min", int(left.Round(time.Minute)/time.Minute))
	}
	return fmt.Sprintf("%dh%02d", int(left/time.Hour), int(left%time.Hour/time.Minute))
}

// confirmedRepo is the repository the delete being confirmed takes from.
func (m model) confirmedRepo() *hubcache.Repo {
	if m.confirm == nil || m.confirm.plan == nil || m.cache == nil {
		return nil
	}
	repo, found := m.cache.Repo(m.confirm.plan.Target.Repo)
	if !found {
		return nil
	}
	return repo
}
