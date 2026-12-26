package cli

import (
	"bytes"
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"cria/internal/backup"
	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/hubcache"
	"cria/internal/picks"
	"cria/internal/procs"
	"cria/internal/serve"
	"cria/internal/tools"
)

// fakeServers is the manager a component test drives: what the state directory
// holds, who holds a port, and what a started server reports on each
// observation. It is the whole seam between this package and a running host, so
// every refusal, every exit code and every rendered document is exercised with
// no server, no port and no state directory.
type fakeServers struct {
	listing   serve.Listing       // what List answers
	snapshots serve.StatusListing // what Snapshots answers
	use       serve.PortUse       // who holds the port a start asks about
	record    serve.Record        // the record Start hands back
	phases    []serve.Phase       // the phases successive Snapshots report; the last one repeats
	progress  serve.Progress      // carried by a snapshot whose phase is downloading
	health    serve.Health        // carried by every snapshot of a started server

	// Who the operating system says is listening on the started server's port.
	// Nil means the record's own pid, which is the normal case: a test only
	// scripts this when it is about attribution.
	listeners    []int
	listenersSet bool

	started            []config.Entry     // the entries Start was called with, in order
	picked             []config.Selection // the selection each of those starts carried
	stopped            []string           // the entries Stop was called for, in order
	warmed             []string           // the servers Warm was asked to load, in order
	killedOnStop       bool               // whether every stop took a SIGKILL
	killedOnDisplace   bool               // ... and every stop of a holder
	runningOnceStarted *serve.Server      // what a start leaves running, a failed one included
	runningErr         error              // what Running answers instead, once a start was made
	stillAnswers       string             // the one address that goes on answering after its server was killed
	benched            []string           // the servers Bench was asked to measure, in order
	specs              []serve.BenchSpec
	asked              []int // the ports PortUse was asked about, in order
	observed           int   // how many snapshots the wait took
	snapshotsAsked     int   // how many it asked for, the unanswered ones included

	// A swap's own trail (validate.go): the holders it stopped keeping their
	// records, the held records it put back, and the servers it asked for a
	// completion — each in order, so a test reads the protocol off them.
	displaced []string
	restored  []serve.Record
	proved    []string

	// What the port holder answers about its own work, and what Restore hands
	// back. A test that scripts neither gets an idle holder and the record that
	// was held, which is what a swap that went as planned looks like.
	generation serve.Generation
	putBack    serve.Record

	// What a bench comes back with, and the progress it reports on the way. A
	// test that only cares that a bench ran leaves them empty.
	benchTasks []serve.BenchTask
	benchSizes []serve.BenchSize
	benchSteps []serve.BenchStep

	// onWarm runs while Warm is in flight, so a test can read what cria had
	// printed by the time it started loading the weights.
	onWarm func()

	// The router this host has, if any: whether a record exists, what it says,
	// whether its process is still there, and the phase an observation reports.
	// routerStarts holds the engine config each start was composed from.
	routerRecord   serve.Record
	routerFound    bool
	routerLive     bool
	routerPhase    serve.Phase
	routerStarts   []config.RouterConfig
	routerStartErr error
	routerErr      error

	// The models under the router: what a composition says the preset carries,
	// what a running one answers that it holds, and whether one of them is
	// answering somebody. loaded and unloaded record the two verbs, in order.
	routerModels     serve.RouterModels
	routerModelsErr  error
	routerChildren   serve.RouterChildren
	routerGeneration serve.Generation
	loaded           []string
	unloaded         []string
	loadErr          error
	unloadErr        error

	startErr    error
	stopErr     error
	listErr     error
	snapshotErr error
	// snapshotFails are the observations of one server, counted from 0, that get no answer.
	snapshotFails map[int]error
	portErr       error
	listenersErr  error
	warmErr       error
	displaceErr   error
	restoreErr    error
	proveErr      error
}

func (f *fakeServers) Start(entry config.Entry, selection config.Selection, _ tools.Report) (serve.Record, error) {
	f.started = append(f.started, entry)
	f.picked = append(f.picked, selection)
	if f.startErr != nil {
		return serve.Record{}, f.startErr
	}
	return f.record, nil
}

func (f *fakeServers) Stop(record serve.Record) (bool, error) {
	f.stopped = append(f.stopped, record.EntryID)
	return f.killedOnStop, f.stopErr
}

