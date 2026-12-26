// Package serve owns the life of a managed server: composing its command line
// from a config entry, spawning it detached, recording what was spawned, judging
// later whether it is still the process cria launched, and stopping it
// (docs/specs/SERVE.md).
//
// There is no daemon (docs/cria.md, principle 3). A start writes one state
// record and cria is free to exit; any later invocation re-attaches by reading
// those records back. Records are self-contained — stop and status never consult
// the config tree — so editing or deleting an entry never confuses the server it
// launched.
//
// Everything this package touches is injected: the state root as a path, the
// process table as a procs.Host, and — for the observation half — spawning, the
// health probe, the cache walk and the Hub. That is the whole test seam, so
// every rule here is exercised without a live server, a listening port or a
// model on disk.
//
// Observing a server is one derivation over four inputs (liveness, this
// moment's probe, cache presence, and whether this server has ever answered
// green), and the derivation is a pure function: the phases in
// docs/specs/SERVE.md are a table, not a state machine cria maintains.
//
// cria never collects a server's exit status: a detached server reparents away,
// and its log file is the crash evidence — never parsed, only shown
// (docs/cria.md, principle 6).
package serve

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/procs"
	"cria/internal/tools"
)

const (
	// recordsDir holds one JSON record per server cria started, named after the
	// entry; logsDir holds one file per launch (docs/specs/SERVE.md).
	recordsDir = "servers"
	logsDir    = "logs"
	recordExt  = ".json"
	logExt     = ".log"

	// logStamp is what distinguishes one launch's log from the last: local time,
	// second resolution, spelled so the name sorts in the order the launches
	// happened and holds nothing a filesystem objects to.
	logStamp = "20060102-150405"

	// killConfirm bounds the wait after SIGKILL. Nothing survives it except a
	// process stuck in the kernel, and that has to become an error rather than a
	// removed record for a server that is still holding its port.
	killConfirm = 2 * time.Second

	// exitPoll is how often cria asks whether a stopping process has gone. The
	// answer lives in another process's lifetime, so there is no event to wait
	// on: this is observation, bounded by the two windows above.
	exitPoll = 100 * time.Millisecond

	// identitySettle bounds how long a fresh pid is given to become the program
	// cria launched, and identityPoll is how often it is asked. A server
	// installed as a shim re-execs itself moments after the spawn — a uv-shimmed
	// mlx_lm.server goes shim python → framework Python.app within ~50-100ms —
	// and the argv in between names neither. Recording that intermediate argv
	// writes a record matching nothing, so a healthy server reads exited forever
	// and no stop can act on it. The window is generous against a busy machine;
	// the interval is short enough that a normal spawn is caught on its first or
	// second look. Bounded observation of an external process settling, not a
	// sleep around a race (CODING-RULES §6).
	identitySettle = 1500 * time.Millisecond
	identityPoll   = 50 * time.Millisecond
)

// Manager is the state directory plus the process table: everything cria needs
// to start a server, find it again in a later invocation, and stop it.
type Manager struct {
	root string     // the runtime state root; records and logs live under it
	host procs.Host // the process table: identity and signals

	// spawn is the one call that creates a process. Component tests replace it
	// to drive every rule around a launch — argv, environment, log wiring,
	// records — with no server on the host.
	spawn spawner

	// version asks the program a launch is about to spawn what it is, for the
	// record (docs/specs/TOOLS.md, The version a launch records).
	version func(program string) string

	// The three things a snapshot asks the world outside the process table: is
	// the port answering, what does the cache hold, and how big is the model
	// when it is whole.
	probe prober
	cache cacheReader
	hub   hubReader

	// The two requests cria sends a server rather than asks it: the minimal
	// completion that makes a lazily-loading backend load its weights and that
	// proves any server can answer at all (warm.go, validate.go), and the timed
	// completion one benchmark run is made of (bench.go).
	complete completer
	bench    bencher

	// Whether anything answers a connection on an address: what a start asks about a
	// port whose holder it cannot see (quietport.go).
	answers dialer

	// Whether a server is answering somebody right now — what a swap asks
	// before it stops one (validate.go).
	slots slotsReader

	// Which model ids a server lists itself (models.go).
	models modelsReader

	// What the router says about the models it holds, and the request that loads
	// or unloads one of them (routermodels.go). A router's children are its own
	// processes, so both of these ask the router rather than the host.
	children      routerChildren
	commandRouter routerCommander

	// What a Manager remembers between observations, live only as long as this
	// cria invocation and never persisted: which pid of an entry has answered
	// green — the line between "not answering yet" and "stopped answering" — what
	// the Hub said its model comes to, and which servers are this process's own
	// children (reap.go). Servers are observed side by side, so the mutex is the
	// price of the memory.
	memory   sync.Mutex
	greenPID map[string]int         // entry id → the pid whose server answered green
	totals   map[string]launchTotal // entry id → what the Hub said its launch's model comes to
	spawned  map[int]bool           // the pids this process spawned and has not collected
	awaiting map[int]bool           // the pids whose start waits for the port to go quiet (quietport.go)

	// The stop windows, held rather than read from the engines and the constants so
	// a test can drive the whole escalation without waiting out a real grace period.
	// Grace is exported for the faces' tests, which drive a real Manager too.
	Grace   func(engine.Engine) time.Duration
	confirm time.Duration
	poll    time.Duration

	// The identity-capture window, held for the same reason: a test drives a
	// whole settle without waiting one out.
	settle     time.Duration
	settlePoll time.Duration

	// How often a start asks whether the port has gone quiet, held the same way.
	quietPoll time.Duration

	// How long a minimal completion may take, how often a warm asks whether the
	// server is answering yet, and how long one benchmark run may take, held for
	// the same reason again — no test waits out a budget measured in minutes.
	completionWithin time.Duration
	warmPoll         time.Duration
	benchWithin      time.Duration
}

