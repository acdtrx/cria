package serve

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/procs"
	"cria/internal/tools"
)

// The documented endpoints a stand-in server has to answer on, spelled out
// rather than read back from the engines (internal/engine): what reaches the
// wire is what a real llama-server or mlx_lm.server has to answer
// (docs/specs/SERVE.md), so a test that composed them from the same knowledge it
// is checking would agree with any drift.
const (
	mlxHealthPath = "/v1/models" // mlx_lm.server's model listing, its documented proof of life
	slotsPath     = "/slots"     // llama-server's per-slot endpoint
)

// engineOf is the engine one backend is served by, for the tests that ask a
// seam a question about a specific one.
func engineOf(t *testing.T, backend config.Backend) engine.Engine {
	t.Helper()
	served, err := engine.For(backend)
	if err != nil {
		t.Fatalf("looking up the engine of %s: %v", backend, err)
	}
	return served
}

// fakeHost is the process table a component test drives: which pids exist, what
// each of them is running, and every signal cria asked it to deliver, in order.
// It is the whole seam between this package and the host — liveness, the stop
// escalation and the once-at-a-time rule are all exercised through it with no
// process on the machine.
//
// Its answers may be asked for side by side, as a listing's observations ask, so
// what it counts is held under a lock.
type fakeHost struct {
	asking     sync.Mutex
	alive      map[int]procs.Identity
	costs      map[int]procs.Stats // what each pid costs, for the pids a test gave one
	dirs       map[int]string      // where each pid runs, for the pids a test placed one
	listening  map[int][]int       // port → the pids holding it
	statsAsked []int               // the pids Stats was called for, in order
	sent       []string            // "TERM group 42", "KILL group 42", "KILL 42", in the order they were sent
	groupGone  bool                // a group signal finds no process left (ESRCH), as when the server exits just before it
	dieOnTerm  bool                // the process exits when it is asked to
	dieOnKill  bool                // ... and when it is killed
	failWith   error               // Identify answers with this instead of the table

	// What a pid looks like before it settles, and for how many looks: the shape
	// a shimmed server has on the host for the first tens of milliseconds after
	// its spawn, when its argv names neither the shim nor the program.
	interim     map[int]procs.Identity
	settleAfter map[int]int
	identifies  map[int]int // how many times Identify was asked about each pid
}

func (h *fakeHost) Identify(pid int) (procs.Identity, bool, error) {
	if h.failWith != nil {
		return procs.Identity{}, false, h.failWith
	}
	h.asking.Lock()
	defer h.asking.Unlock()
	if h.identifies == nil {
		h.identifies = map[int]int{}
	}
	h.identifies[pid]++
	if interim, scripted := h.interim[pid]; scripted && h.identifies[pid] <= h.settleAfter[pid] {
		return interim, true, nil
	}
	identity, found := h.alive[pid]
	return identity, found, nil
}

// The group signals and the pid signal are recorded apart — "TERM group 42"
// against "KILL 42" — so a test pins which one each stop or kill reaches for:
// the group of a server cria spawned, the lone pid of a foreign holder.
func (h *fakeHost) TerminateGroup(pgid int) error {
	h.sent = append(h.sent, fmt.Sprintf("TERM group %d", pgid))
	if h.groupGone {
		delete(h.alive, pgid)
		return fmt.Errorf("sending SIGTERM to process group %d: %w", pgid, syscall.ESRCH)
	}
	if h.dieOnTerm {
		delete(h.alive, pgid)
	}
	return nil
}

func (h *fakeHost) KillGroup(pgid int) error {
	h.sent = append(h.sent, fmt.Sprintf("KILL group %d", pgid))
	if h.groupGone {
		delete(h.alive, pgid)
		return fmt.Errorf("sending SIGKILL to process group %d: %w", pgid, syscall.ESRCH)
	}
	if h.dieOnKill {
		delete(h.alive, pgid)
	}
	return nil
}

func (h *fakeHost) Kill(pid int) error {
	h.sent = append(h.sent, fmt.Sprintf("KILL %d", pid))
	if h.dieOnKill {
		delete(h.alive, pid)
	}
	return nil
}

// Stats answers for the pids a test gave a cost, and reports every pid it was
// asked about — an observation that asks the process table about a server that
// has exited is a bug this catches.
func (h *fakeHost) Stats(pid int) (procs.Stats, bool, error) {
	h.asking.Lock()
	defer h.asking.Unlock()
	h.statsAsked = append(h.statsAsked, pid)
	stats, found := h.costs[pid]
	return stats, found, nil
}

// WorkingDir and Listeners are what port attribution asks: where a foreign
// holder runs, and which pids hold a port at all.
func (h *fakeHost) WorkingDir(pid int) (string, bool, error) {
	dir, found := h.dirs[pid]
	return dir, found, nil
}

func (h *fakeHost) Listeners(port int) ([]int, error) { return h.listening[port], nil }

// The foreign-server scan is the TUI's, not serve's: this answer panics rather
// than reporting zero, so a later step that starts asking for it fails here
// instead of quietly reading an empty answer as the truth.
func (h *fakeHost) Servers() ([]procs.Process, error) { panic("serve does not scan for servers") }

// fakeSpawner stands in for the one call that creates a process. It records what
// it was asked to launch — argv, environment, and the log file the output would
// have gone to — and hands back a pid of the test's choosing.
type fakeSpawner struct {
	pid      int
	output   string // written to the launch's log, standing in for what a server prints
	failWith error
	launches []launch
}

func (s *fakeSpawner) launch(l launch) (int, error) {
	s.launches = append(s.launches, l)
	if s.failWith != nil {
		return 0, s.failWith
	}
	if s.output != "" {
		if _, err := l.Log.WriteString(s.output); err != nil {
			return 0, err
		}
	}
	return s.pid, nil
}