func (f *fakeServers) List() (serve.Listing, error) {
	if f.listErr != nil {
		return serve.Listing{}, f.listErr
	}
	return f.listing, nil
}

// Running answers off the same listing List serves: the live server with that
// entry id, if the fixture holds one.
func (f *fakeServers) Running(entryID string) (serve.Server, bool, error) {
	if f.runningErr != nil && len(f.started) > 0 {
		return serve.Server{}, false, f.runningErr
	}
	if left := f.runningOnceStarted; left != nil && len(f.started) > 0 && left.EntryID == entryID {
		return *left, true, nil
	}
	for _, server := range f.listing.Servers {
		if server.Live && server.EntryID == entryID {
			return server, true, nil
		}
	}
	return serve.Server{}, false, nil
}

func (f *fakeServers) Snapshots() (serve.StatusListing, error) {
	if f.snapshotErr != nil {
		return serve.StatusListing{}, f.snapshotErr
	}
	return f.snapshots, nil
}

func (f *fakeServers) SnapshotsOver([]serve.Server, func() (*hubcache.Cache, error)) ([]serve.Status, error) {
	return f.snapshots.Servers, nil
}

func (f *fakeServers) ServedModels(serve.Record) serve.ServedModels { return serve.ServedModels{} }

// Snapshot walks the phases a test scripted, one per observation, and repeats
// the last one forever — which is what a start that never settles looks like.
func (f *fakeServers) Snapshot(record serve.Record) (serve.Status, error) {
	if f.snapshotErr != nil {
		return serve.Status{}, f.snapshotErr
	}
	asked := f.snapshotsAsked
	f.snapshotsAsked++
	if err := f.snapshotFails[asked]; err != nil {
		return serve.Status{}, err
	}
	phase := serve.PhaseStarting
	if len(f.phases) > 0 {
		phase = f.phases[min(f.observed, len(f.phases)-1)]
	}
	f.observed++

	status := serve.Status{Record: record, Phase: phase, Health: f.health, Uptime: time.Second}
	if phase == serve.PhaseDownloading {
		status.Progress = f.progress
	}
	return status, nil
}

// ListensOn answers with the pids a test scripted, defaulting to the record's
// own pid — the host where the server cria started is the one holding its port.
func (f *fakeServers) ListensOn(record serve.Record) (bool, []int, error) {
	if f.listenersErr != nil {
		return false, nil, f.listenersErr
	}
	pids := f.listeners
	if !f.listenersSet {
		pids = []int{record.PID}
	}
	return slices.Contains(pids, record.PID), pids, nil
}

// Warm answers the way a loaded server does — the completion came back — unless
// a test scripted otherwise, and records every server it was asked to load.
//
// It judges nothing. Whether an engine's server has weights left to warm is
// cria's own gate (internal/engine, docs/specs/SERVE.md): a fake that asked the
// same question would answer with its own copy of the rule, and a start that
// stopped consulting it would still look right here.
func (f *fakeServers) Warm(record serve.Record) error {
	f.warmed = append(f.warmed, record.EntryID)
	if f.onWarm != nil {
		f.onWarm()
	}
	return f.warmErr
}

// Bench answers with the kinds and sizes a test scripted — each only when the
// spec runs its part, as serve's does — reporting whatever progress it gave
// along the way. The measurement itself is serve's: what is exercised here is
// which server the command picked, what it asked for, and how it printed the
// answer.
func (f *fakeServers) Bench(record serve.Record, spec serve.BenchSpec, report func(serve.BenchStep)) serve.BenchResult {
	f.benched = append(f.benched, record.EntryID)
	f.specs = append(f.specs, spec)
	for _, step := range f.benchSteps {
		report(step)
	}
	result := serve.BenchResult{
		Record:    record,
		StartedAt: time.Date(2026, 8, 19, 9, 30, 0, 0, time.UTC),
		Spec:      spec,
	}
	if spec.Parts != serve.BenchSweep {
		result.Tasks = f.benchTasks
	}
	if spec.Parts != serve.BenchTasks {
		result.Sizes = f.benchSizes
	}
	return result
}

