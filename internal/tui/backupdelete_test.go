package tui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"cria/internal/backup"
	"cria/internal/hubcache"
)

// fakeShelf is the backup folder's delete as the frame drives it: the targets
// a plan was asked for, the plans carried out, the repositories read for a
// cache delete's confirmation, and the answers a test sets.
type fakeShelf struct {
	mu        sync.Mutex
	plan      backup.DeletePlan
	planErr   error
	deleted   backup.Deleted
	deleteErr error
	repo      *backup.Repo
	repoErr   error

	asked    []backup.DeleteTarget
	executed []*backup.DeletePlan
	checked  []string
}

func (f *fakeShelf) shelf() shelf {
	return shelf{
		plan: func(dir, _ string, target backup.DeleteTarget) (*backup.DeletePlan, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.asked = append(f.asked, target)
			if f.planErr != nil {
				return nil, f.planErr
			}
			plan := f.plan
			plan.Target, plan.Dir = target, dir
			return &plan, nil
		},
		delete: func(plan *backup.DeletePlan) (backup.Deleted, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.executed = append(f.executed, plan)
			return f.deleted, f.deleteErr
		},
		repo: func(dir, _, id string, _ hubcache.RepoType) (*backup.Repo, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.checked = append(f.checked, dir+" "+id)
			return f.repo, f.repoErr
		},
	}
}

// backupFrame is the backup view open over backupWorld, the folder read.
func backupFrame(t *testing.T) (model, *testHost) {
	t.Helper()
	world := backupWorld()
	frame, read := press(t, opened(t, world), typed('n'))
	return answer(t, frame, read), world
}

// x in the backup view plans deleting the highlighted row's unit — an item's
// current copy, an older copy, a repository whole — off the UI thread; the
// confirmation names the bytes and the only copy; y carries it out, reports
// what was reclaimed and reads the folder again.
func TestTheBackupViewsDeleteConfirmsThenDeletes(t *testing.T) {
	frame, world := backupFrame(t)
	world.shelf.plan = backup.DeletePlan{
		Records: []string{qwenRev + "/Qwen3-30B-A3B-Q8_0.gguf"}, Files: []string{"files/" + qwenRev + "/Qwen3-30B-A3B-Q8_0.gguf"},
		Bytes: 32 << 30, Only: []string{"unsloth/Qwen3-30B-A3B-GGUF:Q8_0 at " + qwenRev},
	}

	for _, row := range []struct {
		label string
		kind  backupRowKind
		want  backup.DeleteTarget
	}{
		{"Q8_0", keptItemRow, backup.DeleteTarget{Kind: backup.DeleteCurrent, Label: "Q8_0", Revision: qwenRev}},
		{"Q8_0", keptOlderRow, backup.DeleteTarget{Kind: backup.DeleteOlder, Label: "Q8_0", Revision: olderRev}},
		{"", keptRepoRow, backup.DeleteTarget{Kind: backup.DeleteRepo}},
	} {
		frame = onKept(t, frame, "unsloth/Qwen3-30B-A3B-GGUF", row.label, row.kind)
		if bar := renderedBar(frame); !strings.Contains(bar, "x delete") {
			t.Errorf("the backup view's keybar reads %q, want its delete", bar)
		}
		pressed, cmd := press(t, frame, typed('x'))
		if len(world.shelf.asked) != 0 {
			t.Fatal("x planned on the UI thread")
		}
		pressed = answer(t, pressed, cmd)
		row.want.Repo, row.want.Type = "unsloth/Qwen3-30B-A3B-GGUF", hubcache.RepoModel
		if len(world.shelf.asked) != 1 || world.shelf.asked[0] != row.want {
			t.Errorf("x on the %d row planned %+v, want %+v", row.kind, world.shelf.asked, row.want)
		}
		world.shelf.asked = nil
		if pressed.confirm == nil || pressed.confirm.kept == nil {
			t.Fatal("the plan raised no confirmation")
		}
		frame = pressed
		if row.kind == keptItemRow {
			break
		}
	}

	drawn := plain(frame.View().Content)
	for _, fact := range []string{
		"delete the backup's copy of unsloth/Qwen3-30B-A3B-GGUF:Q8_0 at a1a1a1a1?",
		"32.0 GiB",
		"1 records, 1 file",
		"the only copy of unsloth/Qwen3-30B-A3B-GGUF:Q8_0 at a1a1a1a1",
		"y deletes it; esc leaves it alone.",
	} {
		if !strings.Contains(drawn, fact) {
			t.Errorf("the confirmation does not carry %q:\n%s", fact, drawn)
		}
	}

	world.shelf.deleted = backup.Deleted{Reclaimed: 32 << 30}
	reads := world.reads.Load()
	frame, cmd := press(t, frame, typed('y'))
	if len(world.shelf.executed) != 0 {
		t.Fatal("y deleted on the UI thread")
	}
	frame, ask := step(t, frame, run(t, cmd))
	if len(world.shelf.executed) != 1 || frame.confirm != nil {
		t.Fatalf("y carried out %d deletes, the confirmation up: %v", len(world.shelf.executed), frame.confirm != nil)
	}
	if !strings.Contains(frame.alert.text, "reclaimed 32.0 GiB from the backup's copy of unsloth/Qwen3-30B-A3B-GGUF:Q8_0") {
		t.Errorf("the outcome says %q", frame.alert.text)
	}
	if ask == nil {
		t.Fatal("the delete did not read the folder again")
	}
	step(t, frame, ask())
	if world.reads.Load() != reads+1 {
		t.Errorf("the folder was read %d times after the delete, want once", world.reads.Load()-reads)
	}
}

