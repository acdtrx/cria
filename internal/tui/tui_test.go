package tui

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"cria/internal/backup"
	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/hubcache"
	"cria/internal/picks"
	"cria/internal/serve"
	"cria/internal/tools"
)

// fakeServers is the lifecycle as the frame drives it: what one refresh
// answers, who holds a port, and what every action did. It is half the seam
// between this package and a live host, so every display state, every
// contextual key and every refusal is exercised with no state directory, no
// process table and no server (docs/specs/TUI.md).
type fakeServers struct {
	listing serve.StatusListing
	err     error

	record     serve.Record
	startErr   error
	use        serve.PortUse
	useErr     error
	stopErr    error
	killErr    error
	dismissErr error
	holderErr  error
	killing    bool // whether every stop and kill took a SIGKILL

	warmErr error

	// What a bench comes back with, and the progress it reports on the way. A
	// test that only cares that a bench ran leaves them empty.
	benchTasks []serve.BenchTask
	benchSizes []serve.BenchSize
	benchSteps []serve.BenchStep
	benchAt    time.Time

	started   []string
	picked    []config.Selection // the selection each start carried
	stopped   []string
	killed    []string
	dismissed []string
	warmed    []string
	benched   []string // the servers Bench was asked to measure, in order
	specs     []serve.BenchSpec
	holders   []int
	asked     []int // the ports a start asked about, in the order it asked

	// The router this host runs, as the frame reads it: whether cria holds a
	// record of one, whether its process is still there, the phase an
	// observation reports, what the store and the tree compose it to serve, and
	// what the running one says it holds (routerview.go).
	routerRecord   serve.Record
	routerFound    bool
	routerPhase    serve.Phase
	routerModels   serve.RouterModels
	routerChildren serve.RouterChildren
	routerErr      error
	routerModelErr error
	routerStartErr error
	startedRouter  int

	// storeBacked asks routerFrame to point this fixture at the test's own
	// router store, so a composition answers what the frame has just written to
	// it rather than a canned listing (RouterModels, routerFrame).
	storeBacked bool
	routerStore string
}

// The router's half of the seam. A fixture that says nothing about a router is a
// host that has never started one, which is what most of this package's tests
// are about.
func (f *fakeServers) RouterServer() (serve.Server, bool, error) {
	if f.routerErr != nil {
		return serve.Server{}, false, f.routerErr
	}
	if !f.routerFound {
		return serve.Server{}, false, nil
	}
	return serve.Server{Record: f.routerRecord, Live: f.routerPhase != serve.PhaseExited}, true, nil
}

func (f *fakeServers) RouterSnapshot(record serve.Record) (serve.Status, error) {
	phase := f.routerPhase
	if phase == "" {
		phase = serve.PhaseRunning
	}
	return serve.Status{Record: record, Phase: phase, Uptime: time.Minute}, nil
}

// RouterModels answers with the listing a fixture scripted, or — for a fixture
// pointed at a store — with the ids that store holds right now, composed against
// the tree it was given.
//
// The store-backed answer is what lets the inclusion checkbox be exercised: the
// frame writes models.json and asks for the composition again in the same
// keypress, and a fake that answered from a canned listing could never show the
// mark move. The composition's own rules stay serve's — what is reproduced here
// is only that the store is what it reads.
func (f *fakeServers) RouterModels(tree *config.Tree) (serve.RouterModels, error) {
	if f.routerModelErr != nil {
		return serve.RouterModels{}, f.routerModelErr
	}
	if f.routerStore == "" {
		return f.routerModels, nil
	}

	held, err := picks.LoadRouter(f.routerStore)
	if err != nil {
		return serve.RouterModels{}, err
	}
	models := serve.RouterModels{Held: held}
	for _, id := range held.IDs() {
		entry, found := tree.Entry(id)
		if !found || entry.Backend != config.BackendLlama {
			models.Skipped = append(models.Skipped, engine.Skipped{
				ID:     id,
				Reason: "the tree declares no llama entry named " + id + " any more",
			})
			continue
		}
		selection, err := picks.Merge(entry, held.Picks(id), nil)
		if err != nil {
			return serve.RouterModels{}, err
		}
		launch, err := config.Resolve(entry, selection)
		if err != nil {
			return serve.RouterModels{}, err
		}
		if err := engine.RouterCarries(launch); err != nil {
			models.Skipped = append(models.Skipped, engine.Skipped{ID: id, Reason: err.Error()})
			continue
		}
		models.Served = append(models.Served, serve.ServedModel{
			ID: id, Repo: entry.Repo, Quant: entry.Quant, Selection: held.Picks(id),
			Section: "[" + entry.Repo + "]\nalias = " + id + "\n",
		})
	}
	return models, nil
}

// StartRouter is the start the router's own view fires, recorded the way every
// other action here is.
func (f *fakeServers) StartRouter(*config.Tree, tools.Report) (serve.Record, serve.RouterModels, error) {
	f.startedRouter++
	if f.routerStartErr != nil {
		return serve.Record{}, serve.RouterModels{}, f.routerStartErr
	}
	record := f.routerRecord
	if record.EntryID == "" {
		record = routerRecord()
	}
	f.routerFound, f.routerRecord = true, record
	return record, f.routerModels, nil
}

func (f *fakeServers) RouterChildren(serve.Record) serve.RouterChildren { return f.routerChildren }

func (f *fakeServers) Snapshots() (serve.StatusListing, error) {
	if f.err != nil {
		return serve.StatusListing{}, f.err
	}
	return f.listing, nil
}

// Running answers off the same listing Snapshots serves: the live server with
// that entry id, if the fixture holds one. A stop or kill removes the record on
// the real manager, so an entry the test has already stopped is not running —
// without that, a restart's second leg would be refused by its own first leg.
func (f *fakeServers) Running(entryID string) (serve.Server, bool, error) {
	for _, status := range f.listing.Servers {
		if status.Phase == serve.PhaseExited || status.EntryID != entryID {
			continue
		}
		if slices.Contains(f.stopped, entryID) || slices.Contains(f.killed, entryID) {
			continue
		}
		return serve.Server{Record: status.Record, Live: true}, true, nil
	}
	return serve.Server{}, false, nil
}