// Displaced answers in a swap's vocabulary what PortUse answers in a start's,
// off the same fixture: whoever the test put on the port is the server a
// validation would displace, or the processes it would refuse over.
func (f *fakeServers) Displaced(entry config.Entry) (serve.Displacement, error) {
	f.asked = append(f.asked, entry.Port)
	if f.portErr != nil {
		return serve.Displacement{}, f.portErr
	}
	displacement := serve.Displacement{Port: entry.Port, Foreign: f.use.Holders}
	if f.use.Managed != nil {
		displacement.Holder = &f.use.Managed.Record
	}
	if f.use.Router != nil {
		displacement.Router = &f.use.Router.Record
	}
	return displacement, nil
}

// Generating answers idle unless a test scripted otherwise. What the gate reads
// off a server is serve's; what is exercised here is what the command does with
// each of the three answers.
func (f *fakeServers) Generating(serve.Record) serve.Generation {
	if f.generation.Busy == "" {
		return serve.Generation{Busy: serve.BusyIdle}
	}
	return f.generation
}

// Displace is a stop that keeps the record, so it lands in both trails: a test
// asserting that a refusal stopped nothing reads `stopped` alone, and one about
// the protocol reads the order of `displaced`.
func (f *fakeServers) Displace(holder serve.Record) (serve.Record, bool, error) {
	f.displaced = append(f.displaced, holder.EntryID)
	f.stopped = append(f.stopped, holder.EntryID)
	if f.displaceErr != nil {
		return serve.Record{}, f.killedOnDisplace, f.displaceErr
	}
	return holder, f.killedOnDisplace, nil
}

func (f *fakeServers) StillAnswers(host string, port int) bool {
	return f.stillAnswers == net.JoinHostPort(host, strconv.Itoa(port))
}

// Restore keeps the record it was handed — the whole question a test asks of it
// is which combination went back — and answers with the record the entry is
// running under again.
func (f *fakeServers) Restore(_ *config.Tree, held serve.Record, _ tools.Report) (serve.Record, error) {
	f.restored = append(f.restored, held)
	if f.restoreErr != nil {
		return serve.Record{}, f.restoreErr
	}
	if f.putBack.EntryID != "" {
		return f.putBack, nil
	}
	return held, nil
}

func (f *fakeServers) Prove(record serve.Record) error {
	f.proved = append(f.proved, record.EntryID)
	return f.proveErr
}

// The router's own half of the seam (router.go): whether this host has a record
// of one, what it says, and what an observation of it reports.
func (f *fakeServers) RouterServer() (serve.Server, bool, error) {
	if f.routerErr != nil {
		return serve.Server{}, false, f.routerErr
	}
	if !f.routerFound {
		return serve.Server{}, false, nil
	}
	return serve.Server{Record: f.routerRecord, Live: f.routerLive}, true, nil
}

func (f *fakeServers) StartRouter(tree *config.Tree, _ tools.Report) (serve.Record, serve.RouterModels, error) {
	f.routerStarts = append(f.routerStarts, tree.Router)
	if f.routerStartErr != nil {
		return serve.Record{}, serve.RouterModels{}, f.routerStartErr
	}
	return f.routerRecord, f.routerModels, nil
}

func (f *fakeServers) RouterModels(*config.Tree) (serve.RouterModels, error) {
	if f.routerModelsErr != nil {
		return serve.RouterModels{}, f.routerModelsErr
	}
	return f.routerModels, nil
}

func (f *fakeServers) RouterChildren(serve.Record) serve.RouterChildren { return f.routerChildren }

func (f *fakeServers) RouterGenerating(_ serve.Record, _ string) serve.Generation {
	return f.routerGeneration
}

func (f *fakeServers) RouterLoad(_ serve.Record, id string) error {
	f.loaded = append(f.loaded, id)
	return f.loadErr
}

func (f *fakeServers) RouterUnload(_ serve.Record, id string) error {
	f.unloaded = append(f.unloaded, id)
	return f.unloadErr
}

func (f *fakeServers) RouterSnapshot(record serve.Record) (serve.Status, error) {
	if f.snapshotErr != nil {
		return serve.Status{}, f.snapshotErr
	}
	phase := f.routerPhase
	if phase == "" {
		phase = serve.PhaseRunning
	}
	return serve.Status{Record: record, Phase: phase, Health: f.health, Uptime: time.Second}, nil
}