// The confirmation says nothing is the only copy when the cache holds it, and
// a repository whole says it takes the folder and what it leaves.
func TestTheBackupDeleteConfirmationOfARepository(t *testing.T) {
	frame, world := backupFrame(t)
	world.shelf.plan = backup.DeletePlan{Records: make([]string, 3), Bytes: 84 << 30, Whole: true, Stays: []string{"notes.txt"}}
	frame = onKept(t, frame, "unsloth/Qwen3-30B-A3B-GGUF", "", keptRepoRow)
	frame, cmd := press(t, frame, typed('x'))
	frame = answer(t, frame, cmd)

	drawn := plain(frame.View().Content)
	for _, fact := range []string{
		"delete the backup of unsloth/Qwen3-30B-A3B-GGUF?",
		"3 records, every file, and the repository's folder",
		"the cache holds what this removes, whole at the same revision",
		"notes.txt: cria did not write it, so it stays",
	} {
		if !strings.Contains(drawn, fact) {
			t.Errorf("the confirmation does not carry %q:\n%s", fact, drawn)
		}
	}
	if strings.Contains(drawn, "the only copy") {
		t.Errorf("the confirmation calls a copy the cache holds the only one:\n%s", drawn)
	}

	world.shelf.deleteErr = &backup.ChangedError{Target: frame.confirm.kept.Target}
	frame, cmd = press(t, frame, typed('y'))
	frame, ask := step(t, frame, run(t, cmd))
	if !strings.Contains(frame.alert.text, "changed since the confirmation; nothing was deleted — showing it fresh") || ask == nil {
		t.Errorf("a delete the folder changed under says %q (folder asked: %v)", frame.alert.text, ask != nil)
	}
}

// A backup delete refuses while a job works on the repository — at the key,
// and at the confirmation when the job started while it was up — and while
// any job runs, since the delete takes the job's lock.
func TestABackupDeleteIsRefusedWhileAJobRuns(t *testing.T) {
	frame, world := backupFrame(t)
	world.jobs.status = runningJob(time.Now())
	frame = onKept(t, frame, "unsloth/Qwen3-30B-A3B-GGUF", "Q8_0", keptItemRow)
	frame, cmd := press(t, frame, typed('x'))
	if cmd != nil {
		frame = answer(t, frame, cmd)
	}
	if len(world.shelf.asked) != 0 || !strings.Contains(frame.alert.text, "unsloth/Qwen3-30B-A3B-GGUF: the running backup job works on it") {
		t.Errorf("x under a job on the repository planned %v, saying %q", world.shelf.asked, frame.alert.text)
	}
	frame = onKept(t, frame, "mlx-community/Qwen3-30B-A3B-4bit", "", keptRepoRow)
	frame, cmd = press(t, frame, typed('x'))
	if cmd != nil {
		frame = answer(t, frame, cmd)
	}
	if len(world.shelf.asked) != 0 || !strings.Contains(frame.alert.text, "a delete from the backup waits for it to end") {
		t.Errorf("x under a job on another repository planned %v, saying %q", world.shelf.asked, frame.alert.text)
	}

	world.jobs.status = backup.Status{}
	frame = onKept(t, frame, "unsloth/Qwen3-30B-A3B-GGUF", "Q8_0", keptItemRow)
	frame, cmd = press(t, frame, typed('x'))
	frame = answer(t, frame, cmd)
	world.jobs.status = runningJob(time.Now())
	frame, cmd = press(t, frame, typed('y'))
	if cmd != nil {
		frame = answer(t, frame, cmd)
	}
	if len(world.shelf.executed) != 0 || frame.confirm != nil || !strings.Contains(frame.alert.text, "the running backup job works on it") {
		t.Errorf("y under a job that started since carried out %d deletes, saying %q", len(world.shelf.executed), frame.alert.text)
	}

	// A repository whose manifest cannot be read offers no delete.
	frame = onKept(t, frame, "org/Lost-GGUF", "", keptRepoRow)
	if bar := renderedBar(frame); strings.Contains(bar, "x delete") {
		t.Errorf("an unreadable repository offers a delete: %q", bar)
	}
}