func (f *fakeServers) Start(entry config.Entry, selection config.Selection, _ tools.Report) (serve.Record, error) {
	f.started = append(f.started, entry.ID)
	f.picked = append(f.picked, selection)
	if f.startErr != nil {
		return serve.Record{}, f.startErr
	}
	if f.record.EntryID != "" {
		return f.record, nil
	}
	return serve.Record{EntryID: entry.ID, Backend: entry.Backend, Repo: entry.Repo, Quant: entry.Quant,
		Host: entry.Host, Port: entry.Port, PID: 4242, LogPath: "/state/logs/" + entry.ID + ".log"}, nil
}

func (f *fakeServers) Stop(record serve.Record) (bool, error) {
	f.stopped = append(f.stopped, record.EntryID)
	return f.killing, f.stopErr
}

func (f *fakeServers) Kill(record serve.Record) (bool, error) {
	f.killed = append(f.killed, record.EntryID)
	return f.killing, f.killErr
}

func (f *fakeServers) Dismiss(record serve.Record) error {
	f.dismissed = append(f.dismissed, record.EntryID)
	return f.dismissErr
}

// Warm answers the way a server that loaded its weights does, and records every
// entry it was asked to load.
//
// It judges nothing. Whether an engine's server has weights left to warm is
// cria's own gate (internal/engine, docs/specs/SERVE.md): a fake that asked the
// same question would answer with its own copy of the rule, and a frame that
// stopped consulting it would still look right here.
func (f *fakeServers) Warm(record serve.Record) error {
	f.warmed = append(f.warmed, record.EntryID)
	return f.warmErr
}

// Bench answers with the kinds and sizes a test scripted — each only when the
// spec runs its part, as serve's does — reporting whatever progress it gave
// along the way. The measurement itself is serve's: what is exercised here is
// which server the pane measured, and how the answer is drawn.
func (f *fakeServers) Bench(record serve.Record, spec serve.BenchSpec, report func(serve.BenchStep)) serve.BenchResult {
	f.benched = append(f.benched, record.EntryID)
	f.specs = append(f.specs, spec)
	for _, step := range f.benchSteps {
		report(step)
	}
	result := serve.BenchResult{Record: record, StartedAt: f.benchAt, Spec: spec}
	if spec.Parts != serve.BenchSweep {
		result.Tasks = f.benchTasks
	}
	if spec.Parts != serve.BenchTasks {
		result.Sizes = f.benchSizes
	}
	return result
}

func (f *fakeServers) PortUse(port int) (serve.PortUse, error) {
	f.asked = append(f.asked, port)
	return f.use, f.useErr
}

// KillHolder answers the way a killed process does: the port loses that holder,
// so the re-check the modal runs afterwards sees what the kill changed.
func (f *fakeServers) KillHolder(holder serve.Holder) error {
	f.holders = append(f.holders, holder.PID)
	if f.holderErr != nil {
		return f.holderErr
	}
	var left []serve.Holder
	for _, held := range f.use.Holders {
		if held.PID != holder.PID {
			left = append(left, held)
		}
	}
	f.use.Holders = left
	return nil
}

// testHost is the other half of the seam: the config tree the frame lists, the
// tool check that says what may be launched, the hub cache both lists are drawn
// from, and the surgery the cache view's delete key drives.
type testHost struct {
	servers  *fakeServers
	tree     *config.Tree
	treeErr  error
	report   tools.Report
	cache    *hubcache.Cache
	cacheErr error
	surgery  *fakeSurgery
	checks   int // how many times the tool check was run

	// The backup folder a read answers with, and a gate that holds every read
	// until it is closed — a share that stops answering. reads counts the reads
	// asked for, from whichever goroutine runs them.
	folder    *backup.Folder
	folderErr error
	gate      chan struct{}
	reads     atomic.Int32

	// The backup job's request side: what was asked of it and what it answers.
	jobs *fakeJobs
	// The backup folder's delete, and its read of one repository.
	shelf *fakeShelf
}

// fakeJobs is the backup job as the frame drives it: the requests it was handed,
// and the status, start refusal and stop answer a test sets.
type fakeJobs struct {
	started   []backup.Request
	startedAt time.Time // when the job Start starts began
	startErr  error
	status    backup.Status
	stopped   int
}

func (f *fakeJobs) Start(_ context.Context, request backup.Request) (*backup.Job, error) {
	if f.startErr != nil {
		return nil, f.startErr
	}
	f.started = append(f.started, request)
	return &backup.Job{Op: request.Op, Targets: request.Targets, Started: f.startedAt}, nil
}
func (f *fakeJobs) Status() (backup.Status, error) { return f.status, nil }
func (f *fakeJobs) Stop() (backup.Status, bool, error) {
	f.stopped++
	return f.status, f.status.Running, nil
}

// newTestHost is a host with nothing declared and every tool in place.
func newTestHost(fake *fakeServers) *testHost {
	return &testHost{
		servers: fake,
		tree:    &config.Tree{Root: "/home/u/.config/cria"},
		report:  usableTools(),
		cache:   &hubcache.Cache{},
		surgery: &fakeSurgery{},
		jobs:    &fakeJobs{},
		shelf:   &fakeShelf{},
	}
}

func (h *testHost) host() host {
	return host{
		servers: h.servers,
		entries: func() (*config.Tree, error) { return h.tree, h.treeErr },
		tools: func(config.Settings) tools.Report {
			h.checks++
			return h.report
		},
		cache:   func() (*hubcache.Cache, error) { return h.cache, h.cacheErr },
		surgery: h.surgery.surgery(),
		backup: func(string) (*backup.Folder, error) {
			h.reads.Add(1)
			if h.gate != nil {
				<-h.gate
			}
			return h.folder, h.folderErr
		},
		jobs:  h.jobs,
		shelf: h.shelf.shelf(),
	}
}