func (f *fakeServers) PortUse(port int) (serve.PortUse, error) {
	f.asked = append(f.asked, port)
	if f.portErr != nil {
		return serve.PortUse{}, f.portErr
	}
	return f.use, nil
}

// newTestApp builds an invocation over fakes, with the --wait windows wound down
// to milliseconds: the wait is about which phase settles it, and a real
// minutes-long budget would only make the suite slow. The start window is the
// engine's own answer on a clock 600 times faster (testStartWindow), so a test
// still sees each engine's budget, in proportion.
func newTestApp(tree *config.Tree, fake *fakeServers) (*app, *bytes.Buffer, *bytes.Buffer) {
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	return &app{
		out:              out,
		err:              errOut,
		tree:             func() (*config.Tree, error) { return tree, nil },
		tools:            func(config.Settings) tools.Report { return usableReport() },
		servers:          func() (servers, error) { return fake, nil },
		picksStore:       func() (picks.Picks, error) { return picks.Picks{}, nil },   // nothing picked yet
		routerModels:     func() (picks.Router, error) { return picks.Router{}, nil }, // an empty router store
		saveRouterModels: func(picks.Router) error { return nil },
		memory:           func() (int64, error) { return 16 << 30, nil },
		platform:         "darwin", // a Mac, whatever runs the suite
		tui:              func() error { return nil },
		interrupts:       func() (func() bool, func()) { return uninterrupted, func() {} }, // nobody hits Ctrl-C in a test unless it says so
		stateRoot:        func() (string, error) { return "", errors.New("this test gave no state root") },
		signalled:        func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) },
		executable:       func() (string, error) { return "/Users/u/.local/bin/cria", nil },
		poll:             time.Millisecond,
		startWindow:      testStartWindow,
		downloadWindow:   400 * time.Millisecond,
		progressEvery:    time.Millisecond,
		unanswered:       50 * time.Millisecond,
		jobs:             func() (backupJobs, error) { return idleJobs{}, nil },
		runJob:           func(context.Context) error { return errors.New("no backup job runs in this test") },
	}, out, errOut
}

// idleJobs is a host where no backup job ever ran: a test that needs one
// builds its own over a temp state root (backup_test.go).
type idleJobs struct{}

func (idleJobs) Start(context.Context, backup.Request) (*backup.Job, error) {
	return nil, errors.New("no backup job starts in this test")
}
func (idleJobs) Status() (backup.Status, error)     { return backup.Status{}, nil }
func (idleJobs) Stop() (backup.Status, bool, error) { return backup.Status{}, false, nil }

// testStartWindow is an engine's start window on the suite's clock: two minutes
// become 200ms, fifteen become 1.5s.
func testStartWindow(served engine.Engine) time.Duration { return served.StartWithin() / 600 }

// startWindowOf is a start window that answers the same for every engine — for a
// test about the window itself rather than whose it is.
func startWindowOf(window time.Duration) func(engine.Engine) time.Duration {
	return func(engine.Engine) time.Duration { return window }
}

// usableReport is a tool check that found both servers on a llama.cpp that can
// also run as a router, so every start gate opens.
func usableReport() tools.Report {
	return tools.Report{
		LlamaServer: tools.Tool{Name: tools.LlamaServer, Status: tools.StatusFound, Path: "/opt/homebrew/bin/llama-server", Build: 9000, Router: true},
		MLXLMServer: tools.Tool{Name: tools.MLXLMServer, Status: tools.StatusFound, Path: "/opt/homebrew/bin/mlx_lm.server"},
		VLLM:        tools.Tool{Name: tools.VLLM, Status: tools.StatusFound, Path: "/usr/local/bin/vllm"},
		Splash:      tools.Tool{Name: tools.Splash, Status: tools.StatusFound, Path: "/opt/homebrew/bin/splash"},
		HF:          tools.Tool{Name: tools.HF, Status: tools.StatusFound, Path: "/opt/homebrew/bin/hf"},
	}
}

// testTree is a loaded config tree holding one llama entry.
func testTree() *config.Tree {
	return &config.Tree{
		Root: "/home/u/.config/cria",
		Entries: []config.Entry{{
			ID:      "qwen",
			Path:    "/home/u/.config/cria/models/qwen.toml",
			Backend: config.BackendLlama,
			Repo:    "unsloth/Qwen3-30B-A3B-GGUF",
			Quant:   "UD-Q4_K_XL",
			Host:    "0.0.0.0",
			Port:    8080,
			Name:    "Qwen3 30B",
			Args:    []string{"--ctx-size", "16384"},
		}},
	}
}

