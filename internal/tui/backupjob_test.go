package tui

import (
	tea "charm.land/bubbletea/v2"
	"strings"
	"testing"
	"time"

	"cria/internal/backup"
	"cria/internal/hubcache"
	"cria/internal/serve"
)

// runningJob is a job on Qwen3's Q8_0, a GiB into four, started a while ago.
func runningJob(started time.Time) backup.Status {
	return backup.Status{Running: true, Job: &backup.Job{
		Op: backup.OpBackup, PID: 4242, Started: started, Dir: shareDir,
		Targets: []backup.Target{
			{Repo: "unsloth/Qwen3-30B-A3B-GGUF", Type: hubcache.RepoModel, Label: "Q8_0", Bytes: 4 << 30},
			{Repo: "mlx-community/Qwen3-4B-4bit", Type: hubcache.RepoModel, Bytes: 2 << 30},
		},
		Current: 0, File: "Qwen3-30B-A3B-Q8_0.gguf", Phase: backup.PhaseCopying, Done: 1 << 30, Total: 6 << 30,
	}}
}

// The job as it ends: the first target kept, the second failed.
func endedJob(started time.Time) backup.Status {
	status := runningJob(started)
	status.Running = false
	job := *status.Job
	job.Targets = append([]backup.Target(nil), job.Targets...)
	job.Targets[0].Outcome = backup.Succeeded
	job.Targets[1].Outcome, job.Targets[1].Reason = backup.Failed, "the copy of model.safetensors read back different from the cache"
	job.Outcome, job.Ended, job.Current = backup.Failed, started.Add(time.Hour), -1
	status.Job = &job
	return status
}

// observe hands the frame the job's record as the tick reads it.
func observe(t *testing.T, frame model, _ *testHost) (model, tea.Cmd) {
	t.Helper()
	return step(t, frame, frame.readJob())
}

// The cache view's key starts a backup of the highlighted row: a quant, or a
// repository whole. A repository with an incomplete item refuses whole, naming
// it, and so does a host with no backup folder; nothing starts.
func TestTheCacheViewsKeyStartsABackup(t *testing.T) {
	frame, world := cacheFrame(t)
	atOneRevision(frame.cache)
	if bar := renderedBar(frame); !strings.Contains(bar, "u back up") {
		t.Errorf("the keybar reads %q, want the cache view's backup key", bar)
	}

	frame = onRow(t, frame, "Q8_0")
	frame, cmd := press(t, frame, typed('u'))
	if cmd != nil {
		frame = answer(t, frame, cmd)
	}
	if len(world.jobs.started) != 0 {
		t.Fatalf("u started a job with no backup_dir set: %+v", world.jobs.started)
	}
	if !strings.Contains(frame.alert.text, "no backup folder: set backup_dir") || !frame.alert.bad {
		t.Errorf("u with no backup folder says %+v", frame.alert)
	}

	frame.tree.Settings.BackupDir = shareDir
	frame, cmd = press(t, frame, typed('u'))
	if len(world.jobs.started) != 0 {
		t.Fatal("u started the job on the UI thread")
	}
	frame = answer(t, frame, cmd)
	if len(world.jobs.started) != 1 {
		t.Fatalf("u started %d jobs, want one", len(world.jobs.started))
	}
	asked := world.jobs.started[0]
	if asked.Op != backup.OpBackup || asked.Dir != shareDir || asked.CacheRoot != fullCache().Root ||
		len(asked.Targets) != 1 || asked.Targets[0].Ref() != "unsloth/Qwen3-30B-A3B-GGUF:Q8_0" {
		t.Errorf("u asked for %+v, want a backup of the highlighted quant into the folder", asked)
	}
	if !strings.Contains(frame.alert.text, "started a backup of unsloth/Qwen3-30B-A3B-GGUF:Q8_0 (32.0 GiB)") {
		t.Errorf("the start says %q", frame.alert.text)
	}

	frame = onRow(t, frame, "gemma-3-27b-it-GGUF")
	frame, cmd = press(t, frame, typed('u'))
	if cmd != nil {
		frame = answer(t, frame, cmd)
	}
	if len(world.jobs.started) != 1 || !strings.Contains(frame.alert.text, "Q4_K_M is incomplete in the cache") {
		t.Errorf("u on a repository with an unfinished quant started %d jobs, saying %q", len(world.jobs.started), frame.alert.text)
	}

	world.jobs.startErr = &backup.RunningError{Status: runningJob(time.Now())}
	frame = onRow(t, frame, "Q8_0")
	frame, cmd = press(t, frame, typed('u'))
	frame = answer(t, frame, cmd)
	if !strings.Contains(frame.alert.text, "a backup job is already running — backing up unsloth/Qwen3-30B-A3B-GGUF:Q8_0") || !frame.alert.bad {
		t.Errorf("a second start says %+v, want the running job named", frame.alert)
	}
}