// usableTools is a host with every managed tool found and fit.
func usableTools() tools.Report {
	return tools.Report{
		LlamaServer: tools.Tool{Name: tools.LlamaServer, Status: tools.StatusFound,
			Path: "/opt/homebrew/bin/llama-server", Build: 7000, Router: true},
		MLXLMServer: tools.Tool{Name: tools.MLXLMServer, Status: tools.StatusFound, Path: "/opt/homebrew/bin/mlx_lm.server"},
		VLLM:        tools.Tool{Name: tools.VLLM, Status: tools.StatusFound, Path: "/usr/local/bin/vllm"},
		Splash:      tools.Tool{Name: tools.Splash, Status: tools.StatusFound, Path: "/opt/homebrew/bin/splash"},
		HF:          tools.Tool{Name: tools.HF, Status: tools.StatusFound, Path: "/opt/homebrew/bin/hf"},
	}
}

// testTree is a config tree with one entry per case the list has to draw: two
// llama entries — one on the tree's default port, one on its own — an mlx entry
// under the other tab, and an entry file cria had to refuse.
func testTree() *config.Tree {
	root := "/home/u/.config/cria"
	return &config.Tree{
		Root:     root,
		Settings: config.Settings{DefaultPort: 8080},
		Entries: []config.Entry{
			{
				ID: "gemma", Path: root + "/models/gemma.toml", Backend: config.BackendLlama,
				Repo: "unsloth/gemma-3-27b-it-GGUF", Quant: "Q4_K_M", Port: 8081, Host: "0.0.0.0", Name: "gemma",
			},
			{
				ID: "mlx-qwen", Path: root + "/models/mlx-qwen.toml", Backend: config.BackendMLX,
				Repo: "mlx-community/Qwen3-30B-A3B-4bit", Port: 8080, Host: "127.0.0.1", Name: "mlx qwen",
			},
			{
				ID: "qwen", Path: root + "/models/qwen.toml", Backend: config.BackendLlama,
				Repo: "unsloth/Qwen3-30B-A3B-GGUF", Quant: "UD-Q4_K_XL", Port: 8080, Host: "0.0.0.0",
				Name: "qwen 30b", Args: []string{"--ctx-size", "16384", "--jinja"},
			},
		},
		Broken: []config.BrokenEntry{{
			ID:   "typo",
			Path: root + "/models/typo.toml",
			Err:  &config.KeyError{Key: "prot", Reason: "unknown key"},
		}},
	}
}

// choicesTree is that tree with qwen written the way a family of variations is
// written now: one entry with two axes instead of one file per combination
// (docs/specs/CONFIG.md). Its quant comes from the picked option, and its first
// options — q4 and coding — are the config defaults.
func choicesTree() *config.Tree {
	tree := testTree()
	qwen := &tree.Entries[2]
	qwen.Quant = ""
	qwen.Choices = []config.Choice{
		{Name: "quant", Options: []config.ChoiceOption{
			{Name: "q4", Quant: "UD-Q4_K_XL"},
			{Name: "q6", Quant: "UD-Q6_K_XL"},
			{Name: "q8", Quant: "UD-Q8_K_XL"},
		}},
		{Name: "layout", Options: []config.ChoiceOption{
			{Name: "coding", Args: []string{"--parallel", "2"}},
			{Name: "chat", Args: []string{"--parallel", "1"}},
		}},
	}
	return tree
}

// choicesFrame is the frame over that tree, the cursor on qwen — the entry every
// picks case below reads or launches.
func choicesFrame(t *testing.T, fake *fakeServers) (model, *testHost) {
	t.Helper()
	frame, world, _ := testFrameOn(t, newTestHost(fake))
	world.tree, world.cache = choicesTree(), cachedQwen()
	return load(t, frame).reselect(1), world
}

// testFrame is a model over a temporary state root, so a preferences write in a
// test lands nowhere near the host's own.
func testFrame(t *testing.T, fake *fakeServers) (model, string) {
	t.Helper()
	frame, _, root := testFrameOn(t, newTestHost(fake))
	return frame, root
}

// testFrameOn is testFrame over a host a test has arranged.
func testFrameOn(t *testing.T, world *testHost) (model, *testHost, string) {
	t.Helper()
	root := t.TempDir()
	saved, err := loadPrefs(root)
	if err != nil {
		t.Fatalf("loading the preferences of a fresh state root: %v", err)
	}
	stored, err := picks.Load(root)
	if err != nil {
		t.Fatalf("loading the picks of a fresh state root: %v", err)
	}
	frame := newModel(world.host(), root, saved, stored, nil)
	frame.width, frame.height = 120, 40
	return frame, world, root
}

// load is one read of the config tree through the frame, the way a tick takes
// it: the real command, then the real handler.
func load(t *testing.T, frame model) model {
	t.Helper()
	msg, ok := frame.readEntries().(entriesMsg)
	if !ok {
		t.Fatal("reading the config tree did not answer with the tree")
	}
	return frame.loaded(msg)
}

// run drives one command to the message it answers with.
func run(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	if cmd == nil {
		t.Fatal("the key returned no command")
	}
	return cmd()
}

// press is one keystroke through Update, back as a model.
func press(t *testing.T, frame model, key tea.KeyPressMsg) (model, tea.Cmd) {
	t.Helper()
	next, cmd := frame.Update(key)
	pressed, ok := next.(model)
	if !ok {
		t.Fatalf("Update returned a %T, want the frame's own model", next)
	}
	return pressed, cmd
}