// choicesEntry is an entry with one axis, for the starts that are about picks.
func choicesEntry() config.Entry {
	return config.Entry{
		ID:      "qwen-choices",
		Path:    "/home/u/.config/cria/models/qwen-choices.toml",
		Backend: config.BackendLlama,
		Repo:    "unsloth/Qwen3-30B-A3B-GGUF",
		Host:    "0.0.0.0",
		Port:    8080,
		Name:    "Qwen3 30B",
		Choices: []config.Choice{{Name: "quant", Options: []config.ChoiceOption{
			{Name: "q4", Quant: "UD-Q4_K_XL"},
			{Name: "q6", Quant: "UD-Q6_K_XL"},
		}}},
	}
}

// pickyEntry is the same entry with a second axis, for what needs more than one
// pick in view: which axis a pick lands on, and what the axes a pick does not
// name keep.
func pickyEntry() config.Entry {
	entry := choicesEntry()
	entry.Choices = append(entry.Choices, config.Choice{Name: "layout", Options: []config.ChoiceOption{
		{Name: "chat", Args: []string{"--parallel", "1"}},
		{Name: "coding", Args: []string{"--parallel", "4"}},
	}})
	return entry
}

// testRecord is what cria writes down when it launches the tree's entry.
func testRecord() serve.Record {
	return serve.Record{
		EntryID:    "qwen",
		Backend:    config.BackendLlama,
		Repo:       "unsloth/Qwen3-30B-A3B-GGUF",
		Quant:      "UD-Q4_K_XL",
		Host:       "0.0.0.0",
		Port:       8080,
		PID:        4242,
		Identity:   procs.Identity{Command: "/opt/homebrew/bin/llama-server -hf unsloth/Qwen3-30B-A3B-GGUF:UD-Q4_K_XL", StartedAt: "Tue Aug 18 14:57:30 2026"},
		Command:    []string{"/opt/homebrew/bin/llama-server", "-hf", "unsloth/Qwen3-30B-A3B-GGUF:UD-Q4_K_XL", "--host", "0.0.0.0", "--port", "8080"},
		LogPath:    "/home/u/.local/state/cria/logs/qwen-20260818-145730.log",
		LaunchedAt: time.Date(2026, 8, 18, 14, 57, 30, 0, time.UTC),
	}
}

// Routing: the whole v1 surface, and what an unroutable command line costs
// (docs/specs/CLI.md).
func TestRouting(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		want     int
		contains string
	}{
		{name: "the version is printed", args: []string{"--version"}, want: exitOK, contains: "cria 9.9.9-test"},
		{name: "docs prints the config schema", args: []string{"docs"}, want: exitOK, contains: "backend"},
		{name: "an unknown subcommand names the valid set", args: []string{"serve"}, want: exitUsage, contains: "valid subcommands are: start, stop, status, router, validate, bench, backup, remote, list, new, edit, docs, wired-limit, update"},
		{name: "start needs an entry id", args: []string{"start"}, want: exitUsage, contains: "usage: cria start <id> [choice=option ...] [--wait]"},
		{name: "start takes one entry id", args: []string{"start", "a", "b"}, want: exitUsage, contains: "one entry at a time (got a, b)"},
		{name: "start refuses a flag it does not know", args: []string{"start", "qwen", "--now"}, want: exitUsage, contains: "unknown flag --now"},
		{name: "stop takes one entry id", args: []string{"stop", "a", "b"}, want: exitUsage, contains: "one entry at a time (got a, b)"},
		{name: "validate needs an entry id", args: []string{"validate"}, want: exitUsage, contains: "usage: cria validate <id> [choice=option ...]"},
		{name: "validate takes one entry id", args: []string{"validate", "a", "b"}, want: exitUsage, contains: "one entry at a time (got a, b)"},
		{name: "validate refuses a flag it does not know", args: []string{"validate", "qwen", "--force"}, want: exitUsage, contains: "unknown flag --force"},
		{name: "stop refuses a flag it does not know", args: []string{"stop", "--all"}, want: exitUsage, contains: "unknown flag --all"},
		{name: "status takes no arguments", args: []string{"status", "qwen"}, want: exitUsage, contains: "takes no arguments (got qwen)"},
		{name: "status refuses a flag it does not know", args: []string{"status", "--yaml"}, want: exitUsage, contains: "unknown flag --yaml"},
		{name: "remote refuses a verb it does not have", args: []string{"remote", "rotate"}, want: exitUsage, contains: "usage: cria remote [token|launchd|systemd]"},
		{name: "remote launchd takes nothing", args: []string{"remote", "launchd", "8070"}, want: exitUsage, contains: "usage: cria remote [token|launchd|systemd]"},
		{name: "remote systemd takes nothing", args: []string{"remote", "systemd", "8070"}, want: exitUsage, contains: "usage: cria remote [token|launchd|systemd]"},
		{name: "new needs an entry id", args: []string{"new"}, want: exitUsage, contains: "usage: cria new <id> [--llama|--mlx|--vllm|--splash|--script]"},
		{name: "new takes one entry id", args: []string{"new", "a", "b"}, want: exitUsage, contains: "one entry at a time (got a, b)"},
		{name: "new refuses both backends at once", args: []string{"new", "a", "--llama", "--mlx"}, want: exitUsage, contains: "name different backends"},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			app, out, errOut := newTestApp(testTree(), &fakeServers{})
			code := app.run(test.args, "9.9.9-test")
			if code != test.want {
				t.Errorf("exit code %d, want %d (stderr: %s)", code, test.want, errOut)
			}
			printed := out.String() + errOut.String()
			if !strings.Contains(printed, test.contains) {
				t.Errorf("cria printed %q, want it to contain %q", printed, test.contains)
			}
		})
	}
}