// cacheDeleteFrame is the cache view, backup_dir set, with the delete of the
// highlighted row's unit raised: the confirmation, and the command that asks
// the folder about it.
func cacheDeleteFrame(t *testing.T, row string, plan *hubcache.Plan) (model, *testHost, func() model) {
	t.Helper()
	frame, world := cacheFrame(t)
	frame.cache = revisedCache()
	frame.tree.Settings.BackupDir = shareDir
	world.surgery.plan = plan
	frame = onRow(t, frame, row)
	frame, cmd := press(t, frame, typed('x'))
	frame, check := step(t, frame, run(t, cmd))
	if frame.confirm == nil || check == nil {
		t.Fatalf("x raised no confirmation (%v) or asked nothing of the folder (%v)", frame.confirm != nil, check != nil)
	}
	return frame, world, func() model {
		answered, _ := step(t, frame, check())
		return answered
	}
}

// The cache view's delete confirmation says whether a verified copy of what it
// removes is in the backup: checking until the folder answers — y works all
// the while — then the copy's revision and day, its absence, or why the folder
// could not tell.
func TestTheCacheDeleteSaysWhetherTheBackupHoldsACopy(t *testing.T) {
	q8 := &hubcache.Plan{Target: hubcache.Target{Kind: hubcache.TargetQuant, Repo: "unsloth/Qwen3-30B-A3B-GGUF", Quant: "Q8_0"}, Bytes: 32 << 30}
	qwen := backedFolder().Repos[2]

	frame, world, answered := cacheDeleteFrame(t, "Q8_0", q8)
	if drawn := plain(frame.View().Content); !strings.Contains(drawn, "checking the backup…") {
		t.Errorf("the confirmation does not say it is checking:\n%s", drawn)
	}
	world.shelf.repo = &qwen
	frame = answered()
	if len(world.shelf.checked) != 1 || world.shelf.checked[0] != shareDir+" unsloth/Qwen3-30B-A3B-GGUF" {
		t.Errorf("the confirmation read %q of the folder, want the repository's record", world.shelf.checked)
	}
	if drawn := plain(frame.View().Content); !strings.Contains(drawn, "a verified copy of the current copy is in the backup: revision a1a1a1a1 · verified 2026-12-15") {
		t.Errorf("the confirmation does not name the backup's copy:\n%s", drawn)
	}

	frame, world, answered = cacheDeleteFrame(t, "UD-Q4_K_XL", quantPlan())
	world.shelf.repo = &qwen
	if drawn := plain(answered().View().Content); !strings.Contains(drawn, "no verified copy of the current copy is in the backup") {
		t.Errorf("a quant whose copy does not count reads as backed up:\n%s", drawn)
	}

	repo := &hubcache.Plan{Target: hubcache.Target{Kind: hubcache.TargetRepo, Repo: "unsloth/Qwen3-30B-A3B-GGUF"}}
	_, world, answered = cacheDeleteFrame(t, "unsloth/Qwen3-30B-A3B-GGUF", repo)
	world.shelf.repo = &qwen
	if drawn := plain(answered().View().Content); !strings.Contains(drawn, "no verified copy of the current UD-Q4_K_XL is in the backup") {
		t.Errorf("a repository delete does not name the quant with no copy:\n%s", drawn)
	}

	_, world, answered = cacheDeleteFrame(t, "Q8_0", q8)
	world.shelf.repoErr = errors.New("the backup folder /Volumes/models is not mounted: it does not exist")
	if drawn := plain(answered().View().Content); !strings.Contains(drawn, "cannot tell — the backup folder /Volumes/models is not mounted") {
		t.Errorf("an unreadable folder does not say so:\n%s", drawn)
	}

	// A delete of superseded copies alone asks the folder nothing: they are never
	// backed up.
	frame, world = cacheFrame(t)
	frame.cache = revisedCache()
	frame.tree.Settings.BackupDir = shareDir
	world.surgery.plan = &hubcache.Plan{Target: hubcache.Target{Kind: hubcache.TargetSuperseded, Repo: "unsloth/Qwen3-30B-A3B-GGUF", Quant: "Q8_0"}}
	frame = onRow(t, frame, "Q8_0")
	frame, cmd := press(t, frame, typed('x'))
	frame, check := step(t, frame, run(t, cmd))
	if drawn := plain(frame.View().Content); check != nil || !strings.Contains(drawn, supersededNeverBacked) {
		t.Errorf("a superseded delete asked the folder (%v) or does not say they are never backed up:\n%s", check != nil, drawn)
	}

	// y does not wait for the folder.
	frame, world, _ = cacheDeleteFrame(t, "Q8_0", q8)
	frame, cmd = press(t, frame, typed('y'))
	answer(t, frame, cmd)
	if len(world.surgery.executed) != 1 {
		t.Errorf("y while the folder had not answered carried out %d deletes", len(world.surgery.executed))
	}
}