// typed is a printable key as the terminal reports it.
func typed(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

// The frame draws its three parts in every view: the box that says what is
// running, the screen, and the bar that says what works right now.
func TestFrameDrawsBoxScreenAndKeybar(t *testing.T) {
	frame, world, _ := testFrameOn(t, newTestHost(&fakeServers{}))
	world.tree = testTree()
	frame = load(t, frame)
	drawn := plain(frame.View().Content)

	for _, part := range []string{statusTitle, "no server has been started yet", "serve · llama",
		"qwen", detailTitle, "selection", "⏎ start", "global", "⇥ backend", "q quit"} {
		if !strings.Contains(drawn, part) {
			t.Errorf("the frame does not draw %q:\n%s", part, drawn)
		}
	}
}

// c opens the cache and esc comes back, and the status box stays: it appears in
// every view, the cache view included (docs/specs/TUI.md).
// esc answers what is on screen: a visible alert first, the cache view's way
// back second — and the bar names whichever of the two is next
// (docs/specs/TUI.md).
func TestEscDismissesTheAlertBeforeLeading(t *testing.T) {
	frame, _ := testFrame(t, &fakeServers{})
	frame = frame.show(viewCache)
	frame.alert = alert{text: "port 8080 is held by a process cria did not start", bad: true}

	bar := plain(renderKeybar(200, frame.groups()...))
	if !strings.Contains(bar, "esc dismiss") || strings.Contains(bar, "esc back") {
		t.Errorf("the bar reads %q while an alert shows, want esc to dismiss it", bar)
	}

	frame, _ = press(t, frame, escape)
	if frame.alert.text != "" {
		t.Errorf("esc left the alert up: %q", frame.alert.text)
	}
	if frame.view != viewCache {
		t.Error("esc changed the view while it was dismissing the alert")
	}

	bar = plain(renderKeybar(200, frame.groups()...))
	if !strings.Contains(bar, "esc back") || strings.Contains(bar, "esc dismiss") {
		t.Errorf("the bar reads %q after the dismissal, want esc to lead back", bar)
	}
	frame, _ = press(t, frame, escape)
	if frame.view != viewServe {
		t.Error("the second esc did not lead back to the serve view")
	}
}

// The notice row is reserved: a frame with nothing to say is exactly as tall as
// one with an alert, so nothing shifts when a notice appears or goes
// (docs/specs/TUI.md).
func TestTheNoticeRowIsReserved(t *testing.T) {
	frame, _ := testFrame(t, &fakeServers{})
	quiet := lipgloss.Height(frame.frame())

	frame.alert = alert{text: "reclaimed 84.1 MiB from unsloth/SmolLM2-135M-Instruct-GGUF:Q2_K"}
	if talking := lipgloss.Height(frame.frame()); talking != quiet {
		t.Errorf("the frame grew from %d to %d rows when the alert appeared", quiet, talking)
	}
}

func TestViewKeysSwitchScreens(t *testing.T) {
	frame, _ := testFrame(t, &fakeServers{})

	frame, _ = press(t, frame, typed('c'))
	if frame.view != viewCache {
		t.Fatalf("the cache key left the frame on %v, want the cache view", frame.view)
	}
	drawn := plain(frame.View().Content)
	if !strings.Contains(drawn, "cache") {
		t.Errorf("the cache view does not name itself:\n%s", drawn)
	}
	if !strings.Contains(drawn, statusTitle) || !strings.Contains(drawn, "no server has been started yet") {
		t.Errorf("the status box is missing from the cache view:\n%s", drawn)
	}

	frame, _ = press(t, frame, escape)
	if frame.view != viewServe {
		t.Errorf("esc left the frame on %v, want it back on the serve view", frame.view)
	}
}

// The backend toggle is sticky: it changes what the serve view shows and it is
// written down, so the next launch opens on the same backend.
func TestBackendToggleIsWrittenDown(t *testing.T) {
	frame, root := testFrame(t, &fakeServers{})

	frame, _ = press(t, frame, tea.KeyPressMsg{Code: tea.KeyTab})
	if frame.prefs.Backend != config.BackendMLX {
		t.Fatalf("the toggle left the backend at %q, want %q", frame.prefs.Backend, config.BackendMLX)
	}
	if drawn := plain(frame.View().Content); !strings.Contains(drawn, "serve · mlx") {
		t.Errorf("the serve view does not name the active backend:\n%s", drawn)
	}

	saved, err := loadPrefs(root)
	if err != nil {
		t.Fatalf("reading the preferences back: %v", err)
	}
	if saved.Backend != config.BackendMLX {
		t.Errorf("the next launch would open on %q, want %q", saved.Backend, config.BackendMLX)
	}

	frame, _ = press(t, frame, tea.KeyPressMsg{Code: tea.KeyTab})
	if frame.prefs.Backend != config.BackendVLLM {
		t.Errorf("the toggle left the backend at %q, want %q", frame.prefs.Backend, config.BackendVLLM)
	}
	frame, _ = press(t, frame, tea.KeyPressMsg{Code: tea.KeyTab})
	if frame.prefs.Backend != config.BackendSplash {
		t.Errorf("the toggle left the backend at %q, want %q", frame.prefs.Backend, config.BackendSplash)
	}
	frame, _ = press(t, frame, tea.KeyPressMsg{Code: tea.KeyTab})
	if frame.prefs.Backend != config.BackendScript {
		t.Errorf("the toggle left the backend at %q, want %q", frame.prefs.Backend, config.BackendScript)
	}
	frame, _ = press(t, frame, tea.KeyPressMsg{Code: tea.KeyTab})
	if frame.prefs.Backend != config.BackendRouter {
		t.Errorf("the toggle left the backend at %q, want %q", frame.prefs.Backend, config.BackendRouter)
	}
	frame, _ = press(t, frame, tea.KeyPressMsg{Code: tea.KeyTab})
	if frame.prefs.Backend != config.BackendLlama {
		t.Errorf("the toggle left the backend at %q, want it back on %q", frame.prefs.Backend, config.BackendLlama)
	}
}

// The toggle says nothing under the status box: the pane title already names the
// backend, in that backend's own colour, and a line reporting the change would
// still be sitting there long after it (docs/specs/TUI.md).
func TestBackendToggleReportsItselfInTheTitle(t *testing.T) {
	frame, world, _ := testFrameOn(t, newTestHost(&fakeServers{}))
	world.tree = testTree()
	frame = load(t, frame)

	frame, _ = press(t, frame, tea.KeyPressMsg{Code: tea.KeyTab})
	if frame.alert.text != "" {
		t.Errorf("the toggle left %q under the status box, want the title to carry the change alone", frame.alert.text)
	}

	// The two backends are told apart by colour, not only by the word.
	title := frame.serveTitle()
	if !strings.Contains(title, backendTone(config.BackendMLX).Render("mlx")) {
		t.Errorf("the title does not spell mlx in the mlx colour: %q", title)
	}
	if plain(title) != "serve · mlx" {
		t.Errorf("the title reads %q, want %q", plain(title), "serve · mlx")
	}
	if backendTone(config.BackendLlama).GetForeground() == backendTone(config.BackendMLX).GetForeground() {
		t.Error("both backends are drawn in one colour; the active one has to be recognisable at a glance")
	}

	// And an alert already on screen goes with the keypress rather than
	// outliving it.
	frame.alert = alert{text: "stopped qwen"}
	frame, _ = press(t, frame, tea.KeyPressMsg{Code: tea.KeyTab})
	if frame.alert.text != "" {
		t.Errorf("the toggle kept %q from the keypress before it", frame.alert.text)
	}
}

// Navigation is one key each way, and the bar offers exactly the one that works
// where the user is standing (docs/specs/TUI.md).
func TestNavigationKeysAreScopedToTheView(t *testing.T) {
	frame, _ := testFrame(t, &fakeServers{})

	bar := plain(renderKeybar(200, frame.groups()...))
	if !strings.Contains(bar, "c cache") {
		t.Errorf("the serve view's keybar reads %q, want the key that opens the cache", bar)
	}
	if strings.Contains(bar, "esc back") || strings.Contains(bar, "v view") {
		t.Errorf("the serve view's keybar offers a way back from where it is: %q", bar)
	}

	frame, _ = press(t, frame, typed('c'))
	bar = plain(renderKeybar(200, frame.groups()...))
	if !strings.Contains(bar, "esc back") {
		t.Errorf("the cache view's keybar reads %q, want esc to come back", bar)
	}
	if strings.Contains(bar, "c cache") {
		t.Errorf("the cache view offers the key that opens it: %q", bar)
	}

	// The key that is gone is gone: v does nothing in either view.
	frame, _ = press(t, frame, typed('v'))
	if frame.view != viewCache {
		t.Errorf("v moved the frame to %v; the view key is c now", frame.view)
	}
}

// esc closes whatever has the keyboard before it means "back": a pane over the
// cache view is what the key is reached for there.
func TestEscapeClosesOverlaysBeforeLeavingTheCacheView(t *testing.T) {
	frame, _ := testFrame(t, &fakeServers{})
	frame, _ = press(t, frame, typed('c'))

	frame, cmd := press(t, frame, typed('t'))
	frame = answer(t, frame, cmd)
	if !frame.toolsOpen {
		t.Fatal("the tools pane did not open over the cache view")
	}

	frame, _ = press(t, frame, escape)
	if frame.toolsOpen {
		t.Error("esc left the tools pane up")
	}
	if frame.view != viewCache {
		t.Errorf("esc closed the pane and left the view too: %v", frame.view)
	}

	frame, _ = press(t, frame, escape)
	if frame.view != viewServe {
		t.Errorf("esc with nothing over the cache view left the frame on %v", frame.view)
	}
}

// Quit is quit, by either key.
func TestQuitKeys(t *testing.T) {
	for name, key := range map[string]tea.KeyPressMsg{
		"q":      typed('q'),
		"ctrl+c": {Code: 'c', Mod: tea.ModCtrl},
	} {
		t.Run(name, func(t *testing.T) {
			frame, _ := testFrame(t, &fakeServers{})
			_, cmd := press(t, frame, key)
			if cmd == nil {
				t.Fatal("the quit key returned no command")
			}
			if _, quit := cmd().(tea.QuitMsg); !quit {
				t.Errorf("the quit key returned %T, want a quit", cmd())
			}
		})
	}
}

// The server keys follow what the box shows, in the bar and on the keyboard
// alike: a key that is not drawn does nothing when pressed
// (docs/specs/TUI.md).
func TestServerKeysFollowTheStatusBox(t *testing.T) {
	cases := []struct {
		name    string
		listing serve.StatusListing
		last    string
		want    []string
		gone    []string
	}{
		{
			name: "a fresh host offers no server keys at all",
			gone: []string{"s stop", "K kill", "l log", "r restart", "d dismiss"},
		},
		{
			name: "a stopped box still has something to restart",
			last: "qwen",
			want: []string{"r restart"},
			gone: []string{"s stop", "K kill", "l log", "d dismiss"},
		},
		{
			name:    "a running server can be stopped, killed and read",
			listing: serve.StatusListing{Servers: []serve.Status{liveStatus(serve.PhaseRunning)}},
			want:    []string{"s stop", "K kill", "l log", "r restart"},
			gone:    []string{"d dismiss"},
		},
		{
			name:    "an exited record can be read and dismissed, not stopped",
			listing: serve.StatusListing{Servers: []serve.Status{liveStatus(serve.PhaseExited)}},
			want:    []string{"l log", "r restart", "d dismiss"},
			gone:    []string{"s stop", "K kill"},
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			frame, _ := testFrame(t, &fakeServers{listing: test.listing})
			frame.prefs.LastStarted = test.last
			frame = frame.observed(snapshotMsg{listing: test.listing})

			bar := plain(renderKeybar(200, frame.groups()...))
			for _, hint := range test.want {
				if !strings.Contains(bar, hint) {
					t.Errorf("the keybar reads %q, want it to offer %q", bar, hint)
				}
			}
			for _, hint := range test.gone {
				if strings.Contains(bar, hint) {
					t.Errorf("the keybar reads %q, want it not to offer %q", bar, hint)
				}
			}
		})
	}

	// A key the bar does not draw does nothing: the two must never disagree.
	frame, _ := testFrame(t, &fakeServers{})
	frame, _ = press(t, frame, typed('s'))
	if frame.alert.text != "" {
		t.Errorf("stop acted with nothing running: %q", frame.alert.text)
	}
}

