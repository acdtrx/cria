package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"cria/internal/config"
	"cria/internal/procs"
	"cria/internal/remote"
	"cria/internal/scripttest"
	"cria/internal/serve"
	"cria/internal/tools"
)

// dispatchRole turns a re-exec of this test binary into the `cria` command line
// it holds, wired to the real world under whatever HOME it was given.
const dispatchRole = "CRIA_CLI_DISPATCH"

func TestMain(m *testing.M) {
	scripttest.ServeIfAsked()
	if line := os.Getenv(dispatchRole); line != "" {
		os.Exit(Dispatch(strings.Fields(line), "9.9.9-test", nil))
	}
	os.Exit(m.Run())
}

// remoteTree is a tree whose [remote] names one port on loopback.
func remoteTree(port int) *config.Tree {
	tree := testTree()
	tree.Settings.Remote = config.Remote{Port: port, Host: "127.0.0.1"}
	return tree
}

// With no port in the tree there is nothing to listen on, and the refusal names
// the key and its file.
func TestRemoteRefusesWithoutAPort(t *testing.T) {
	app, out, errOut := newTestApp(testTree(), &fakeServers{})

	if code := app.run([]string{"remote"}, "9.9.9-test"); code != exitFailure {
		t.Fatalf("exit code %d, want %d", code, exitFailure)
	}
	for _, want := range []string{"`port` under `[remote]`", "/home/u/.config/cria/config.toml"} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("cria printed %q, want it to contain %q", errOut, want)
		}
	}
	if out.Len() != 0 {
		t.Errorf("cria wrote %q to stdout, want nothing", out)
	}
}

func TestRemoteRefusesABrokenTree(t *testing.T) {
	app, _, errOut := newTestApp(nil, &fakeServers{})
	app.tree = func() (*config.Tree, error) { return nil, errors.New(`config.toml: key "remote.prot": unknown key`) }

	if code := app.run([]string{"remote"}, "9.9.9-test"); code != exitFailure || !strings.Contains(errOut.String(), "remote.prot") {
		t.Errorf("exit code %d printing %q, want %d naming the key", code, errOut, exitFailure)
	}
}

// A held port refuses before anything is bound or generated, naming who holds
// it: the entry it serves, or the process as the host describes it.
func TestRemoteRefusesAHeldPort(t *testing.T) {
	held := serve.Server{Record: testRecord(), Live: true}
	for name, test := range map[string]struct {
		use  serve.PortUse
		want []string
	}{
		"by a server cria manages": {serve.PortUse{Managed: &held}, []string{"already serving qwen (pid 4242)"}},
		"by the router":            {routerHolding(), []string{"this host's router (pid 777)", "`cria router stop`"}},
		"by another process": {
			serve.PortUse{Holders: []serve.Holder{{PID: 9001, Command: "cria remote", WorkingDir: "/Users/u"}}},
			[]string{"pid 9001", "cria remote", "/Users/u"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			port := scripttest.FreePort(t)
			app, out, errOut := newTestApp(remoteTree(port), &fakeServers{use: test.use})

			if code := app.run([]string{"remote"}, "9.9.9-test"); code != exitFailure {
				t.Fatalf("exit code %d, want %d", code, exitFailure)
			}
			for _, want := range append(test.want, "port "+strconv.Itoa(port), "`port` under `[remote]`") {
				if !strings.Contains(errOut.String(), want) {
					t.Errorf("cria printed %q, want it to contain %q", errOut, want)
				}
			}
			if out.Len() != 0 {
				t.Errorf("cria wrote %q to stdout, want nothing", out)
			}
		})
	}
}

// A port taken between the question and the bind is asked about once more; one
// whose holder the host cannot name still refuses with what the bind said.
func TestRemoteRefusesAPortItCannotBind(t *testing.T) {
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	defer socket.Close()
	port := socket.Addr().(*net.TCPAddr).Port
	fake := &fakeServers{}
	app, out, errOut := newTestApp(remoteTree(port), fake)
	root := t.TempDir()
	app.stateRoot = func() (string, error) { return root, nil }

	if code := app.run([]string{"remote"}, "9.9.9-test"); code != exitFailure {
		t.Fatalf("exit code %d, want %d", code, exitFailure)
	}
	if said := out.String(); strings.Count(said, "\n") != 1 || !strings.Contains(said, filepath.Join(root, "remote", "token")) || strings.Contains(said, "listening on") {
		t.Errorf("cria wrote %q to stdout, want one line saying where the token it generated is", said)
	}
	if len(fake.asked) != 2 {
		t.Errorf("the port was asked about %d times, want before the bind and after it", len(fake.asked))
	}
	if !strings.Contains(errOut.String(), "address already in use") || !strings.Contains(errOut.String(), strconv.Itoa(port)) {
		t.Errorf("cria printed %q, want the address and that it is in use", errOut)
	}
}