// New builds the manager cria uses: a state root and a process table, wired to
// the real spawner, health probe, cache walk and Hub.
func New(root string, host procs.Host) *Manager {
	return &Manager{
		root:     root,
		host:     host,
		spawn:    spawnDetached,
		version:  tools.LaunchVersion,
		probe:    newHTTPProbe(),
		cache:    readCache,
		hub:      hubTotals(),
		complete: newHTTPCompletion(),
		bench:    newHTTPBench(),
		answers:  connects,
		slots:    newHTTPSlots(),
		models:   newHTTPModels(),

		children:      newHTTPRouterChildren(),
		commandRouter: newHTTPRouterCommand(),

		greenPID: map[string]int{},
		totals:   map[string]launchTotal{},
		spawned:  map[int]bool{},
		awaiting: map[int]bool{},
		Grace:    engine.Engine.StopGrace,
		confirm:  killConfirm,
		poll:     exitPoll,

		settle:     identitySettle,
		settlePoll: identityPoll,
		quietPoll:  quietPoll,

		completionWithin: completionBudget,
		warmPoll:         warmPoll,
		benchWithin:      benchBudget,
	}
}

// Root is where cria keeps its runtime state: the same path on macOS and Linux,
// like the config tree (docs/TECH-STACK.md). New takes its root as an argument
// so tests can point it elsewhere; production callers pass this.
//
// XDG_STATE_HOME is deliberately not consulted. hubcache honours XDG_CACHE_HOME
// because that tree belongs to huggingface_hub and cria has to read exactly
// where the library writes; this tree is cria's own, and config.Root already
// spells the config tree out. Half of cria's files moving with an environment
// variable while the other half stays put is worse than neither moving.
func Root() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot locate the home directory that holds ~/.local/state/cria: %w", err)
	}
	return filepath.Join(home, ".local", "state", "cria"), nil
}

// recordsRoot is the directory holding one record per started server.
func (m *Manager) recordsRoot() string { return filepath.Join(m.root, recordsDir) }

// logsRoot is the directory holding every launch's log.
func (m *Manager) logsRoot() string { return filepath.Join(m.root, logsDir) }

// recordPath is where one entry's record lives. The file is named after the
// entry, which is what makes "an entry runs once at a time" a property of the
// filesystem rather than a rule cria has to remember (docs/specs/SERVE.md).
func (m *Manager) recordPath(entryID string) string {
	return filepath.Join(m.recordsRoot(), entryID+recordExt)
}

// recordPathOf is where one record lives, whichever of the two kinds it is: an
// entry's server is recorded under the entry, and an engine's own server —
// today the router — under its engine (router.go). A record already says which
// it is, so nothing that ends or clears one needs to be told a second time.
func (m *Manager) recordPathOf(record Record) string {
	if record.Backend == config.BackendRouter {
		return m.routerRecordPath()
	}
	return m.recordPath(record.EntryID)
}