// An observation that failed keeps the last good box on screen and says what
// could not be read — an empty box would claim nothing is running, which is a
// plausible-looking lie about a host cria could not ask (CODING-RULES §4).
func TestRefreshFailuresAreStickyUntilOneSucceeds(t *testing.T) {
	running := serve.StatusListing{Servers: []serve.Status{liveStatus(serve.PhaseRunning)}}
	frame, _ := testFrame(t, &fakeServers{})

	frame = frame.observed(snapshotMsg{listing: running})
	frame = frame.observed(snapshotMsg{err: errors.New("cannot read the server records")})

	drawn := plain(frame.View().Content)
	if !strings.Contains(drawn, "cannot read the server records") {
		t.Errorf("the frame does not report the failed observation:\n%s", drawn)
	}
	if !strings.Contains(drawn, "running") {
		t.Errorf("the frame dropped the last good observation:\n%s", drawn)
	}

	// Every further failure keeps it there; only a reading supersedes it.
	frame = frame.observed(snapshotMsg{err: errors.New("cannot read the server records")})
	if frame.failure == nil {
		t.Error("a second failure cleared the first one")
	}
	frame = frame.observed(snapshotMsg{listing: running})
	if frame.failure != nil {
		t.Errorf("a successful observation left %v on screen", frame.failure)
	}
}