// `cria remote token` prints the host's token and nothing else, generating it
// the first time, readable by its owner alone.
func TestRemoteTokenPrintsTheSameTokenEveryTime(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "remote", "token")
	var printed []string
	for range 2 {
		app, out, errOut := newTestApp(testTree(), &fakeServers{})
		app.stateRoot = func() (string, error) { return root, nil }
		if code := app.run([]string{"remote", "token"}, "9.9.9-test"); code != exitOK || errOut.Len() != 0 {
			t.Fatalf("exit code %d (stderr: %s), want %d", code, errOut, exitOK)
		}
		printed = append(printed, out.String())
	}

	if !regexp.MustCompile(`^[0-9a-f]{64}\n$`).MatchString(printed[0]) {
		t.Errorf("cria printed %d bytes, want 64 hex characters and nothing else", len(printed[0]))
	}
	if printed[1] != printed[0] {
		t.Error("the second run printed another token")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("looking at the token file: %v", err)
	}
	if info.Mode() != 0o600 {
		t.Errorf("the token file's mode is %v, want 0600", info.Mode())
	}
}

// A token file that holds something else stops the listener and the token verb
// alike, naming the file.
func TestRemoteRefusesATokenFileThatIsNotOne(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "remote", "token")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"remote"}, {"remote", "token"}} {
		app, out, errOut := newTestApp(remoteTree(scripttest.FreePort(t)), &fakeServers{})
		app.stateRoot = func() (string, error) { return root, nil }

		if code := app.run(args, "9.9.9-test"); code != exitFailure {
			t.Fatalf("`cria %s` exited %d, want %d", strings.Join(args, " "), code, exitFailure)
		}
		if !strings.Contains(errOut.String(), path) || !strings.Contains(errOut.String(), "delete it") {
			t.Errorf("`cria %s` printed %q, want it to name %s and its fix", strings.Join(args, " "), errOut, path)
		}
		if out.Len() != 0 || strings.Contains(errOut.String(), "hunter2") {
			t.Errorf("`cria %s` printed what the file holds", strings.Join(args, " "))
		}
	}
}

// The status says how much memory the host has, as this build reads it — on Linux
// as on a Mac — and 0 where it cannot be read (docs/specs/REMOTE.md).
func TestTheStatusReportsTheHostsMemory(t *testing.T) {
	memory, err := physicalMemory()
	if err != nil {
		t.Fatalf("this host's memory was not read: %v", err)
	}
	for name, test := range map[string]struct {
		read func() (int64, error)
		want int64
	}{
		"as the host reads it": {read: newApp(nil).memory, want: memory},
		"unreadable":           {read: func() (int64, error) { return 0, errors.New("no way to ask") }, want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			root, port := t.TempDir(), scripttest.FreePort(t)
			token, err := remote.ReadToken(root)
			if err != nil {
				t.Fatal(err)
			}
			app, _, errOut := newTestApp(remoteTree(port), &fakeServers{})
			app.stateRoot = func() (string, error) { return root, nil }
			app.memory = test.read
			ctx, stop := context.WithCancel(context.Background())
			// Asked for once the port is bound, so a request made from then on is
			// answered.
			bound, ended := make(chan struct{}), make(chan int, 1)
			app.signalled = func() (context.Context, context.CancelFunc) {
				close(bound)
				return ctx, stop
			}
			go func() { ended <- app.run([]string{"remote"}, "9.9.9-test") }()
			select {
			case <-bound:
			case code := <-ended:
				t.Fatalf("the listener ended with %d before it listened; stderr: %s", code, errOut)
			}
			defer func() {
				stop()
				if code := <-ended; code != exitOK {
					t.Errorf("the listener ended with %d, want %d; stderr: %s", code, exitOK, errOut)
				}
			}()

			request, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/v1/status", port), nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+token.Text)
			response, err := (&http.Client{Timeout: 20 * time.Second}).Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			var document struct {
				Host struct {
					MemoryBytes int64 `json:"memory_bytes"`
				} `json:"host"`
			}
			document.Host.MemoryBytes = -1 // what an absent key leaves
			if err := json.NewDecoder(response.Body).Decode(&document); err != nil {
				t.Fatalf("the status was answered %d and no document: %v", response.StatusCode, err)
			}
			if got := document.Host.MemoryBytes; got != test.want {
				t.Errorf("the status was answered %d with host.memory_bytes %d, want %d", response.StatusCode, got, test.want)
			}
		})
	}
}

