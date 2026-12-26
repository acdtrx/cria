package serve

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/procs"
	"cria/internal/tools"
)

// serverRole makes a copy of this binary the server a fake script starts: it answers
// /v1/models with its pid on the --host and --port it is given. "apart" puts it in a
// session of its own.
const serverRole = "CRIA_SERVE_SERVER"

func runServer() {
	time.AfterFunc(sleeperLifetime, func() { os.Exit(0) })
	flags := map[string]string{}
	for i := 1; i+1 < len(os.Args); i++ {
		flags[os.Args[i]] = os.Args[i+1]
	}
	if os.Getenv(serverRole) == "apart" {
		_, _ = syscall.Setsid() // out of the script's group, as a container's server is
	}
	http.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"data": [{"id": "%d"}]}`, os.Getpid())
	})
	fmt.Fprintln(os.Stderr, http.ListenAndServe(net.JoinHostPort(flags["--host"], flags["--port"]), nil))
	os.Exit(1)
}

// scriptEntry is a script entry served by the program at path.
func scriptEntry(path string) config.Entry {
	return config.Entry{
		ID: "cluster", Path: "/home/u/.config/cria/models/cluster.toml", Backend: config.BackendScript,
		Repo: "Qwen/Qwen3-8B", Program: path, Host: "127.0.0.1", Port: 8080, Name: "cluster",
		Args: []string{"--nodes", "4"}, EngineArgs: []string{"--image", "vllm:latest"}, LogsKept: 3,
	}
}

// unlisted is this host's process table with nobody holding a port: what `lsof` run
// by the user says of a container's server.
type unlisted struct{ procs.System }

func (unlisted) Listeners(int) ([]int, error) { return nil, nil }

// fakeScript is a manager over real processes, and a script entry whose script runs
// one shell body. In the body, `serve` starts a server and leaves its pid in $server,
// and `linger` stays without one.
func fakeScript(t *testing.T, body string) (*Manager, config.Entry) {
	t.Helper()
	if testing.Short() {
		t.Skip("starts real processes")
	}
	path := filepath.Join(t.TempDir(), "serve-cluster")
	program(t, path, fmt.Sprintf(`if [ "$1" = --version ]; then echo "fake 1.0"; exit; fi