// The refresh runs off the UI thread and re-arms itself, so the box keeps up
// with a host nothing pushes from (docs/specs/SERVE.md).
func TestRefreshTickObservesAndRearms(t *testing.T) {
	fake := &fakeServers{listing: serve.StatusListing{Servers: []serve.Status{liveStatus(serve.PhaseRunning)}}}
	frame, _ := testFrame(t, fake)
	frame.interval = time.Millisecond

	next, cmd := frame.Update(tickMsg{})
	if cmd == nil {
		t.Fatal("the tick returned no commands")
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatalf("the tick returned a %T, want an observation and the next tick", cmd())
	}
	if len(batch) != 4 {
		t.Fatalf("the tick returned %d commands, want the observation, the config tree, the backup job's record and the next tick", len(batch))
	}

	observed, listed, jobRead, rearmed := false, false, false, false
	for _, each := range batch {
		switch msg := each().(type) {
		case snapshotMsg:
			observed = true
			if len(msg.listing.Servers) != 1 {
				t.Errorf("the observation carried %d servers, want the one the host holds", len(msg.listing.Servers))
			}
		case entriesMsg:
			listed = true
		case jobMsg:
			jobRead = true
		case tickMsg:
			rearmed = true
		}
	}
	if !jobRead {
		t.Error("the tick did not read the backup job's record")
	}
	if !observed {
		t.Error("the tick did not take an observation")
	}
	if !listed {
		t.Error("the tick did not re-read the config tree")
	}
	if !rearmed {
		t.Error("the tick did not arm the next one")
	}
	if _, ok := next.(model); !ok {
		t.Errorf("the tick returned a %T, want the frame's own model", next)
	}
}

// Preferences that could not be read do not stop the program: it opens on the
// defaults and carries the reason on screen.
func TestBrokenPreferencesAreReportedOnScreen(t *testing.T) {
	frame := newModel(newTestHost(&fakeServers{}).host(), t.TempDir(), defaultPrefs(), nil,
		errors.New("the UI preferences are unreadable"))
	frame.width, frame.height = 120, 40

	if !strings.Contains(plain(frame.View().Content), "the UI preferences are unreadable") {
		t.Errorf("the frame does not report the preferences it could not read:\n%s", plain(frame.View().Content))
	}
}

// A picks store cria could not read does not stop the program either: the
// reason is reported once, the entries run their config defaults, and the next
// pick writes a good file over it (docs/specs/CONFIG.md, Choices).
func TestABrokenPicksStoreIsReportedAndTheDefaultsStand(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "choices.json"), []byte("{ not json"), 0o644); err != nil {
		t.Fatalf("writing a corrupt picks store: %v", err)
	}
	stored, err := picks.Load(root)
	if err == nil {
		t.Fatal("a corrupt picks store loaded without a word")
	}

	world := newTestHost(&fakeServers{})
	world.tree, world.cache = choicesTree(), cachedQwen()
	frame := newModel(world.host(), root, defaultPrefs(), stored, err)
	frame.width, frame.height = 120, 40
	frame = load(t, frame).reselect(1)

	if !strings.Contains(frame.alert.text, "unreadable") {
		t.Errorf("the frame says %q, want the reason the picks could not be read", frame.alert.text)
	}
	if !strings.Contains(plain(frame.View().Content), "the stored picks at") {
		t.Errorf("the reading is not on screen:\n%s", plain(frame.View().Content))
	}
	qwen := frame.tree.Entries[2]
	if want := (config.Selection{"quant": "q4", "layout": "coding"}); !maps.Equal(frame.picks(qwen), want) {
		t.Errorf("a broken store left the entry on %v, want the config defaults %v", frame.picks(qwen), want)
	}

	// Once: the store is read at launch and nowhere else, so a dismissed
	// reading does not come back on the next tick.
	frame, _ = press(t, frame, escape)
	frame = load(t, frame)
	if frame.alert.text != "" {
		t.Errorf("the frame says %q after the reading was dismissed, want the line empty", frame.alert.text)
	}
}

// The frame follows the terminal, and survives one no reasonable layout fits
// in: the status box and the keybar are true everywhere, so a screen too short
// for everything drops the view pane rather than either of them.
func TestFrameFollowsTheTerminal(t *testing.T) {
	frame, world, _ := testFrameOn(t, newTestHost(&fakeServers{}))
	world.tree = testTree()
	frame = load(t, frame)

	resized, _ := frame.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	frame = resized.(model)
	if frame.width != 40 || frame.height != 12 {
		t.Fatalf("the frame is %dx%d, want 40x12", frame.width, frame.height)
	}
	drawn := plain(frame.View().Content)
	if !strings.Contains(drawn, "qwen") {
		t.Errorf("a 40x12 terminal fits the whole frame, but the entry list is missing:\n%s", drawn)
	}
	for _, line := range strings.Split(drawn, "\n") {
		if lipgloss.Width(line) > 40 {
			t.Errorf("a line is %d cells wide in a 40-cell terminal: %q", lipgloss.Width(line), line)
		}
	}

	tiny, _ := frame.Update(tea.WindowSizeMsg{Width: 12, Height: 6})
	frame = tiny.(model)
	drawn = plain(frame.View().Content)
	if strings.Contains(drawn, "qwen") {
		t.Errorf("a terminal too short for everything kept the view pane:\n%s", drawn)
	}
	// The bar is the frame's last line, whatever fits on it: a terminal this
	// narrow loses the far end of the bar, never the bar itself.
	lines := strings.Split(strings.TrimRight(drawn, "\n"), "\n")
	if strings.TrimSpace(lines[len(lines)-1]) == "" {
		t.Errorf("a tiny terminal lost the keybar:\n%s", drawn)
	}
	for _, line := range strings.Split(drawn, "\n") {
		if lipgloss.Width(line) > 12 {
			t.Errorf("a line is %d cells wide in a 12-cell terminal: %q", lipgloss.Width(line), line)
		}
	}
}