// last is the launch the test just triggered.
func (s *fakeSpawner) last() launch { return s.launches[len(s.launches)-1] }

// newManager builds a manager over a fresh state root with the stop windows
// wound down: the escalation is about ordering, and a real ten-second grace
// would only make the suite slow.
func newManager(t *testing.T, host procs.Host) *Manager {
	t.Helper()
	manager := New(t.TempDir(), host)
	// The programs these tests name may be installed on the machine running them,
	// and no test runs a real one.
	manager.version = func(string) string { return "" }
	manager.grace = func(engine.Engine) time.Duration { return 50 * time.Millisecond }
	manager.confirm = 50 * time.Millisecond
	manager.poll = time.Millisecond
	manager.settle = 50 * time.Millisecond
	manager.settlePoll = time.Millisecond
	manager.warmPoll = time.Millisecond
	manager.quietPoll = time.Millisecond
	return manager
}

// identityOf is what the process table would say about a process running this
// command line.
func identityOf(command string) procs.Identity {
	return procs.Identity{Command: command, StartedAt: "Tue Aug 18 14:57:30 2026"}
}

// usableReport is a tool check that found both servers, so the start gate opens.
func usableReport() tools.Report {
	return tools.Report{
		LlamaServer: tools.Tool{Name: tools.LlamaServer, Status: tools.StatusFound, Path: "/opt/homebrew/bin/llama-server", Build: 9000},
		MLXLMServer: tools.Tool{Name: tools.MLXLMServer, Status: tools.StatusFound, Path: "/opt/homebrew/bin/mlx_lm.server"},
		VLLM:        tools.Tool{Name: tools.VLLM, Status: tools.StatusFound, Path: "/usr/local/bin/vllm"},
		Splash:      tools.Tool{Name: tools.Splash, Status: tools.StatusFound, Path: "/opt/homebrew/bin/splash"},
		HF:          tools.Tool{Name: tools.HF, Status: tools.StatusFound, Path: "/opt/homebrew/bin/hf"},
	}
}

// llamaEntry is a resolved llama entry, the way config.Load hands one over.
func llamaEntry() config.Entry {
	return config.Entry{
		ID:       "qwen",
		Path:     "/home/u/.config/cria/models/qwen.toml",
		Backend:  config.BackendLlama,
		Repo:     "unsloth/Qwen3-30B-A3B-GGUF",
		Quant:    "UD-Q4_K_XL",
		Host:     "0.0.0.0",
		Port:     8080,
		Name:     "Qwen3 30B",
		Args:     []string{"--ctx-size", "16384"},
		LogsKept: 3,
	}
}

// choicesEntry is a llama entry with two axes: one that replaces the quant and
// one that only adds args, so composition order and the effective model are both
// visible in what it launches.
func choicesEntry() config.Entry {
	entry := llamaEntry()
	entry.ID = "qwen-choices"
	entry.Choices = []config.Choice{
		{Name: "quant", Options: []config.ChoiceOption{
			{Name: "q4", Quant: "UD-Q4_K_XL"},
			{Name: "q6", Quant: "UD-Q6_K_XL", Args: []string{"--n-cpu-moe", "12"}},
		}},
		{Name: "context", Options: []config.ChoiceOption{
			{Name: "short", Args: []string{"--cache-type-k", "q8_0"}},
			{Name: "long", Args: []string{"--cache-type-k", "f16"}},
		}},
	}
	return entry
}

// startOne starts an entry under its config defaults — the picks every start made
// nothing else — through a fake spawner that reports pid.
func startOne(t *testing.T, manager *Manager, host *fakeHost, entry config.Entry, pid int) (Record, *fakeSpawner) {
	t.Helper()
	return startPicked(t, manager, host, entry, config.DefaultSelection(entry), pid)
}

// startPicked starts an entry under one selection and leaves the process table
// holding the pid it reports. It returns the record and the spawner, which is
// what the tests inspect.
func startPicked(t *testing.T, manager *Manager, host *fakeHost, entry config.Entry, selection config.Selection, pid int) (Record, *fakeSpawner) {
	t.Helper()
	spawner := &fakeSpawner{pid: pid}
	manager.spawn = spawner.launch
	if host.alive == nil {
		host.alive = map[int]procs.Identity{}
	}
	host.alive[pid] = identityOf(strings.Join(composedFor(t, entry, selection), " "))

	record, err := manager.Start(entry, selection, usableReport())
	if err != nil {
		t.Fatalf("starting %s: %v", entry.ID, err)
	}
	return record, spawner
}

// composedFor is the argv one entry is launched with under one selection — what
// a test compares a spawn against, composed the way Start composes it.
func composedFor(t *testing.T, entry config.Entry, selection config.Selection) []string {
	t.Helper()
	launch, err := config.Resolve(entry, selection)
	if err != nil {
		t.Fatalf("resolving the picks of %s: %v", entry.ID, err)
	}
	command, err := ComposedCommand(entry, launch, usableReport(), tools.Runnable)
	if err != nil {
		t.Fatalf("composing the command of %s: %v", entry.ID, err)
	}
	return command
}

// records lists the record files under a manager's state root.
func records(t *testing.T, manager *Manager) []string {
	t.Helper()
	entries, err := os.ReadDir(manager.recordsRoot())
	if err != nil {
		t.Fatalf("reading %s: %v", manager.recordsRoot(), err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// logs lists the log files under a manager's state root.
func logs(t *testing.T, manager *Manager) []string {
	t.Helper()
	entries, err := os.ReadDir(manager.logsRoot())
	if err != nil {
		t.Fatalf("reading %s: %v", manager.logsRoot(), err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}