// The whole command, as a process: it generates the token and says where, never
// what; answers a status for a server that runs on this host; starts one of its
// own; and ends on SIGTERM with exit code 0, leaving both running.
func TestSIGTERMEndsTheListenerAndNoServer(t *testing.T) {
	if testing.Short() {
		t.Skip("starts real processes")
	}
	home, port := t.TempDir(), scripttest.FreePort(t)
	hub := filepath.Join(home, "hub")
	put := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	program := filepath.Join(home, "llama-server")
	put(program, "#!/bin/sh\ncase \"$1\" in --version) echo 'version: 9000 (abc)'; exit;; --help) exit;; esac\nsleep 60\nexit 1\n", 0o755)
	configRoot := filepath.Join(home, ".config", "cria")
	put(filepath.Join(configRoot, "config.toml"), fmt.Sprintf("[remote]\nport = %d\nhost = \"127.0.0.1\"\n[tools]\nllama_server = %q\n", port, program), 0o644)
	put(filepath.Join(configRoot, "models", "second.toml"), fmt.Sprintf("backend = \"llama\"\nrepo = \"org/Model-GGUF\"\nquant = \"Q8_0\"\nhost = \"127.0.0.1\"\nport = %d\n", scripttest.FreePort(t)), 0o644)

	// The model is whole in this host's cache, so nothing asks the Hub about it.
	repo := filepath.Join(hub, "models--org--Model-GGUF")
	put(filepath.Join(repo, "refs", "main"), "abc", 0o644)
	put(filepath.Join(repo, "snapshots", "abc", "Model-Q8_0.gguf"), "weights", 0o644)

	stateRoot := filepath.Join(home, ".local", "state", "cria")
	manager := serve.New(stateRoot, procs.System{})
	record, err := manager.Start(
		config.Entry{ID: "model", Backend: config.BackendLlama, Repo: "org/Model-GGUF", Quant: "Q8_0", Host: "127.0.0.1", Port: scripttest.FreePort(t), LogsKept: 3},
		nil, tools.Report{LlamaServer: tools.Tool{Name: tools.LlamaServer, Status: tools.StatusFound, Path: program, Build: 9000}})
	if err != nil {
		t.Fatalf("starting the server: %v", err)
	}
	t.Cleanup(func() { _, _ = manager.Kill(record) })

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	listener := exec.Command(binary)
	listener.Env = append(os.Environ(), dispatchRole+"=remote", "HOME="+home, "HF_HUB_CACHE="+hub)
	var complaints strings.Builder
	listener.Stderr = &complaints
	stdout, err := listener.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Start(); err != nil {
		t.Fatalf("starting the listener: %v", err)
	}
	t.Cleanup(func() { _ = listener.Process.Kill() })

	output := bufio.NewReader(stdout)
	started, err := output.ReadString('\n')
	if err != nil {
		t.Fatalf("the listener said nothing (%v); stderr: %s", err, &complaints)
	}
	tokenPath := filepath.Join(stateRoot, "remote", "token")
	for _, want := range []string{fmt.Sprintf("listening on 127.0.0.1:%d", port), "cria 9.9.9-test", tokenPath} {
		if !strings.Contains(started, want) {
			t.Errorf("the listener started with %q, want it to contain %q", started, want)
		}
	}
	data, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("reading the generated token: %v", err)
	}
	token := strings.TrimSpace(string(data))

	client := &http.Client{Timeout: 20 * time.Second}
	send := func(method, path, body, authorization string) (int, map[string]any) {
		t.Helper()
		request, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", authorization)
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer response.Body.Close()
		var document map[string]any
		if err := json.NewDecoder(response.Body).Decode(&document); err != nil {
			t.Fatalf("%s %s answered no document: %v", method, path, err)
		}
		return response.StatusCode, document
	}
	ask := func(authorization string) (int, map[string]any) {
		t.Helper()
		return send(http.MethodGet, "/v1/status", "", authorization)
	}
	if status, _ := ask("Bearer wrong"); status != http.StatusUnauthorized {
		t.Errorf("a wrong token was answered %d, want 401", status)
	}
	status, document := ask("Bearer " + token)
	if status != http.StatusOK {
		t.Fatalf("the status was answered %d: %v", status, document)
	}
	server := document["servers"].([]any)[0].(map[string]any)
	if server["entry"] != "model" || server["phase"] != "starting" || server["backend_version"] != "version: 9000 (abc)" || server["pid"] != float64(record.PID) {
		t.Errorf("the status reports %v, want the running server, starting, with its version", server)
	}

	if status, answered := send(http.MethodPost, "/v1/start", `{"id":"second"}`, "Bearer "+token); status != http.StatusOK || answered["entry"] != "second" {
		t.Fatalf("the start was answered %d %v", status, answered)
	}
	second, running, err := manager.Running("second")
	if err != nil || !running {
		t.Fatalf("the started server runs=%v (%v), want it running", running, err)
	}
	t.Cleanup(func() { _, _ = manager.Kill(second.Record) })

	if err := listener.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signalling the listener: %v", err)
	}
	rest, err := io.ReadAll(output)
	if err != nil {
		t.Fatalf("reading the listener's output: %v", err)
	}
	if err := listener.Wait(); err != nil {
		t.Errorf("the listener ended with %v, want exit code 0; stderr: %s", err, &complaints)
	}
	if said := started + string(rest) + complaints.String(); strings.Contains(said, token) {
		t.Error("the listener wrote its token")
	}
	for _, record := range []serve.Record{record, second.Record} {
		if live, err := manager.Live(record); err != nil || !live {
			t.Errorf("after the listener ended %s is live=%v (%v), want it running", record.EntryID, live, err)
		}
	}
}