// A frame drawn before the terminal has said how wide it is still draws.
func TestFrameDrawsBeforeTheFirstResize(t *testing.T) {
	frame := newModel(newTestHost(&fakeServers{}).host(), t.TempDir(), defaultPrefs(), nil, nil)
	if frame.frameWidth() != defaultWidth {
		t.Errorf("the frame draws at %d cells before the first resize, want %d", frame.frameWidth(), defaultWidth)
	}

	frame.width = 0
	if frame.frameWidth() != defaultWidth {
		t.Errorf("a terminal reporting no width draws at %d, want %d", frame.frameWidth(), defaultWidth)
	}
	frame.width = 3
	if frame.frameWidth() != minWidth {
		t.Errorf("a 3-cell terminal draws at %d, want the floor %d", frame.frameWidth(), minWidth)
	}
	// A terminal cria can follow is followed exactly: the frame is never wider
	// than the window it is drawn in.
	frame.width = 31
	if frame.frameWidth() != 31 {
		t.Errorf("a 31-cell terminal draws at %d, want 31", frame.frameWidth())
	}
}

// A script entry's backend is spelled in Rosewater, a hue no other backend is drawn
// in (docs/specs/TUI.md).
func TestAScriptEntrysBackendIsSpelledInRosewater(t *testing.T) {
	const rosewater = "#f5e0dc"
	for _, served := range engine.All() {
		drawn := hexOf(backendTone(served.ID()).GetForeground())
		if (drawn == rosewater) != (served.ID() == config.BackendScript) {
			t.Errorf("the %q backend is drawn in %s", served.ID(), drawn)
		}
	}
}

// scriptFrame is a frame over a tree with one script entry, "cluster", on the toggle's
// script view.
func scriptFrame(t *testing.T, fake *fakeServers) model {
	t.Helper()
	frame, world, _ := testFrameOn(t, newTestHost(fake))
	tree := testTree()
	tree.Entries = append(tree.Entries, config.Entry{
		ID: "cluster", Path: tree.Root + "/models/cluster.toml", Backend: config.BackendScript, Program: testProgram(t),
		Repo: "org/Cluster-FP8", Port: 8080, Host: "0.0.0.0", Name: "cluster", Args: []string{"--nodes", "4"},
	})
	world.tree = tree
	frame = load(t, frame)
	for range 4 {
		frame, _ = press(t, frame, tea.KeyPressMsg{Code: tea.KeyTab})
	}
	if frame.prefs.Backend != config.BackendScript {
		t.Fatalf("four presses left the toggle on %q, want script", frame.prefs.Backend)
	}
	return frame
}

// testProgram is a file cria may run.
func testProgram(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "serve-cluster")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// scriptStatus is the script entry's server in one phase.
func scriptStatus(phase serve.Phase) serve.Status {
	status := liveStatus(phase)
	status.EntryID, status.Backend, status.Repo, status.Quant = "cluster", config.BackendScript, "org/Cluster-FP8", ""
	return status
}

// Script entries are listed under their own backend, with the command a start would
// run, and their servers show the phases every server has.
func TestTheScriptViewShowsItsEntriesTheirCommandAndPhases(t *testing.T) {
	frame := scriptFrame(t, &fakeServers{})
	program := frame.tree.Entries[len(frame.tree.Entries)-1].Program

	drawn := plain(frame.View().Content)
	if !strings.Contains(drawn, "serve · script") || !strings.Contains(drawn, "cluster") || strings.Contains(drawn, "mlx-community") {
		t.Errorf("the script view draws\n%s\nwant the script entry under its backend", drawn)
	}
	detail := strings.Join(strings.Fields(plain(strings.Join(frame.detailLines(400, 40), " "))), " ")
	if want := program + " --model org/Cluster-FP8 --host 0.0.0.0 --port 8080 --nodes 4"; !strings.Contains(detail, want) {
		t.Errorf("the detail reads %q, want the composed command %q", detail, want)
	}
	for _, phase := range []serve.Phase{serve.PhaseStarting, serve.PhaseDownloading, serve.PhaseRunning, serve.PhaseUnhealthy, serve.PhaseExited} {
		seen := frame.observed(snapshotMsg{listing: serve.StatusListing{Servers: []serve.Status{scriptStatus(phase)}}})
		if drawn := plain(seen.View().Content); !strings.Contains(drawn, string(phase)) {
			t.Errorf("a script server that is %s is drawn as\n%s", phase, drawn)
		}
	}
}

