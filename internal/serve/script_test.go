package serve

import (
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/procs"
	"cria/internal/scripttest"
	"cria/internal/tools"
)

// scriptEntry is a script entry served by the program at path.
func scriptEntry(path string) config.Entry {
	return config.Entry{
		ID: "cluster", Path: "/home/u/.config/cria/models/cluster.toml", Backend: config.BackendScript,
		Repo: "Qwen/Qwen3-8B", Program: path, Host: "127.0.0.1", Port: 8080, Name: "cluster",
		Args: []string{"--nodes", "4"}, EngineArgs: []string{"--image", "vllm:latest"}, LogsKept: 3,
	}
}

// fakeScript is a manager over real processes, and a script entry whose script runs one
// shell body (scripttest.Write), its server out of the script's group.
func fakeScript(t *testing.T, body string) (*Manager, config.Entry) {
	t.Helper()
	path := scripttest.Write(t, scripttest.Apart, body)
	manager := New(t.TempDir(), scripttest.Unlisted{})
	manager.Grace = func(engine.Engine) time.Duration { return 2 * time.Second }
	manager.cache = (&fakeCache{cache: cacheOf(cachedRepo("Qwen/Qwen3-8B", "", 3000))}).read
	t.Cleanup(func() {
		listing, _ := manager.List()
		for _, server := range listing.Servers {
			_, _ = manager.Stop(server.Record)
		}
	})
	entry := scriptEntry(path)
	entry.Port = scripttest.FreePort(t)
	return manager, entry
}

// startScript starts one.
func startScript(t *testing.T, manager *Manager, entry config.Entry) Record {
	t.Helper()
	record, err := manager.Start(entry, nil, tools.Report{})
	if err != nil {
		t.Fatalf("starting: %v", err)
	}
	return record
}

// phaseOf is one observation's phase.
func phaseOf(t *testing.T, manager *Manager, record Record) Phase {
	t.Helper()
	status, err := manager.Snapshot(record)
	if err != nil {
		t.Fatalf("observing: %v", err)
	}
	return status.Phase
}

func TestAScriptsCommandLine(t *testing.T) {
	entry := scriptEntry("/home/me/bin/serve-cluster")
	launch, err := config.Resolve(entry, nil)
	if err != nil {
		t.Fatalf("resolving: %v", err)
	}
	command, err := ComposedCommand(entry, launch, tools.Report{}, func(string) error { return nil })
	if err != nil {
		t.Fatalf("composing: %v", err)
	}
	want := []string{"/home/me/bin/serve-cluster", "--model", "Qwen/Qwen3-8B", "--host", "127.0.0.1", "--port", "8080", "--image", "vllm:latest", "--nodes", "4"}
	if !slices.Equal(command, want) {
		t.Errorf("the command is %q, want %q", command, want)
	}
}

