package serve

import (
	"errors"
	"fmt"
	"io"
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
	flags := map[string]string{}
	for i := 1; i+1 < len(os.Args); i++ {
		flags[os.Args[i]] = os.Args[i+1]
	}
	if os.Getenv(serverRole) == "apart" {
		_, _ = syscall.Setsid() // out of the script's group, as a container's server is
	}
	http.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, os.Getpid()) })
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
// one shell body. In the body, `serve` starts a server and leaves its pid in $server.
func fakeScript(t *testing.T, body string) (*Manager, config.Entry) {
	t.Helper()
	if testing.Short() {
		t.Skip("starts real processes")
	}
	path := filepath.Join(t.TempDir(), "serve-cluster")
	program(t, path, fmt.Sprintf(`if [ "$1" = --version ]; then echo "fake 1.0"; exit; fi
args="$*"
serve() { %s=apart '%s' $args & server=$!; }
%s`, serverRole, testBinary(t), body))
	manager := New(t.TempDir(), unlisted{})
	manager.grace = func(engine.Engine) time.Duration { return 2 * time.Second }
	manager.cache = (&fakeCache{cache: cacheOf(cachedRepo("Qwen/Qwen3-8B", "", 3000))}).read
	// Whatever the test came to, no script outlives it.
	t.Cleanup(func() {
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

// oldServer is a server an earlier run left on a port, already answering.
func oldServer(t *testing.T, port int) *exec.Cmd {
	t.Helper()
	old := exec.Command(testBinary(t), "--host", "127.0.0.1", "--port", strconv.Itoa(port))
	old.Env = append(os.Environ(), serverRole+"=here")
	if err := old.Start(); err != nil {
		t.Fatalf("starting the old server: %v", err)
	}
	ended := make(chan struct{})
	go func() { _ = old.Wait(); close(ended) }()
	t.Cleanup(func() { _ = old.Process.Kill(); <-ended })
	eventually(t, "the old server answers", func() bool { return answeredBy(port) == strconv.Itoa(old.Process.Pid) })
	return old
}

// answeredBy is the pid of the server answering a port, or empty.
func answeredBy(port int) string {
	response, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/v1/models", port))
	if err != nil {
		return ""
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return string(body)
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
	server, err := strconv.Atoi(answeredBy(entry.Port))
	if err != nil {
		t.Fatalf("the server names no pid: %v", err)
	}

	if err := syscall.Kill(record.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(server, syscall.SIGKILL) }()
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
		manager, entry := fakeScript(t, "trap '' TERM\necho 'ready '\nwhile :; do sleep 0.1; done")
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
kill %d
sleep 0.5
serve
wait`

// A start over a port an earlier run still answers on returns once the port has gone
// quiet, so no answer after it is the old server's. Meanwhile the entry is starting.
func TestAStartWaitsForTheOldServerToGo(t *testing.T) {
	manager, entry := fakeScript(t, "")
	old := oldServer(t, entry.Port)
	manager.grace = func(engine.Engine) time.Duration { return 20 * time.Second }
	content, err := os.ReadFile(entry.Program)
	if err != nil {
		t.Fatal(err)
	}
	program(t, entry.Program, strings.TrimPrefix(string(content), "#!/bin/sh\n")+fmt.Sprintf(frees, old.Process.Pid))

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
			if answered := answeredBy(entry.Port); answered == strconv.Itoa(old.Process.Pid) {
				t.Error("the start returned while the old server answered")
			}
			if seen == 0 {
				t.Error("the entry was never seen during its start")
			}
			eventually(t, "the new server is running", func() bool { return phaseOf(t, manager, ended.record) == PhaseRunning })
			if answered := answeredBy(entry.Port); answered == strconv.Itoa(old.Process.Pid) || answered == "" {
				t.Errorf("the running server is %q, want the new one", answered)
			}
			return
		default:
		}
		listing, err := manager.Snapshots()
		if err != nil {
			t.Fatalf("observing: %v", err)
		}
		for _, server := range listing.Servers {
			seen++
			if server.Phase == PhaseRunning && answeredBy(entry.Port) == strconv.Itoa(old.Process.Pid) {
				t.Fatal("the entry reads running, from the old server")
			}
			if manager.awaits(server.PID) && len(manager.ServedModels(server.Record).IDs) != 0 {
				t.Fatal("the old server's models were listed as the new one's")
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
		leaves     bool
	}{
		{"the script ends when asked", "trap 'exit' TERM\nwhile :; do sleep 0.1; done", false},
		{"the script has to be killed", "trap '' TERM\nwhile :; do sleep 0.1; done", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager, entry := fakeScript(t, test.body)
			manager.grace = func(engine.Engine) time.Duration { return time.Second }
			old := oldServer(t, entry.Port)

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
			if answered := answeredBy(entry.Port); answered != strconv.Itoa(old.Process.Pid) {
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
	oldServer(t, entry.Port)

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
		manager.answers = func(address string) bool {
			asked = append(asked, address)
			return backend != config.BackendScript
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

// Quiet is a refused connection.
func TestOnlyARefusedConnectionIsQuiet(t *testing.T) {
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := socket.Addr().String()
	if !connects(address) {
		t.Error("a port that accepts connections reads quiet")
	}
	socket.Close()
	if connects(address) {
		t.Error("a port nothing listens on reads as answering")
	}
}