// What a killed script may have left running is nowhere in the boxes, so the notice line
// says it ahead of anything else, whole on a terminal of 40 columns.
func TestTheNoticeLineSaysWhatAKilledScriptMayHaveLeft(t *testing.T) {
	still := errors.New("pid 4242 is still running")
	unseen := &serve.StartRefusal{Port: 8080, Unseen: &serve.Unseen{Within: time.Minute, Script: scriptStatus(serve.PhaseRunning).Record, Killed: true}}
	for _, test := range []struct {
		name    string
		key     rune
		killing bool
		fake    fakeServers
		noPrefs bool   // the preferences cannot be saved
		says    string // what a wide terminal shows besides
		bad     bool
	}{
		{name: "stop", key: 's', killing: true},
		{name: "kill", key: 'K', killing: true},
		{name: "restart", key: 'r', killing: true},
		{name: "a stop that failed", key: 's', killing: true, fake: fakeServers{stopErr: still}, says: "pid 4242", bad: true},
		{name: "a kill that failed", key: 'K', killing: true, fake: fakeServers{killErr: still}, says: "pid 4242", bad: true},
		{name: "a restart whose stop failed", key: 'r', killing: true, fake: fakeServers{stopErr: still}, says: "pid 4242", bad: true},
		{name: "a restart whose start failed", key: 'r', killing: true, fake: fakeServers{startErr: errors.New("exec format error")}, says: "exec format error", bad: true},
		{name: "a restart killed over a port that never went quiet", key: 'r', fake: fakeServers{startErr: unseen}, says: "cannot see", bad: true},
		{name: "a restart whose port was taken meanwhile", key: 'r', killing: true, fake: fakeServers{startErr: &serve.StartRefusal{Port: 8080, Use: serve.PortUse{Holders: []serve.Holder{{PID: 9111}}}}}},
		{name: "a restart whose preferences were not saved", key: 'r', killing: true, noPrefs: true, says: "cannot create the state directory", bad: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := test.fake
			fake.killing = test.killing
			fake.listing = serve.StatusListing{Servers: []serve.Status{scriptStatus(serve.PhaseRunning)}}
			frame := scriptFrame(t, &fake).observed(snapshotMsg{listing: fake.listing})
			if test.noPrefs {
				frame.root = testProgram(t) // a file, where a folder has to be
			}

			frame, cmd := press(t, frame, typed(test.key))
			frame = answer(t, frame, cmd)

			if drawn := drawnAt(t, frame, 40); !strings.Contains(drawn, leftRunning) {
				t.Errorf("40 columns show\n%s\nwant %q whole", drawn, leftRunning)
			}
			if drawn := drawnAt(t, frame, 240); !strings.Contains(drawn, test.says) || frame.alert.bad != test.bad {
				t.Errorf("240 columns show (bad=%v)\n%s\nwant %q too, bad=%v", frame.alert.bad, drawn, test.says, test.bad)
			}
		})
	}
	for _, key := range []rune{'s', 'r'} {
		fake := &fakeServers{listing: serve.StatusListing{Servers: []serve.Status{scriptStatus(serve.PhaseRunning)}}}
		frame, cmd := press(t, scriptFrame(t, fake).observed(snapshotMsg{listing: fake.listing}), typed(key))
		if frame = answer(t, frame, cmd); frame.alert.text != "" {
			t.Errorf("%c inside the grace says %q, want nothing", key, frame.alert.text)
		}
	}
}

// drawnAt is the frame as a terminal of one width shows it.
func drawnAt(t *testing.T, frame model, width int) string {
	t.Helper()
	resized, _ := frame.Update(tea.WindowSizeMsg{Width: width, Height: 40})
	return plain(resized.(model).View().Content)
}

// A script's start refused over a port no holder can be named for has no process to
// offer a kill of: it is said on the notice line.
func TestAPortHeldOutOfSightIsSaidOnTheNoticeLine(t *testing.T) {
	refused := &serve.StartRefusal{Port: 8080, Unseen: &serve.Unseen{Within: time.Minute, Script: liveStatus(serve.PhaseExited).Record}}
	lifecycle := &fakeServers{startErr: refused}
	frame, world, _ := testFrameOn(t, newTestHost(lifecycle))
	world.tree = testTree()
	frame = load(t, frame)

	started := startEntry(world.tree.Entries[0], nil, config.Settings{}, func(config.Settings) tools.Report { return usableTools() }, lifecycle)
	if started.err == nil || len(started.holders) != 0 {
		t.Fatalf("the start came back as %+v, want a refusal with no holder to kill", started)
	}
	next, _ := frame.Update(started)
	if said := next.(model).alert.text; !strings.Contains(said, "port 8080") || !strings.Contains(said, "cannot see") {
		t.Errorf("the notice line says %q, want the port held by something cria cannot see", said)
	}
}

// A splash entry's backend is spelled in Lavender, a hue no other backend is
// drawn in, wherever the backend word is read: the serve view's title and the
// detail pane's backend row (docs/specs/TUI.md).
func TestASplashEntrysBackendIsSpelledInLavender(t *testing.T) {
	const lavender = "#b4befe"
	tone := backendTone(config.BackendSplash)
	if got := hexOf(tone.GetForeground()); got != lavender {
		t.Fatalf("splash is drawn in %s, want Lavender %s", got, lavender)
	}
	for _, served := range engine.All() {
		if served.ID() != config.BackendSplash && hexOf(backendTone(served.ID()).GetForeground()) == lavender {
			t.Errorf("the %q backend is drawn in Lavender too", served.ID())
		}
	}

	frame, world, _ := testFrameOn(t, newTestHost(&fakeServers{}))
	tree := testTree()
	tree.Entries = append(tree.Entries, config.Entry{
		ID: "qwen-splash", Path: tree.Root + "/models/qwen-splash.toml", Backend: config.BackendSplash,
		Repo: "unsloth/Qwen3.8-27B-GGUF", Quant: "UD-Q4_K_XL", Port: 8080, Host: "0.0.0.0", Name: "qwen-splash",
	})
	world.tree = tree
	frame = load(t, frame)
	for range 3 {
		frame, _ = press(t, frame, tea.KeyPressMsg{Code: tea.KeyTab})
	}
	if frame.prefs.Backend != config.BackendSplash {
		t.Fatalf("three presses left the toggle on %q, want splash", frame.prefs.Backend)
	}

	if title := frame.serveTitle(); !strings.Contains(title, tone.Render("splash")) {
		t.Errorf("the title does not spell splash in Lavender: %q", title)
	}
	detail := strings.Join(frame.detailLines(200, 30), "\n")
	if !strings.Contains(plain(detail), "unsloth/Qwen3.8-27B-GGUF") {
		t.Fatalf("the detail pane does not show the splash entry:\n%s", plain(detail))
	}
	if !strings.Contains(detail, tone.Render("splash")) {
		t.Errorf("the detail pane does not spell the splash backend in Lavender:\n%s", detail)
	}
}