// The backup view's header follows the running job — target, file, bytes, the
// rate and the time left — and its key stops it.
func TestTheBackupHeaderFollowsTheJob(t *testing.T) {
	world := backupWorld()
	frame, _ := press(t, opened(t, world), typed('n'))
	if strings.Contains(strings.Join(backupList(frame), "\n"), "backing up") || strings.Contains(renderedBar(frame), "z stop") {
		t.Fatal("the backup view shows a job before one ran")
	}

	world.jobs.status = runningJob(time.Now().Add(-8 * time.Second))
	frame, _ = observe(t, frame, world)
	header := strings.Join(backupList(frame), "\n")
	for _, fact := range []string{
		"backing up unsloth/Qwen3-30B-A3B-GGUF:Q8_0 · copying Qwen3-30B-A3B-Q8_0.gguf · 1.0 GiB of 6.0 GiB",
		"MiB/s", "under a minute left",
	} {
		if !strings.Contains(header, fact) {
			t.Errorf("the header does not carry %q:\n%s", fact, header)
		}
	}
	if bar := renderedBar(frame); !strings.Contains(bar, "job z stop") {
		t.Errorf("the keybar reads %q, want the job's stop", bar)
	}

	frame, cmd := press(t, frame, typed('z'))
	frame = answer(t, frame, cmd)
	if world.jobs.stopped != 1 || !strings.Contains(frame.alert.text, "asked the job to stop") {
		t.Errorf("z asked %d stops, saying %q", world.jobs.stopped, frame.alert.text)
	}
}

// The job's end lands on the notice line, in whichever view is up, and the
// folder is read again. A cria that opens on a job long ended announces
// nothing: it reads the outcome in the backup view's header.
func TestTheJobsEndLandsOnTheNoticeLine(t *testing.T) {
	world := backupWorld()
	frame := opened(t, world)
	started := time.Now().Add(-time.Hour)
	world.jobs.status = runningJob(started)
	frame, _ = observe(t, frame, world)

	reads := world.reads.Load()
	world.jobs.status = endedJob(started)
	frame, asked := observe(t, frame, world)
	if !frame.alert.bad || !strings.Contains(frame.alert.text,
		"the last backup job failed: 1 of 2 targets — mlx-community/Qwen3-4B-4bit: the copy of model.safetensors read back different") {
		t.Errorf("the end says %+v", frame.alert)
	}
	if asked == nil {
		t.Fatal("the job's end asked for no read of the folder")
	}
	if run(t, asked); world.reads.Load() == reads {
		t.Error("the folder was not read again")
	}

	late := opened(t, world)
	late, _ = observe(t, late, world)
	if late.alert.text != "" {
		t.Errorf("a cria that never saw the job run announces %q", late.alert.text)
	}
	late.view = viewBackup
	if header := strings.Join(backupList(late), "\n"); !strings.Contains(header, "the last backup job failed: 1 of 2 targets") {
		t.Errorf("the header does not report the last job:\n%s", header)
	}
}

