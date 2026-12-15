package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"cria/internal/backup"
	"cria/internal/config"
	"cria/internal/hubcache"
)

// The revisions the backup fixture holds: the ones fullCache's repositories are
// at, and one the cache has moved on from.
const (
	qwenRev  = "a1a1a1a1"
	mlxRev   = "c3c3c3c3"
	olderRev = "0f0f0f0f0f0f"
	shareDir = "/Volumes/models"
)

// verifiedAt is when the fixture's copies were read back.
var (
	verifiedAt = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	olderAt    = time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
)

// copyOf is a copy of the given files at a revision, every record counting.
func copyOf(revision string, verified time.Time, files ...hubcache.File) backup.Copy {
	held := backup.Copy{Revision: revision, Verified: verified, Complete: true}
	for _, file := range files {
		held.Records = append(held.Records, backup.Record{Path: file.Name, Size: file.Bytes, Verified: verified})
		held.Bytes += file.Bytes
	}
	return held
}

// backedFolder is a backup folder beside fullCache: qwen's Q8_0 whole at the
// revision the cache holds and at an older one, its UD-Q4_K_XL with a file
// missing, the MLX repository whole, and a repository whose manifest cannot be
// read.
func backedFolder() *backup.Folder {
	q8 := hubcache.File{Name: "Qwen3-30B-A3B-Q8_0.gguf", Bytes: 32 << 30}
	q4 := []hubcache.File{
		{Name: "Qwen3-UD-Q4_K_XL-00001-of-00002.gguf", Bytes: 9 << 30},
		{Name: "Qwen3-UD-Q4_K_XL-00002-of-00002.gguf", Bytes: 9 << 30},
	}
	brokenQ4 := copyOf(qwenRev, verifiedAt, q4...)
	brokenQ4.Complete, brokenQ4.Verified = false, time.Time{}
	brokenQ4.Records[1].Problem = "its file is missing"

	mlx := copyOf(mlxRev, verifiedAt,
		hubcache.File{Name: "model-00001-of-00002.safetensors", Bytes: 8 << 30},
		hubcache.File{Name: "model-00002-of-00002.safetensors", Bytes: 8 << 30})

	return &backup.Folder{
		Dir: shareDir, Bytes: 100 << 30, Free: 7 << 40,
		Repos: []backup.Repo{
			{
				ID: "mlx-community/Qwen3-30B-A3B-4bit", Type: hubcache.RepoModel, Kind: hubcache.KindMLX,
				Dir: shareDir + "/models--mlx-community--Qwen3-30B-A3B-4bit", Bytes: 16 << 30,
				Items: []backup.Item{{Current: mlx}},
			},
			{
				ID: "org/Lost-GGUF", Type: hubcache.RepoModel, Dir: shareDir + "/models--org--Lost-GGUF",
				Err: errors.New("manifest.json: not a JSON object; manifest.json.prev: missing"),
			},
			{
				ID: "unsloth/Qwen3-30B-A3B-GGUF", Type: hubcache.RepoModel, Kind: hubcache.KindGGUF,
				Dir: shareDir + "/models--unsloth--Qwen3-30B-A3B-GGUF", Bytes: 84 << 30,
				Items: []backup.Item{
					{Label: "Q8_0", Current: copyOf(qwenRev, verifiedAt, q8), Older: []backup.Copy{copyOf(olderRev, olderAt, q8)}},
					{Label: "UD-Q4_K_XL", Current: brokenQ4},
				},
			},
		},
	}
}

// revisedCache is fullCache with the revisions the walk reports: every file
// current in its repository's one revision.
func revisedCache() *hubcache.Cache {
	cache := fullCache()
	for i := range cache.Repos {
		repo := &cache.Repos[i]
		repo.Revisions = []string{repo.Revision}
		for j := range repo.Files {
			repo.Files[j].Revisions = repo.Revisions
		}
		for j := range repo.Items {
			for k := range repo.Items[j].Files {
				repo.Items[j].Files[k].Revisions = repo.Revisions
			}
		}
	}
	return cache
}

// backupTree is the test tree with backup_dir set.
func backupTree() *config.Tree {
	tree := testTree()
	tree.Settings.BackupDir = shareDir
	return tree
}