// Bare `cria` is the TUI, and a TUI that could not open reports why and exits
// like any other refusal.
func TestBareInvocationOpensTheTUI(t *testing.T) {
	app, _, _ := newTestApp(testTree(), &fakeServers{})
	opened := false
	app.tui = func() error {
		opened = true
		return nil
	}
	if code := app.run(nil, "9.9.9-test"); code != exitOK {
		t.Errorf("exit code %d, want %d", code, exitOK)
	}
	if !opened {
		t.Error("bare `cria` did not open the TUI")
	}

	app, _, errOut := newTestApp(testTree(), &fakeServers{})
	app.tui = func() error { return errors.New("cannot locate the home directory") }
	if code := app.run(nil, "9.9.9-test"); code != exitFailure {
		t.Errorf("exit code %d, want %d", code, exitFailure)
	}
	if !strings.Contains(errOut.String(), "cannot locate the home directory") {
		t.Errorf("cria printed %q, want the failure the TUI met", errOut)
	}
}

// A flag may come before or after the entry id: a scripted caller should not
// have to know which order cria prefers.
func TestFlagsAreAcceptedInEitherOrder(t *testing.T) {
	for _, args := range [][]string{{"--wait", "qwen"}, {"qwen", "--wait"}} {
		fake := &fakeServers{record: testRecord(), phases: []serve.Phase{serve.PhaseRunning}}
		app, out, errOut := newTestApp(testTree(), fake)

		if code := app.start(args); code != exitOK {
			t.Fatalf("`cria start %s` exited %d (stderr: %s)", strings.Join(args, " "), code, errOut)
		}
		if !strings.Contains(out.String(), "is running") {
			t.Errorf("`cria start %s` printed %q, want the wait's verdict", strings.Join(args, " "), out)
		}
	}
}

// A subcommand that cannot reach the state directory fails naming why, rather
// than reporting an empty host.
func TestStateDirectoryFailuresAreReported(t *testing.T) {
	unreachable := func() (servers, error) { return nil, errors.New("cannot locate the home directory") }
	cases := map[string]func(*app) int{
		"start":  func(a *app) int { return a.start([]string{"qwen"}) },
		"stop":   func(a *app) int { return a.stop(nil) },
		"status": func(a *app) int { return a.status(nil) },
	}

	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			app, _, errOut := newTestApp(testTree(), &fakeServers{})
			app.servers = unreachable
			if code := run(app); code != exitFailure {
				t.Errorf("exit code %d, want %d", code, exitFailure)
			}
			if !strings.Contains(errOut.String(), "cannot locate the home directory") {
				t.Errorf("cria printed %q, want the failure it met", errOut)
			}
		})
	}
}