// The cache view refuses a delete on a repository the running job works on,
// naming the job — at the key, and at the confirmation when the job started
// while it was up.
func TestADeleteIsRefusedWhileTheJobWorksOnTheRepository(t *testing.T) {
	frame, world := cacheFrame(t)
	world.jobs.status = runningJob(time.Now())
	frame, _ = observe(t, frame, world)

	frame = onRow(t, frame, "UD-Q4_K_XL")
	frame, cmd := press(t, frame, typed('x'))
	if cmd != nil {
		frame = answer(t, frame, cmd)
	}
	if len(world.surgery.asked) != 0 || frame.confirm != nil {
		t.Fatalf("x planned %v while the job works on the repository", world.surgery.asked)
	}
	if !frame.alert.bad || !strings.Contains(frame.alert.text, "unsloth/Qwen3-30B-A3B-GGUF: the running backup job works on it (backing up") {
		t.Errorf("the refusal says %+v", frame.alert)
	}

	// Another repository is the job's business no more than anyone's.
	frame = onRow(t, frame, "gemma-3-27b-it-GGUF")
	frame, cmd = press(t, frame, typed('x'))
	frame = answer(t, frame, cmd)
	if len(world.surgery.asked) != 1 {
		t.Errorf("x on a repository the job leaves alone planned %v", world.surgery.asked)
	}

	frame, world = cacheFrame(t)
	frame = onRow(t, frame, "UD-Q4_K_XL")
	frame, cmd = press(t, frame, typed('x'))
	frame = answer(t, frame, cmd)
	if frame.confirm == nil {
		t.Fatal("the plan raised no confirmation")
	}
	world.jobs.status = runningJob(time.Now())
	frame, _ = observe(t, frame, world)
	frame, cmd = press(t, frame, typed('y'))
	if cmd != nil {
		frame = answer(t, frame, cmd)
	}
	if len(world.surgery.executed) != 0 || frame.confirm != nil || !strings.Contains(frame.alert.text, "the running backup job works on it") {
		t.Errorf("a confirmed delete under a job that started since carried out %v, saying %q", world.surgery.executed, frame.alert.text)
	}
}

// renderedBar is the keybar as a person reads it, on a wide terminal.
func renderedBar(frame model) string {
	return plain(renderKeybar(200, frame.groups()...))
}

// atOneRevision has every file of the cache named by its repository's one
// revision, the way a walk finds a cache no upgrade has touched: what makes a
// complete unit whole, and so something a backup takes (internal/backup).
func atOneRevision(cache *hubcache.Cache) {
	for i := range cache.Repos {
		repo := &cache.Repos[i]
		repo.Revisions = []string{repo.Revision}
		name := func(files []hubcache.File) {
			for j := range files {
				files[j].Revisions = []string{repo.Revision}
			}
		}
		name(repo.Files)
		for k := range repo.Items {
			name(repo.Items[k].Files)
		}
	}
}

// The guard asks the state tree at the key and again at the confirmation, not
// the last tick: a job started a moment ago, which no tick has seen yet, still
// refuses the delete.
func TestTheDeleteGuardDoesNotWaitForATick(t *testing.T) {
	frame, world := cacheFrame(t)
	frame = onRow(t, frame, "UD-Q4_K_XL")
	world.jobs.status = runningJob(time.Now())

	frame, cmd := press(t, frame, typed('x'))
	if cmd != nil {
		frame = answer(t, frame, cmd)
	}
	if len(world.surgery.asked) != 0 || !strings.Contains(frame.alert.text, "the running backup job works on it") {
		t.Errorf("x under a job no tick has seen planned %v, saying %q", world.surgery.asked, frame.alert.text)
	}

	world.jobs.status = backup.Status{}
	frame, cmd = press(t, frame, typed('x'))
	frame = answer(t, frame, cmd)
	if frame.confirm == nil {
		t.Fatal("the plan raised no confirmation")
	}
	world.jobs.status = runningJob(time.Now())
	frame, cmd = press(t, frame, typed('y'))
	if cmd != nil {
		frame = answer(t, frame, cmd)
	}
	if len(world.surgery.executed) != 0 || !strings.Contains(frame.alert.text, "the running backup job works on it") {
		t.Errorf("y under a job no tick has seen carried out %v, saying %q", world.surgery.executed, frame.alert.text)
	}
}

// A job this frame started that ends before any tick sees it run still lands
// on the notice line.
func TestAJobThatEndsAtOnceIsAnnounced(t *testing.T) {
	frame, world := cacheFrame(t)
	atOneRevision(frame.cache)
	frame.tree.Settings.BackupDir = shareDir
	started := time.Now().Add(-time.Second).UTC()
	world.jobs.startedAt = started
	world.jobs.status = endedJob(started)

	frame = onRow(t, frame, "Q8_0")
	frame, cmd := press(t, frame, typed('u'))
	frame, readJob := step(t, frame, run(t, cmd))
	frame, asked := step(t, frame, run(t, readJob))
	if !strings.Contains(frame.alert.text, "the last backup job failed: 1 of 2 targets") || asked == nil {
		t.Errorf("a job that ended before a tick saw it says %q (folder asked: %v)", frame.alert.text, asked != nil)
	}
}