// step hands the frame one message and returns what it became.
func step(t *testing.T, frame model, msg tea.Msg) (model, tea.Cmd) {
	t.Helper()
	next, cmd := frame.Update(msg)
	updated, ok := next.(model)
	if !ok {
		t.Fatalf("Update returned a %T, want the frame's own model", next)
	}
	return updated, cmd
}

// opened is a frame that has read the tree and the folder the way cria does
// when it opens: the tree's read asks for the folder, and the read answers.
func opened(t *testing.T, world *testHost) model {
	t.Helper()
	frame, _, _ := testFrameOn(t, world)
	frame, ask := step(t, frame, frame.readEntries())
	if ask == nil {
		t.Fatal("reading a tree that names backup_dir did not ask for the folder")
	}
	frame, _ = step(t, frame, ask())
	return frame
}

// backupWorld is a host with backupTree, revisedCache and backedFolder.
func backupWorld() *testHost {
	world := newTestHost(&fakeServers{})
	world.tree, world.cache, world.folder = backupTree(), revisedCache(), backedFolder()
	return world
}

// backupList is the backup list as a person reads it.
func backupList(frame model) []string {
	var lines []string
	for _, line := range frame.backupListLines(100, 30) {
		if trimmed := strings.TrimRight(plain(line), " "); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}

// backupDetails is the backup details panel as a person reads it.
func backupDetails(frame model) string {
	return plain(strings.Join(frame.backupDetailLines(100, 30), "\n"))
}

// rowWith is the first line carrying every fact, or "" when none does.
func rowWith(lines []string, facts ...string) string {
	for _, line := range lines {
		if holdsAll(line, facts) {
			return line
		}
	}
	return ""
}

// holdsAll says whether one line carries every fact.
func holdsAll(line string, facts []string) bool {
	for _, fact := range facts {
		if !strings.Contains(line, fact) {
			return false
		}
	}
	return true
}

// The backup view lists what the cache view would of the folder: a header with
// where it is, what it holds and what is free; every repository with its items,
// each older copy under its unit; the cache's copy marked, an incomplete copy
// and an unreadable manifest flagged.
func TestTheBackupViewListsTheFolder(t *testing.T) {
	frame := opened(t, backupWorld())
	frame, _ = press(t, frame, typed('n'))
	if frame.view != viewBackup {
		t.Fatalf("n opened view %v, want the backup view", frame.view)
	}
	lines := backupList(frame)

	if !strings.Contains(lines[0], shareDir) || !holdsAll(lines[1], []string{"100.0 GiB held", "7.0 TiB free", "3 repos"}) {
		t.Errorf("the header reads %q, want the folder, what it holds and what is free", lines[:2])
	}
	for _, row := range []struct {
		what  string
		facts []string
	}{
		{"the MLX repository, whole and in the cache", []string{"mlx-community/Qwen3-30B-A3B-4bit", "mlx", cachedWords, "16.0 GiB"}},
		{"the unreadable repository", []string{"org/Lost-GGUF", unreadableWords}},
		{"the GGUF repository's header", []string{"unsloth/Qwen3-30B-A3B-GGUF", "gguf", "84.0 GiB"}},
		{"the quant the cache holds at this revision", []string{"Q8_0", cachedWords, "32.0 GiB"}},
		{"the older copy", []string{"older copy · 0f0f0f0f · 2026-11-02"}},
		// The cache holds it at this revision; the folder's copy of it does not
		// count. Each mark says one place's truth.
		{"the incomplete quant", []string{"UD-Q4_K_XL", cachedWords, incompleteWords}},
	} {
		if rowWith(lines, row.facts...) == "" {
			t.Errorf("no row shows %s (%q):\n%s", row.what, row.facts, strings.Join(lines, "\n"))
		}
	}
	if older := rowWith(lines, "older copy"); strings.Contains(older, cachedWords) {
		t.Errorf("the older copy reads %q, but the cache holds another revision", older)
	}
	if lost := rowWith(lines, "org/Lost-GGUF"); strings.Contains(lost, "gguf") {
		t.Errorf("an unreadable repository reads %q, a kind nothing read", lost)
	}
}

// The details panel names the revision, the files with their sizes, when the
// copy was verified, and the reason a record does not count.
func TestTheBackupDetailsCarryTheCopy(t *testing.T) {
	frame := opened(t, backupWorld())
	frame, _ = press(t, frame, typed('n'))
	onBackupRow := func(facts ...string) model {
		t.Helper()
		for i := range frame.backupRows() {
			moved := frame.reselect(i)
			if line := plain(moved.backupRowFacts(moved.backupRows()[i], paintFor(false))); holdsAll(line, facts) {
				return moved
			}
		}
		t.Fatalf("no backup row carries %q", facts)
		return frame
	}

	q8 := backupDetails(onBackupRow("Q8_0"))
	for _, fact := range []string{"quant", "revision", qwenRev, "verified", verifiedAt.Local().Format(time.DateTime),
		"Qwen3-30B-A3B-Q8_0.gguf · 32.0 GiB", "the cache holds this copy"} {
		if !strings.Contains(q8, fact) {
			t.Errorf("Q8_0's details do not carry %q:\n%s", fact, q8)
		}
	}
	q4 := backupDetails(onBackupRow("UD-Q4_K_XL"))
	for _, fact := range []string{"incomplete", "Qwen3-UD-Q4_K_XL-00002-of-00002.gguf · 9.0 GiB · its file is missing"} {
		if !strings.Contains(q4, fact) {
			t.Errorf("UD-Q4_K_XL's details do not carry %q:\n%s", fact, q4)
		}
	}
	if older := backupDetails(onBackupRow("older copy")); !strings.Contains(older, olderRev) || !strings.Contains(older, "the cache holds revision a1a1a1a1") {
		t.Errorf("the older copy's details do not name its revision against the cache's:\n%s", older)
	}
	if lost := backupDetails(onBackupRow("org/Lost-GGUF")); !strings.Contains(lost, "unreadable") || !strings.Contains(lost, "manifest.json.prev: missing") {
		t.Errorf("the unreadable repository's details do not say why:\n%s", lost)
	}
}

// Where there is no folder to list the view says why and what to do: backup_dir
// not set, a share not mounted, one on the cache's own disk.
func TestTheBackupViewSaysWhyThereIsNothingToList(t *testing.T) {
	unset := newTestHost(&fakeServers{})
	unset.tree = testTree()
	frame, _, _ := testFrameOn(t, unset)
	frame, ask := step(t, frame, frame.readEntries())
	if ask != nil {
		t.Error("a tree with no backup_dir asked for a folder read")
	}
	frame, ask = press(t, frame, typed('n'))
	if ask != nil || unset.reads.Load() != 0 {
		t.Error("opening the backup view with no backup_dir read a folder")
	}
	if lines := strings.Join(backupList(frame), "\n"); !holdsAll(lines, []string{"backup_dir is not set", "/home/u/.config/cria/config.toml"}) {
		t.Errorf("the view without backup_dir reads %q, want it to name the key and the file", lines)
	}

	for _, reason := range []*backup.UnusableError{
		{Dir: shareDir, Reason: backup.NotMounted, Detail: "it does not exist"},
		{Dir: shareDir, Reason: backup.OnCacheDisk, Cache: "/home/u/.cache/huggingface/hub"},
	} {
		world := backupWorld()
		world.folder, world.folderErr = nil, reason
		frame := opened(t, world)
		frame, _ = press(t, frame, typed('n'))
		lines := strings.Join(backupList(frame), "\n")
		if !holdsAll(lines, []string{reason.Error(), reason.Remedy()}) {
			t.Errorf("the view over an unusable folder reads %q, want %q and its remedy", lines, reason.Error())
		}
	}
}

// The cache view marks a row whose unit the folder holds whole at the revision
// the cache holds it in, and its details name that revision and when it was
// verified; a GGUF repository is marked only when every quant is.
func TestTheCacheViewMarksWhatIsBackedUp(t *testing.T) {
	frame := opened(t, backupWorld())
	frame, _ = press(t, frame, typed('c'))
	lines := cacheList(frame, 40)

	for _, test := range []struct {
		row    string
		backed bool
	}{
		{"Q8_0", true},
		{"mlx-community/Qwen3-30B-A3B-4bit", true},
		{"UD-Q4_K_XL", false},                 // its copy is incomplete
		{"unsloth/Qwen3-30B-A3B-GGUF", false}, // not every quant is backed up
		{"unsloth/gemma-3-27b-it-GGUF", false},
	} {
		row := rowWith(lines, test.row)
		if row == "" {
			t.Fatalf("no cache row carries %q", test.row)
		}
		if got := strings.Contains(row, backedWords); got != test.backed {
			t.Errorf("the %s row reads %q: backed-up mark %v, want %v", test.row, row, got, test.backed)
		}
	}

	details := plain(strings.Join(onRow(t, frame, "Q8_0").cacheDetailLines(100, 30), "\n"))
	if want := "revision " + qwenRev + " · verified " + verifiedAt.Local().Format(time.DateTime); !strings.Contains(details, want) {
		t.Errorf("Q8_0's details do not carry %q:\n%s", want, details)
	}

	// The cache has moved on from the revision the folder holds: no mark.
	moved := backupWorld()
	moved.cache.Repos[2].Revisions = []string{"ffffffff"}
	for j := range moved.cache.Repos[2].Items {
		for k := range moved.cache.Repos[2].Items[j].Files {
			moved.cache.Repos[2].Items[j].Files[k].Revisions = []string{"ffffffff"}
		}
	}
	frame = opened(t, moved)
	frame, _ = press(t, frame, typed('c'))
	if row := rowWith(cacheList(frame, 40), "Q8_0"); strings.Contains(row, backedWords) {
		t.Errorf("a quant the folder holds at another revision reads %q, marked backed up", row)
	}
}

// An entry that is not cached and whose model the folder holds whole gets a mark
// of its own; an incomplete copy, or a folder that cannot be used, leaves the
// plain not-cached one.
func TestTheEntryListMarksWhatCouldBeRestored(t *testing.T) {
	gemmaQ4 := hubcache.File{Name: "gemma-3-27b-it-Q4_K_M.gguf", Bytes: 16 << 30}
	gemma := func(complete bool) *backup.Folder {
		held := copyOf("b2b2b2b2", verifiedAt, gemmaQ4)
		held.Complete = complete
		return &backup.Folder{Dir: shareDir, Repos: []backup.Repo{{
			ID: "unsloth/gemma-3-27b-it-GGUF", Type: hubcache.RepoModel, Kind: hubcache.KindGGUF,
			Items: []backup.Item{{Label: "Q4_K_M", Current: held}},
		}}}
	}
	for _, test := range []struct {
		name   string
		folder *backup.Folder
		err    error
		mark   string
	}{
		{"a whole copy", gemma(true), nil, backedMark},
		{"an incomplete copy", gemma(false), nil, absentMark},
		{"a folder not mounted", nil, &backup.UnusableError{Dir: shareDir, Reason: backup.NotMounted, Detail: "it does not exist"}, absentMark},
	} {
		t.Run(test.name, func(t *testing.T) {
			world := newTestHost(&fakeServers{})
			world.tree, world.cache = backupTree(), cachedQwen()
			world.folder, world.folderErr = test.folder, test.err
			lines := list(opened(t, world), 10)
			if want := test.mark + "  gemma"; !strings.Contains(lines[0], want) {
				t.Errorf("the gemma row reads %q, want %q", lines[0], want)
			}
			if want := cachedMark + "  qwen"; !strings.Contains(lines[1], want) {
				t.Errorf("the cached qwen row reads %q, want %q — the cache's mark comes first", lines[1], want)
			}
		})
	}
}

// The folder is read when asked about, never on the tick, and one read is out at
// a time: a share that stops answering leaves the views drawing and the keys
// working, and asking again while it hangs starts no second read.
func TestAFolderThatStopsAnsweringFreezesNothing(t *testing.T) {
	world := backupWorld()
	world.gate = make(chan struct{})
	t.Cleanup(func() { close(world.gate) })
	frame, _, _ := testFrameOn(t, world)

	frame, ask := step(t, frame, frame.readEntries())
	if ask == nil {
		t.Fatal("cria opening did not ask for the folder")
	}
	go ask() // the read the runtime would run, hanging on the share

	// Ticks, and the tree reads they bring back, ask the folder nothing.
	for range 3 {
		frame, _ = step(t, frame, tickMsg(time.Now()))
		var asked tea.Cmd
		if frame, asked = step(t, frame, frame.readEntries()); asked != nil {
			t.Fatal("a tick's tree read asked for the folder")
		}
	}
	frame, again := press(t, frame, typed('n'))
	if again != nil {
		t.Error("opening the backup view while a read hangs started a second one")
	}
	if !strings.Contains(plain(frame.View().Content), "reading the backup folder…") {
		t.Errorf("the backup view under a hanging read does not say it is reading:\n%s", plain(frame.View().Content))
	}
	frame, _ = press(t, frame, typed('c'))
	if frame.view != viewCache {
		t.Errorf("c under a hanging read left view %v, want the cache view", frame.view)
	}
	frame, _ = press(t, frame, tea.KeyPressMsg{Code: tea.KeyEscape})
	if frame.view != viewServe {
		t.Errorf("esc under a hanging read left view %v, want the serve view", frame.view)
	}
	if drawn := plain(frame.View().Content); !strings.Contains(drawn, "qwen") {
		t.Errorf("the serve view does not draw under a hanging read:\n%s", drawn)
	}

	time.Sleep(10 * time.Millisecond)
	if reads := world.reads.Load(); reads != 1 {
		t.Errorf("the folder was asked %d times while one read hung, want once", reads)
	}

	// The answer, when it comes, is taken; the read asked for meanwhile goes out.
	frame, next := step(t, frame, folderMsg{dir: shareDir, folder: backedFolder()})
	if frame.folder() == nil || next == nil {
		t.Error("the hung read's answer was not taken, or the read asked for meanwhile did not go out")
	}
}

// Editing backup_dir in config.toml is a new folder to read; the tick re-reading
// the same tree is not.
func TestAMovedBackupDirIsReadAgain(t *testing.T) {
	world := backupWorld()
	frame := opened(t, world)
	if _, ask := step(t, frame, frame.readEntries()); ask != nil {
		t.Error("re-reading the same tree asked for the folder again")
	}
	world.tree.Settings.BackupDir = "/Volumes/elsewhere"
	frame, ask := step(t, frame, frame.readEntries())
	if ask == nil {
		t.Fatal("a moved backup_dir did not ask for the new folder")
	}
	if frame.folder() != nil {
		t.Error("the old folder's read still answers for the new backup_dir")
	}
	// An answer for the folder it moved away from is dropped.
	frame, _ = step(t, frame, folderMsg{dir: shareDir, folder: backedFolder()})
	if frame.folder() != nil {
		t.Error("an answer for the old backup_dir was taken for the new one")
	}
}

// A repository whose first backup has not finished a file yet has a row, so the
// header's total and the list agree, and its details say what it is.
func TestTheBackupViewListsARepositoryWithNoFinishedCopy(t *testing.T) {
	world := backupWorld()
	world.folder = &backup.Folder{Dir: shareDir, Bytes: 3 << 30, Free: 1 << 40, Repos: []backup.Repo{{
		ID: "org/Started-GGUF", Type: hubcache.RepoModel, Kind: hubcache.KindOther,
		Dir: shareDir + "/models--org--Started-GGUF", Bytes: 3 << 30,
	}}}
	frame := opened(t, world)
	frame, _ = press(t, frame, typed('n'))
	if row := rowWith(backupList(frame), "org/Started-GGUF"); !holdsAll(row, []string{noFinishedWords, "3.0 GiB"}) {
		t.Errorf("the started repository reads %q, want %q and its size", row, noFinishedWords)
	}
	if details := backupDetails(frame); !strings.Contains(details, noFinishedWords) || strings.Contains(details, "other") {
		t.Errorf("its details read:\n%s", details)
	}
}

// A read of one folder that hangs does not hold back a read of the folder
// backup_dir was changed to; the hung read's answer is dropped when it lands.
func TestAHungReadDoesNotPinAMovedBackupDir(t *testing.T) {
	world := backupWorld()
	world.gate = make(chan struct{})
	t.Cleanup(func() { close(world.gate) })
	frame, _, _ := testFrameOn(t, world)
	frame, ask := step(t, frame, frame.readEntries())
	if ask == nil {
		t.Fatal("cria opening did not ask for the folder")
	}
	go ask() // hangs on the share

	world.tree.Settings.BackupDir = "/Volumes/elsewhere"
	frame, ask = step(t, frame, frame.readEntries())
	if ask == nil {
		t.Fatal("a moved backup_dir waited for the hung read of the old one")
	}
	frame, _ = step(t, frame, folderMsg{dir: "/Volumes/elsewhere", folder: &backup.Folder{Dir: "/Volumes/elsewhere"}})
	frame, again := step(t, frame, folderMsg{dir: shareDir, folder: backedFolder()})
	if again != nil || frame.folder() == nil || frame.folder().Dir != "/Volumes/elsewhere" {
		t.Errorf("the old folder's late answer replaced the new one's, or asked again")
	}
}