// The backup view's plan says the only copy by the cache as it is on disk, not
// by the frame's last walk: a quant deleted from the cache a moment ago, which
// that walk still holds whole, leaves its backup copy the only one.
func TestTheOnlyCopyIsNotJudgedOnTheFramesLastWalk(t *testing.T) {
	root := t.TempDir()
	share, hub := filepath.Join(root, "share"), filepath.Join(root, "hub")
	data := []byte("the Q8_0 weights")
	sum := sha256.Sum256(data)
	held := filepath.Join(share, "models--unsloth--Qwen3-30B-A3B-GGUF")
	location := "files/" + qwenRev + "/Qwen3-30B-A3B-Q8_0.gguf"
	manifest := fmt.Sprintf(`{"format": 2, "repo": "models--unsloth--Qwen3-30B-A3B-GGUF", "refs": {"main": %q},
		"files": [{"rev": %q, "path": "Qwen3-30B-A3B-Q8_0.gguf", "size": %d, "sha256": %q, "nas_rel": %q, "verified": "2026-12-15T10:00:00Z"}]}`,
		qwenRev+"\n", qwenRev, len(data), hex.EncodeToString(sum[:]), location)
	for path, text := range map[string][]byte{filepath.Join(held, "manifest.json"): []byte(manifest), filepath.Join(held, location): data} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, text, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(hub, 0o755); err != nil {
		t.Fatal(err)
	}
	jobs := &backup.Jobs{Root: filepath.Join(root, "state"), Now: time.Now, Disk: backup.Disk{
		Volume: func(path string) (uint64, error) {
			if strings.HasPrefix(path, hub) {
				return 1, nil
			}
			return 2, nil
		},
		Free: func(string) (int64, error) { return 1 << 40, nil },
	}}

	frame, _ := backupFrame(t)
	frame.cache = revisedCache() // the last walk: Q8_0 whole at qwenRev, since deleted
	frame.cache.Root = hub
	frame.host.shelf.plan = func(dir, cacheRoot string, target backup.DeleteTarget) (*backup.DeletePlan, error) {
		return jobs.PlanDelete(context.Background(), share, cacheRoot, target)
	}
	frame = onKept(t, frame, "unsloth/Qwen3-30B-A3B-GGUF", "Q8_0", keptItemRow)
	frame, cmd := press(t, frame, typed('x'))
	frame = answer(t, frame, cmd)
	if frame.confirm == nil || frame.confirm.kept == nil {
		t.Fatalf("the plan raised no confirmation: %q", frame.alert.text)
	}
	if drawn := plain(frame.View().Content); !strings.Contains(drawn, "the only copy of unsloth/Qwen3-30B-A3B-GGUF:Q8_0 at a1a1a1a1") {
		t.Errorf("a copy the cache no longer holds is not called the only one:\n%s", drawn)
	}
}