// onKept moves the backup cursor onto a row: the repository's own, or one of
// its units, or that unit's first older copy.
func onKept(t *testing.T, frame model, id, label string, kind backupRowKind) model {
	t.Helper()
	for i, row := range frame.backupRows() {
		if row.repo.ID != id || row.kind != kind {
			continue
		}
		if kind == keptRepoRow || (row.item != nil && row.item.Label == label) {
			return frame.reselect(i)
		}
	}
	t.Fatalf("no backup row %s %q of kind %d", id, label, kind)
	return frame
}

// The backup view's key restores the highlighted row's current copy, starting
// the job off the UI thread; it refuses, naming the reason, a copy that does not
// count and a repository a server runs from; an older copy offers no restore.
// The header follows the restore as it does a backup.
func TestTheBackupViewsKeyStartsARestore(t *testing.T) {
	world := backupWorld()
	frame, _ := press(t, opened(t, world), typed('n'))

	frame = onKept(t, frame, "mlx-community/Qwen3-30B-A3B-4bit", "", keptRepoRow)
	if bar := renderedBar(frame); !strings.Contains(bar, "⏎ restore") {
		t.Errorf("the keybar reads %q, want the backup view's restore", bar)
	}
	frame, cmd := press(t, frame, enter)
	if len(world.jobs.started) != 0 {
		t.Fatal("⏎ started the job on the UI thread")
	}
	frame = answer(t, frame, cmd)
	if len(world.jobs.started) != 1 {
		t.Fatalf("⏎ started %d jobs, want one", len(world.jobs.started))
	}
	asked := world.jobs.started[0]
	if asked.Op != backup.OpRestore || asked.Dir != shareDir || len(asked.Targets) != 1 || asked.Targets[0].Ref() != "mlx-community/Qwen3-30B-A3B-4bit" {
		t.Errorf("⏎ asked for %+v, want a restore of the highlighted repository", asked)
	}
	if !strings.Contains(frame.alert.text, "started a restore of mlx-community/Qwen3-30B-A3B-4bit") {
		t.Errorf("the start says %q", frame.alert.text)
	}

	frame = onKept(t, frame, "unsloth/Qwen3-30B-A3B-GGUF", "UD-Q4_K_XL", keptItemRow)
	frame, cmd = press(t, frame, enter)
	if cmd != nil {
		frame = answer(t, frame, cmd)
	}
	if len(world.jobs.started) != 1 || !strings.Contains(frame.alert.text, "Qwen3-UD-Q4_K_XL-00002-of-00002.gguf (its file is missing)") {
		t.Errorf("⏎ on a copy that does not count started %d jobs, saying %q", len(world.jobs.started), frame.alert.text)
	}

	frame = frame.observed(snapshotMsg{listing: serve.StatusListing{Servers: []serve.Status{liveStatus(serve.PhaseRunning)}}})
	frame = onKept(t, frame, "unsloth/Qwen3-30B-A3B-GGUF", "Q8_0", keptItemRow)
	frame, cmd = press(t, frame, enter)
	if cmd != nil {
		frame = answer(t, frame, cmd)
	}
	if len(world.jobs.started) != 1 || !strings.Contains(frame.alert.text, "qwen is running from it; stop it first") {
		t.Errorf("⏎ beside a running server started %d jobs, saying %q", len(world.jobs.started), frame.alert.text)
	}

	frame = onKept(t, frame, "unsloth/Qwen3-30B-A3B-GGUF", "Q8_0", keptOlderRow)
	if bar := renderedBar(frame); strings.Contains(bar, "⏎ restore") {
		t.Errorf("an older copy offers a restore: %q", bar)
	}

	world.jobs.status = runningJob(time.Now().Add(-8 * time.Second))
	world.jobs.status.Job.Op = backup.OpRestore
	frame, _ = observe(t, frame, world)
	if header := strings.Join(backupList(frame), "\n"); !strings.Contains(header, "restoring unsloth/Qwen3-30B-A3B-GGUF:Q8_0 · copying") {
		t.Errorf("the header does not follow the restore:\n%s", header)
	}
}