// What the script's pid goes on to run is the script's own business, and the pid
// being gone is not (docs/specs/SERVE.md, Liveness).
func TestAScriptThatReplacesItsCommandLineStillRuns(t *testing.T) {
	manager, entry := fakeScript(t, "serve\nexec sleep 60")
	record := startScript(t, manager, entry)

	scripttest.Eventually(t, "the script runs another command line", func() bool {
		now, found, err := manager.host.Identify(record.PID)
		return err == nil && found && strings.HasPrefix(now.Command, "sleep")
	})
	scripttest.Eventually(t, "it reads running", func() bool { return phaseOf(t, manager, record) == PhaseRunning })

	if err := syscall.Kill(record.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	scripttest.Eventually(t, "it reads exited", func() bool { return phaseOf(t, manager, record) == PhaseExited })
}

// An exited script nobody collected keeps its pid and its start time in the process
// table, which is all a script is matched on. It is gone all the same, and a stop has
// nothing to wait for.
func TestAnUncollectedScriptHasExited(t *testing.T) {
	manager, entry := fakeScript(t, "")
	manager.Grace = engine.Engine.StopGrace
	child := exec.Command("sleep", "60")
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Wait() }()
	defer func() { _ = child.Process.Kill() }()
	identity, found, err := manager.host.Identify(child.Process.Pid)
	if err != nil || !found {
		t.Fatalf("identifying the child: found=%v, %v", found, err)
	}
	record := Record{EntryID: entry.ID, Backend: entry.Backend, Repo: entry.Repo, Host: entry.Host, Port: entry.Port,
		PID: child.Process.Pid, Identity: identity, Command: []string{"sleep", "60"}, LaunchedAt: time.Now()}
	if live, err := manager.Live(record); err != nil || !live {
		t.Fatalf("the child reads live=%v (%v), want it running", live, err)
	}

	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	scripttest.Eventually(t, "the child is defunct", func() bool {
		_, state := psState(t, child.Process.Pid)
		return strings.HasPrefix(state, "Z")
	})
	if phase := phaseOf(t, manager, record); phase != PhaseExited {
		t.Errorf("an uncollected script reads %s, want exited", phase)
	}
	began := time.Now()
	if killed, err := manager.Stop(record); err != nil || killed {
		t.Errorf("the stop answered killed=%v, %v", killed, err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the stop took %s, want no wait", took)
	}
}

// A stop asks the script to end what it started and gives it the engine's grace; one
// that will not is killed, and what it started may outlive it.
func TestAStopGivesAScriptItsGrace(t *testing.T) {
	t.Run("it exits inside it", func(t *testing.T) {
		manager, entry := fakeScript(t, "serve\ntrap 'sleep 0.3; kill $server; exit' TERM\nwait")
		manager.Grace = func(engine.Engine) time.Duration { return 15 * time.Second }
		record := startScript(t, manager, entry)
		scripttest.Eventually(t, "it serves", func() bool { return scripttest.AnsweredBy(entry.Port) != "" })

		killed, err := manager.Stop(record)

		if err != nil || killed || KilledNote(record, killed) != "" {
			t.Errorf("the stop answered killed=%v, %v and %q, want a clean stop", killed, err, KilledNote(record, killed))
		}
		if names := records(t, manager); len(names) != 0 {
			t.Errorf("the stop left the records %v", names)
		}
		scripttest.Eventually(t, "the server it started is gone", func() bool { return scripttest.AnsweredBy(entry.Port) == "" })
	})
	t.Run("it ignores SIGTERM", func(t *testing.T) {
		manager, entry := fakeScript(t, "trap '' TERM\necho 'ready '\nlinger")
		record := startScript(t, manager, entry)
		waitForLog(t, record.LogPath, "ready")

		began := time.Now()
		killed, err := manager.Stop(record)

		if err != nil || !killed || !strings.Contains(KilledNote(record, killed), "may still be running") {
			t.Errorf("the stop answered killed=%v, %v and %q, want the kill and its warning", killed, err, KilledNote(record, killed))
		}
		if took := time.Since(began); took < 2*time.Second {
			t.Errorf("the script was killed after %s, inside its grace", took)
		}
		if names := records(t, manager); len(names) != 0 {
			t.Errorf("the stop left the records %v", names)
		}
	})
}

func TestTheStopGraceIsTheEngines(t *testing.T) {
	manager := New(t.TempDir(), &fakeHost{})
	for _, served := range engine.All() {
		if got := manager.Grace(served); got != served.StopGrace() {
			t.Errorf("a %s stop waits %s, want the engine's %s", served.ID(), got, served.StopGrace())
		}
	}
}

// frees is a script that takes the old server down, leaves the port quiet for the second
// its contract asks and serves.
const frees = `trap 'kill $server; exit' TERM
sleep 0.3
kill $(cat "$0.old")
sleep 1
serve
wait`

// A start over a port an earlier run still answers on returns once the port has gone
// quiet, so no answer after it is the old server's. Meanwhile the entry is starting,
// and what the old server lists is not its models.
func TestAStartWaitsForTheOldServerToGo(t *testing.T) {
	manager, entry := fakeScript(t, frees)
	manager.Grace = func(engine.Engine) time.Duration { return 20 * time.Second }
	old := scripttest.OldServer(t, entry)

	type outcome struct {
		record Record
		err    error
	}
	started := make(chan outcome, 1)
	go func() {
		record, err := manager.Start(entry, nil, tools.Report{})
		started <- outcome{record, err}
	}()

	// What the cria making the start says of it for as long as the old server answers.
	var seen int
	for {
		select {
		case ended := <-started:
			if ended.err != nil {
				t.Fatalf("starting: %v", ended.err)
			}
			if scripttest.AnsweredBy(entry.Port) == old {
				t.Error("the start returned while the old server answered")
			}
			if seen == 0 {
				t.Error("the entry was never seen during its start")
			}
			scripttest.Eventually(t, "the new server is running", func() bool { return phaseOf(t, manager, ended.record) == PhaseRunning })
			if answered := scripttest.AnsweredBy(entry.Port); answered == old || answered == "" {
				t.Errorf("the running server is %q, want the new one", answered)
			}
			return
		default:
		}
		listing, err := manager.Snapshots()
		if err != nil {
			t.Errorf("observing: %v", err)
		}
		for _, server := range listing.Servers {
			seen++
			if server.Phase == PhaseRunning && scripttest.AnsweredBy(entry.Port) == old {
				t.Error("the entry reads running, from the old server")
			}
			if slices.Contains(manager.ServedModels(server.Record).IDs, old) {
				t.Error("the old server's models were listed as the new one's")
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// While its start waits for the port, an entry is starting whatever answers there,
// and nothing is asked of it.
func TestAWaitingStartIsStartingAndIsNotProbed(t *testing.T) {
	o := newObserved(t)
	o.probe.health = serving()
	record := o.start(t, llamaEntry(), 4242)
	done := o.manager.await(record.PID)

	if phase := phaseOf(t, o.manager, record); phase != PhaseStarting || len(o.probe.asked) != 0 {
		t.Errorf("a waiting start reads %s after probing %v, want starting, unprobed", phase, o.probe.asked)
	}
	done()
	if phase := phaseOf(t, o.manager, record); phase != PhaseRunning {
		t.Errorf("once the wait is over it reads %s, want running", phase)
	}
}

// A port still answering at the end of the grace is held by something the script did
// not remove: the script is ended, and the refusal says why and where its log is.
func TestAStartIsRefusedOverAPortThatNeverGoesQuiet(t *testing.T) {
	for _, test := range []struct {
		name, body string
		grace      time.Duration // how long the port is given, and then the script
		leaves     bool
	}{
		{"the script ends when asked", "trap 'exit' TERM\nlinger", 5 * time.Second, false},
		{"the script has to be killed", "trap '' TERM\nlinger", time.Second, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager, entry := fakeScript(t, test.body)
			manager.Grace = func(engine.Engine) time.Duration { return test.grace }
			old := scripttest.OldServer(t, entry)

			_, err := manager.Start(entry, nil, tools.Report{})

			var refused *StartRefusal
			if !errors.As(err, &refused) || refused.Unseen == nil || len(refused.Use.Holders) != 0 {
				t.Fatalf("the start answered %v, want a refusal over a holder nobody can name", err)
			}
			for _, want := range []string{fmt.Sprintf("port %d", entry.Port), "cannot see", refused.Unseen.Script.LogPath} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal says %q, want %q in it", err, want)
				}
			}
			if warned := strings.Contains(err.Error(), "may still be running"); warned != test.leaves {
				t.Errorf("the refusal says %q, want a word on what the script left: %v", err, test.leaves)
			}
			if names := records(t, manager); len(names) != 0 {
				t.Errorf("the refused start left the records %v", names)
			}
			if _, err := os.Stat(refused.Unseen.Script.LogPath); err != nil {
				t.Errorf("the script's log is gone: %v", err)
			}
			if answered := scripttest.AnsweredBy(entry.Port); answered != old {
				t.Errorf("the port is answered by %q, want what held it untouched", answered)
			}
		})
	}
}

// A script whose server takes the port over with no gap leaves cria nothing to tell it
// from the old one by: the start is refused, and says what the contract asks.
func TestAStartIsRefusedWhenTheScriptServesAtOnce(t *testing.T) {
	manager, entry := fakeScript(t, `trap 'kill $server; exit' TERM
serve
sleep 1
kill $(cat "$0.old")
wait`)
	manager.Grace = func(engine.Engine) time.Duration { return 4 * time.Second }
	old := scripttest.OldServer(t, entry)

	started := make(chan error, 1)
	go func() {
		_, err := manager.Start(entry, nil, tools.Report{})
		started <- err
	}()
	scripttest.Eventually(t, "the new server answers", func() bool {
		answered := scripttest.AnsweredBy(entry.Port)
		return answered != "" && answered != old
	})
	err := <-started

	var refused *StartRefusal
	if !errors.As(err, &refused) || refused.Unseen == nil {
		t.Fatalf("the start answered %v, want a refusal", err)
	}
	if !strings.Contains(err.Error(), "without leaving it quiet for the second its contract asks") {
		t.Errorf("the refusal says %q, want the second the contract asks", err)
	}
	scripttest.Eventually(t, "the refused script's server is gone", func() bool { return scripttest.AnsweredBy(entry.Port) == "" })
}

// A script that exits while its start waits has crashed like any other: the start
// stops waiting, and the record it leaves reads exited.
func TestAScriptThatExitsDuringTheWaitReadsExited(t *testing.T) {
	manager, entry := fakeScript(t, "sleep 0.2; exit 3")
	manager.Grace = func(engine.Engine) time.Duration { return 30 * time.Second }
	scripttest.OldServer(t, entry)

	began := time.Now()
	record := startScript(t, manager, entry)
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the start waited %s for a script that was gone", took)
	}
	if phase := phaseOf(t, manager, record); phase != PhaseExited {
		t.Errorf("the entry reads %s, want exited", phase)
	}
}

// ... and one that was to be put back that way was not.
func TestARestoreWhoseScriptExitsDuringTheWaitFailed(t *testing.T) {
	manager, entry := fakeScript(t, "sleep 0.2; exit 3")
	manager.Grace = func(engine.Engine) time.Duration { return 30 * time.Second }
	scripttest.OldServer(t, entry)
	held := Record{EntryID: entry.ID, Backend: entry.Backend, Repo: entry.Repo, Host: entry.Host, Port: entry.Port}

	record, err := manager.Restore(&config.Tree{Entries: []config.Entry{entry}}, held, tools.Report{})

	if err == nil || !strings.Contains(err.Error(), "cannot put cluster back") || !strings.Contains(err.Error(), "exited during the start") {
		t.Errorf("the restore answered %+v, %v, want its script's exit", record, err)
	}
}

// Only a definite answer takes a restore back: a `ps` that fails once is asked again,
// and one that never answers leaves the start as it was.
func TestARestoreOutlastsAProcessTableThatFails(t *testing.T) {
	for name, failures := range map[string]int{"once": 1, "for good": math.MaxInt} {
		t.Run(name, func(t *testing.T) {
			host := &fakeHost{}
			failing := &failingHost{fakeHost: host, answers: 1, failures: failures} // the start's own look answers
			manager := newManager(t, host)
			manager.host = failing
			manager.answers = func(string) portState { return portQuiet }
			path := filepath.Join(t.TempDir(), "serve-cluster")
			program(t, path, "exit")
			entry := scriptEntry(path)
			host.alive = map[int]procs.Identity{4242: identityOf(path)}
			manager.spawn = (&fakeSpawner{pid: 4242}).launch
			held := Record{EntryID: entry.ID, Backend: entry.Backend, Repo: entry.Repo, Host: entry.Host, Port: entry.Port}

			record, err := manager.Restore(&config.Tree{Entries: []config.Entry{entry}}, held, tools.Report{})

			if err != nil || record.PID != 4242 {
				t.Errorf("the restore answered %+v, %v, want the script it started", record, err)
			}
			if failing.failed == 0 {
				t.Error("the restore never asked about the script it started")
			}
		})
	}
}

// failingHost is a process table whose identity question answers a few times, then fails
// a few times, then answers again.
type failingHost struct {
	*fakeHost
	answers, failures, failed int
}

func (h *failingHost) Identify(pid int) (procs.Identity, bool, error) {
	if h.answers > 0 {
		h.answers--
	} else if h.failed < h.failures {
		h.failed++
		return procs.Identity{}, false, errors.New("ps did not answer")
	}
	return h.fakeHost.Identify(pid)
}

// Only a script's start asks whether its port answers, and a quiet one is asked once.
func TestAStartOverAQuietPortWaitsForNothing(t *testing.T) {
	for backend, want := range map[config.Backend]int{config.BackendScript: 1, config.BackendLlama: 0} {
		host := &fakeHost{}
		manager := newManager(t, host)
		var asked []string
		manager.answers = func(address string) portState {
			asked = append(asked, address)
			return portQuiet
		}
		entry := llamaEntry()
		if backend == config.BackendScript {
			path := filepath.Join(t.TempDir(), "serve-cluster")
			program(t, path, "exit")
			entry = scriptEntry(path)
		}
		startOne(t, manager, host, entry, 4242)
		if len(asked) != want {
			t.Errorf("a %s start asked %v, want %d question(s)", backend, asked, want)
		}
		if want == 1 && len(asked) == 1 && asked[0] != "127.0.0.1:8080" {
			t.Errorf("the port was asked at %s, want the health probe's address", asked[0])
		}
	}
}

// A slow `ps` hides nothing of the port: the looks at it go on while the question
// about the script hangs. The wait ends with that question, never before it.
func TestTheWaitLooksAtThePortWhilePSHangs(t *testing.T) {
	hung, quiet := make(chan struct{}), make(chan struct{})
	manager := New(t.TempDir(), hangingHost{&fakeHost{}, hung})
	manager.Grace = func(engine.Engine) time.Duration { return time.Minute }
	looks := 0
	manager.answers = func(string) portState {
		if looks++; looks == 20 {
			close(quiet)
			return portQuiet
		}
		return portAnswers
	}

	waited := make(chan error, 1)
	go func() {
		waited <- manager.awaitQuiet(Record{EntryID: "cluster", Backend: config.BackendScript, PID: 4242}, engineOf(t, config.BackendScript))
	}()
	select {
	case <-quiet:
	case <-time.After(10 * time.Second):
		t.Fatal("the looks at the port hang with the question about the script")
	}
	select {
	case <-waited:
		t.Error("the wait ended with its question about the script still in flight")
	case <-time.After(100 * time.Millisecond):
	}
	close(hung)
	select {
	case err := <-waited:
		if err != nil || looks != 20 {
			t.Errorf("the wait ended with %v after %d looks, want the first quiet one to end it", err, looks)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the wait never ended")
	}
}

// hangingHost is a process table whose identity question answers only once hung closes.
type hangingHost struct {
	*fakeHost
	hung chan struct{}
}

func (h hangingHost) Identify(int) (procs.Identity, bool, error) {
	<-h.hung
	return procs.Identity{}, false, errors.New("ps hung")
}

// Before the spawn, a port cria cannot ask holds nothing up: the script is left to
// fail on its own address. During the wait it is no sign the old server went.
func TestAPortThatCannotBeAskedIsNeitherAnswerNorQuiet(t *testing.T) {
	for _, test := range []struct {
		name  string
		says  []portState // one answer per look; the last repeats
		looks int         // how many looks the start takes
	}{
		{"before the spawn", []portState{portUnknown}, 1},
		{"during the wait", []portState{portAnswers, portAnswers, portUnknown, portAnswers, portQuiet}, 5},
	} {
		t.Run(test.name, func(t *testing.T) {
			host := &fakeHost{}
			manager := newManager(t, host)
			manager.Grace = func(engine.Engine) time.Duration { return 10 * time.Second }
			looks := 0
			manager.answers = func(string) portState {
				looks++
				return test.says[min(looks, len(test.says))-1]
			}
			path := filepath.Join(t.TempDir(), "serve-cluster")
			program(t, path, "exit")

			startOne(t, manager, host, scriptEntry(path), 4242)

			if looks != test.looks {
				t.Errorf("the start looked at the port %d times, want %d", looks, test.looks)
			}
			if len(host.sent) != 0 {
				t.Errorf("the script was sent %v, want it left alone", host.sent)
			}
		})
	}
}

// A wait that ends without one more word on the port goes by the last there was: it
// answered, and what answered may still be there.
func TestAPortLastSeenAnsweringHasNotGoneQuiet(t *testing.T) {
	host := &fakeHost{dieOnTerm: true}
	manager := newManager(t, host)
	looks := 0
	manager.answers = func(string) portState {
		if looks++; looks < 3 {
			return portAnswers
		}
		return portUnknown
	}
	path := filepath.Join(t.TempDir(), "serve-cluster")
	program(t, path, "exit")
	host.alive = map[int]procs.Identity{4242: identityOf(path)}
	manager.spawn = (&fakeSpawner{pid: 4242}).launch

	_, err := manager.Start(scriptEntry(path), nil, tools.Report{})

	var refused *StartRefusal
	if !errors.As(err, &refused) || refused.Unseen == nil || LeftByStart(err) {
		t.Errorf("the start answered %v, want a refusal over the port, its script ended by SIGTERM", err)
	}
}

// What is asked after a kill goes by the last known answer too.
func TestStillAnswersGoesByTheLastKnownAnswer(t *testing.T) {
	for _, test := range []struct {
		name string
		says []portState // one answer per look; the last repeats
		want bool
	}{
		{"it answers to the end", []portState{portAnswers}, true},
		{"it cannot be asked again", []portState{portAnswers, portUnknown}, true},
		{"it goes quiet", []portState{portAnswers, portUnknown, portQuiet}, false},
		{"it can never be asked", []portState{portUnknown}, false},
	} {
		manager := newManager(t, &fakeHost{})
		looks := 0
		manager.answers = func(string) portState {
			looks++
			return test.says[min(looks, len(test.says))-1]
		}
		if got := manager.StillAnswers("127.0.0.1", 8080); got != test.want {
			t.Errorf("%s: it reads still answering=%v, want %v", test.name, got, test.want)
		}
	}
}

func TestWhatADialSaysOfAPort(t *testing.T) {
	dial := func(err error) error { return &net.OpError{Op: "dial", Net: "tcp", Err: err} }
	for _, test := range []struct {
		name string
		err  error
		want portState
	}{
		{"accepted", nil, portAnswers},
		{"timed out", dial(os.ErrDeadlineExceeded), portAnswers},
		{"the system's own timeout", dial(os.NewSyscallError("connect", syscall.ETIMEDOUT)), portAnswers},
		{"refused", dial(os.NewSyscallError("connect", syscall.ECONNREFUSED)), portQuiet},
		{"no such host", dial(&net.DNSError{Err: "no such host", IsNotFound: true}), portUnknown},
		{"a lookup that timed out", dial(&net.DNSError{Err: "i/o timeout", IsTimeout: true}), portUnknown},
		{"no route", dial(os.NewSyscallError("connect", syscall.EHOSTUNREACH)), portUnknown},
	} {
		if got := stateOf(test.err); got != test.want {
			t.Errorf("%s: the port reads %d, want %d", test.name, got, test.want)
		}
	}
}

// The real dialer, over a port that listens and then does not.
func TestConnectsAsksTheRealPort(t *testing.T) {
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := socket.Addr().String()
	if state := connects(address); state != portAnswers {
		t.Errorf("a port that accepts connections reads %d, want it answering", state)
	}
	socket.Close()
	if state := connects(address); state != portQuiet {
		t.Errorf("a port nothing listens on reads %d, want it quiet", state)
	}
}

// A script nothing ends keeps its record, and the error still says what the kill may
// have left running.
func TestAScriptThatCannotBeEndedIsReportedWithWhatItMayLeave(t *testing.T) {
	host := &fakeHost{}
	manager := newManager(t, host)
	manager.answers = func(string) portState { return portAnswers }
	path := filepath.Join(t.TempDir(), "serve-cluster")
	program(t, path, "exit")
	entry := scriptEntry(path)
	host.alive = map[int]procs.Identity{4242: identityOf(path)}
	manager.spawn = (&fakeSpawner{pid: 4242}).launch

	_, err := manager.Start(entry, nil, tools.Report{})

	if err == nil {
		t.Fatal("the start over a port that never went quiet succeeded")
	}
	if !LeftByStart(err) {
		t.Error("the kill is lost on the way out of the start")
	}
	for _, want := range []string{"port 8080", "could not be ended", "pid 4242", "may still be running"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error says %q, want %q in it", err, want)
		}
	}
	if names := records(t, manager); !slices.Equal(names, []string{"cluster.json"}) {
		t.Errorf("the start left the records %v, want the one of the script still running", names)
	}
}

// Once a killed script's own processes are gone, whether its port still answers says
// whether what it started outlived it.
func TestWhatOutlivesAKilledScriptStillAnswers(t *testing.T) {
	manager, entry := fakeScript(t, "serve\nlinger")
	manager.confirm = 500 * time.Millisecond
	record := startScript(t, manager, entry)
	scripttest.Eventually(t, "it serves", func() bool { return scripttest.AnsweredBy(entry.Port) != "" })

	if killed, err := manager.Kill(record); err != nil || !killed {
		t.Fatalf("the kill answered killed=%v, %v", killed, err)
	}
	if !manager.StillAnswers(entry.Host, entry.Port) {
		t.Error("the port reads quiet, though the server outlived its script")
	}
	scripttest.KillServers(t, entry.Program)
	manager.confirm = 10 * time.Second
	if manager.StillAnswers(entry.Host, entry.Port) {
		t.Error("the port reads as answering once nothing is there")
	}
}