args="$*"
serve() { %s=apart '%s' $args & server=$!; echo $server >> "$0.servers"; }
linger() { for _ in $(seq 600); do sleep 0.1; done; }
%s`, serverRole, testBinary(t), body))
	manager := New(t.TempDir(), unlisted{})
	manager.grace = func(engine.Engine) time.Duration { return 2 * time.Second }
	manager.cache = (&fakeCache{cache: cacheOf(cachedRepo("Qwen/Qwen3-8B", "", 3000))}).read
	// Whatever the test came to, neither the script nor its server outlives it.
	t.Cleanup(func() {
		defer killServers(t, path)
		listing, _ := manager.List()
		for _, server := range listing.Servers {
			_, _ = manager.Stop(server.Record)
		}
	})
	entry := scriptEntry(path)
	entry.Port = freePort(t)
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

// oldServer is a server an earlier run left on a port, already answering. The entry's
// script reads its pid from $0.old.
func oldServer(t *testing.T, entry config.Entry) (pid string) {
	t.Helper()
	old := exec.Command(testBinary(t), "--host", entry.Host, "--port", strconv.Itoa(entry.Port))
	old.Env = append(os.Environ(), serverRole+"=here")
	if err := old.Start(); err != nil {
		t.Fatalf("starting the old server: %v", err)
	}
	ended := make(chan struct{})
	go func() { _ = old.Wait(); close(ended) }()
	t.Cleanup(func() { _ = old.Process.Kill(); <-ended })
	pid = strconv.Itoa(old.Process.Pid)
	if err := os.WriteFile(entry.Program+".old", []byte(pid), 0o644); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the old server answers", func() bool { return answeredBy(entry.Port) == pid })
	return pid
}

// answeredBy is the pid of the server answering a port, or empty.
func answeredBy(port int) string {
	response, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/v1/models", port))
	if err != nil {
		return ""
	}
	defer response.Body.Close()
	var listing struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.NewDecoder(response.Body).Decode(&listing) != nil || len(listing.Data) == 0 {
		return ""
	}
	return listing.Data[0].ID
}

// killServers ends every server a script started, by the pids the script wrote down,
// whether or not the script is still there to.
func killServers(t *testing.T, script string) {
	started, _ := os.ReadFile(script + ".servers")
	for _, line := range strings.Fields(string(started)) {
		pid, err := strconv.Atoi(line)
		if err != nil {
			continue
		}
		// Only while it is still that server: the pid of one that has ended may be
		// somebody else's.
		if now, found, err := (procs.System{}).Identify(pid); err == nil && found && strings.HasPrefix(now.Command, testBinary(t)+" ") {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func eventually(t *testing.T, what string, holds func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !holds(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("it never came to be that %s", what)
		}
	}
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

	eventually(t, "the script runs another command line", func() bool {
		now, found, err := manager.host.Identify(record.PID)
		return err == nil && found && strings.HasPrefix(now.Command, "sleep")
	})
	eventually(t, "it reads running", func() bool { return phaseOf(t, manager, record) == PhaseRunning })

	if err := syscall.Kill(record.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it reads exited", func() bool { return phaseOf(t, manager, record) == PhaseExited })
}

// An exited script nobody collected keeps its pid and its start time in the process
// table, which is all a script is matched on. It is gone all the same, and a stop has
// nothing to wait for.
func TestAnUncollectedScriptHasExited(t *testing.T) {
	manager, entry := fakeScript(t, "")
	manager.grace = engine.Engine.StopGrace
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
	eventually(t, "the child is defunct", func() bool {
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
		manager.grace = func(engine.Engine) time.Duration { return 15 * time.Second }
		record := startScript(t, manager, entry)
		eventually(t, "it serves", func() bool { return answeredBy(entry.Port) != "" })

		killed, err := manager.Stop(record)

		if err != nil || killed || KilledNote(record, killed) != "" {
			t.Errorf("the stop answered killed=%v, %v and %q, want a clean stop", killed, err, KilledNote(record, killed))
		}
		if names := records(t, manager); len(names) != 0 {
			t.Errorf("the stop left the records %v", names)
		}
		eventually(t, "the server it started is gone", func() bool { return answeredBy(entry.Port) == "" })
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
		if got := manager.grace(served); got != served.StopGrace() {
			t.Errorf("a %s stop waits %s, want the engine's %s", served.ID(), got, served.StopGrace())
		}
	}
}

// frees is a script that takes the old server down, loads for a while and serves.
const frees = `trap 'kill $server; exit' TERM
sleep 0.3
kill $(cat "$0.old")
sleep 0.5
serve
wait`

// A start over a port an earlier run still answers on returns once the port has gone
// quiet, so no answer after it is the old server's. Meanwhile the entry is starting,
// and what the old server lists is not its models.
func TestAStartWaitsForTheOldServerToGo(t *testing.T) {
	manager, entry := fakeScript(t, frees)
	manager.grace = func(engine.Engine) time.Duration { return 20 * time.Second }
	old := oldServer(t, entry)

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
			if answeredBy(entry.Port) == old {
				t.Error("the start returned while the old server answered")
			}
			if seen == 0 {
				t.Error("the entry was never seen during its start")
			}
			eventually(t, "the new server is running", func() bool { return phaseOf(t, manager, ended.record) == PhaseRunning })
			if answered := answeredBy(entry.Port); answered == old || answered == "" {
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
			if server.Phase == PhaseRunning && answeredBy(entry.Port) == old {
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
			manager.grace = func(engine.Engine) time.Duration { return test.grace }
			old := oldServer(t, entry)

			_, err := manager.Start(entry, nil, tools.Report{})

			var refused *StartRefusal
			if !errors.As(err, &refused) || refused.Unseen == nil || len(refused.Use.Holders) != 0 {
				t.Fatalf("the start answered %v, want a refusal over a holder nobody can name", err)
			}
			for _, want := range []string{fmt.Sprintf("port %d", entry.Port), "cannot see", refused.Unseen.LogPath} {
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
			if _, err := os.Stat(refused.Unseen.LogPath); err != nil {
				t.Errorf("the script's log is gone: %v", err)
			}
			if answered := answeredBy(entry.Port); answered != old {
				t.Errorf("the port is answered by %q, want what held it untouched", answered)
			}
		})
	}
}

// A script that exits while its start waits has crashed like any other: the start
// stops waiting, and the record it leaves reads exited.
func TestAScriptThatExitsDuringTheWaitReadsExited(t *testing.T) {
	manager, entry := fakeScript(t, "sleep 0.2; exit 3")
	manager.grace = func(engine.Engine) time.Duration { return 30 * time.Second }
	oldServer(t, entry)

	began := time.Now()
	record := startScript(t, manager, entry)
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the start waited %s for a script that was gone", took)
	}
	if phase := phaseOf(t, manager, record); phase != PhaseExited {
		t.Errorf("the entry reads %s, want exited", phase)
	}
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
// about the script hangs.
func TestTheWaitLooksAtThePortWhilePSHangs(t *testing.T) {
	hung := make(chan struct{})
	defer close(hung)
	manager := New(t.TempDir(), hangingHost{&fakeHost{}, hung})
	manager.grace = func(engine.Engine) time.Duration { return time.Minute }
	looks := 0
	manager.answers = func(string) portState {
		if looks++; looks == 20 {
			return portQuiet
		}
		return portAnswers
	}

	waited := make(chan error, 1)
	go func() {
		waited <- manager.awaitQuiet(Record{EntryID: "cluster", Backend: config.BackendScript, PID: 4242}, engineOf(t, config.BackendScript))
	}()
	select {
	case err := <-waited:
		if err != nil || looks != 20 {
			t.Errorf("the wait ended with %v after %d looks, want the first quiet one to end it", err, looks)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the wait hangs with the question about the script")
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
// fail on its own address. During the wait it is no sign the old server went, and at
// the end of one it is no reason to end the script.
func TestAPortThatCannotBeAskedIsNeitherAnswerNorQuiet(t *testing.T) {
	for _, test := range []struct {
		name  string
		says  []portState // one answer per look; the last repeats
		looks int         // how many looks the start takes; 0 where the grace decides
	}{
		{"before the spawn", []portState{portUnknown}, 1},
		{"during the wait", []portState{portAnswers, portAnswers, portUnknown, portAnswers, portQuiet}, 5},
		{"until the end of it", []portState{portAnswers, portUnknown}, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			host := &fakeHost{}
			manager := newManager(t, host)
			manager.grace = func(engine.Engine) time.Duration { return 10 * time.Second }
			if test.looks == 0 {
				manager.grace = func(engine.Engine) time.Duration { return 50 * time.Millisecond }
			}
			looks := 0
			manager.answers = func(string) portState {
				looks++
				return test.says[min(looks, len(test.says))-1]
			}
			path := filepath.Join(t.TempDir(), "serve-cluster")
			program(t, path, "exit")

			startOne(t, manager, host, scriptEntry(path), 4242)

			if test.looks != 0 && looks != test.looks {
				t.Errorf("the start looked at the port %d times, want %d", looks, test.looks)
			}
			if len(host.sent) != 0 {
				t.Errorf("the script was sent %v, want it left alone", host.sent)
			}
		})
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
	eventually(t, "it serves", func() bool { return answeredBy(entry.Port) != "" })

	if killed, err := manager.Kill(record); err != nil || !killed {
		t.Fatalf("the kill answered killed=%v, %v", killed, err)
	}
	if !manager.StillAnswers(entry.Host, entry.Port) {
		t.Error("the port reads quiet, though the server outlived its script")
	}
	killServers(t, entry.Program)
	manager.confirm = 10 * time.Second
	if manager.StillAnswers(entry.Host, entry.Port) {
		t.Error("the port reads as answering once nothing is there")
	}
}
