package cli

import (
	"bytes"
	"encoding/json"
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
	"cria/internal/serve"
)

// scriptServerRole makes a copy of this binary the server a fake script starts. It is
// "apart" when that server is to be in a session of its own, as a container's is.
const scriptServerRole = "CRIA_CLI_SCRIPT_SERVER"

// scriptServerLifetime is the ceiling on a server nothing stops.
const scriptServerLifetime = 60 * time.Second

// runScriptServer answers /v1/models with its pid, on the --host and --port it is given.
func runScriptServer() {
	time.AfterFunc(scriptServerLifetime, func() { os.Exit(0) })
	flags := map[string]string{}
	for i := 1; i+1 < len(os.Args); i++ {
		flags[os.Args[i]] = os.Args[i+1]
	}
	if os.Getenv(scriptServerRole) == "apart" {
		_, _ = syscall.Setsid() // out of the script's group, as a container's server is
	}
	http.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"data": [{"id": "%d"}]}`, os.Getpid())
	})
	http.HandleFunc("/v1/completions", completing(flags["--model"]))
	http.HandleFunc("/v1/chat/completions", completing(flags["--model"]))
	fmt.Fprintln(os.Stderr, http.ListenAndServe(net.JoinHostPort(flags["--host"], flags["--port"]), nil))
	os.Exit(1)
}

// completing answers a completion of one model, streamed when it is asked to be, and
// knows no other model.
func completing(model string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil || asked.Model != model {
			http.Error(w, fmt.Sprintf(`{"error": "no model %q here"}`, asked.Model), http.StatusNotFound)
			return
		}
		if !asked.Stream {
			fmt.Fprint(w, `{"choices": [{"text": "yes"}]}`)
			return
		}
		for range 5 {
			fmt.Fprint(w, `data: {"choices":[{"text":"word ","delta":{"content":"word "}}]}`+"\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(2 * time.Millisecond)
		}
		fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":5}}`+"\n\ndata: [DONE]\n\n")
	}
}

// scripted is an app over a real tree, real processes and a cache that holds the
// model, with one entry, "cluster", served by a script that runs body. In it, `serve`
// starts a server and leaves its pid in $server, and `linger` stays without one.
func scripted(t *testing.T, host procs.Host, role, body string) (a *app, manager *serve.Manager, stderr fmt.Stringer) {
	t.Helper()
	if testing.Short() {
		t.Skip("starts real processes")
	}
	home := t.TempDir()
	put := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	program := filepath.Join(home, "serve-cluster")
	put(program, fmt.Sprintf(`#!/bin/sh
if [ "$1" = --version ]; then echo "vllm 0.12.0 on four nodes"; exit; fi
args="$*"
serve() { %s=%s '%s' $args & server=$!; echo $server >> "$0.servers"; }
linger() { for _ in $(seq 600); do sleep 0.1; done; }
%s
`, scriptServerRole, role, testBinary(t), body), 0o755)
	root := filepath.Join(home, "config")
	put(filepath.Join(root, "models", "cluster.toml"), fmt.Sprintf(
		"backend = \"script\"\nprogram = %q\nrepo = \"org/Model\"\nhost = \"127.0.0.1\"\nport = %d\nargs = [\"--nodes\", \"4\"]\n", program, freePort(t)), 0o644)
	repo := filepath.Join(home, "hub", "models--org--Model")
	put(filepath.Join(repo, "refs", "main"), "abc", 0o644)
	put(filepath.Join(repo, "snapshots", "abc", "config.json"), "{}", 0o644)
	put(filepath.Join(repo, "snapshots", "abc", "model.safetensors"), "weights", 0o644)
	t.Setenv("HF_HUB_CACHE", filepath.Join(home, "hub"))

	manager = serve.New(filepath.Join(home, "state"), host)
	a, _, errOut := newTestApp(nil, nil)
	a.tree = func() (*config.Tree, error) { return config.Load(root) }
	a.servers = func() (servers, error) { return manager, nil }
	a.poll = 10 * time.Millisecond
	a.startWindow = startWindowOf(20 * time.Second)
	t.Cleanup(func() {
		defer killServers(t, program)
		if listing, err := manager.List(); err == nil {
			for _, server := range listing.Servers {
				_, _ = manager.Stop(server.Record)
			}
		}
	})
	return a, manager, errOut
}

// oldServer is a server an earlier run left on a port, already answering. The entry's
// script reads its pid from $0.old.
func oldServer(t *testing.T, entry config.Entry) (pid string) {
	t.Helper()
	old := exec.Command(testBinary(t), "--host", entry.Host, "--port", strconv.Itoa(entry.Port))
	old.Env = append(os.Environ(), scriptServerRole+"=here")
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

// testBinary is the path to run to get another copy of this process.
func testBinary(t *testing.T) string {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatalf("finding this test binary: %v", err)
	}
	return program
}

func eventually(t *testing.T, what string, holds func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !holds(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("it never came to be that %s", what)
		}
	}
}

// unlisted is this host's process table with nobody holding a port: what `lsof` run by
// the user says of a container's server.
type unlisted struct{ procs.System }

func (unlisted) Listeners(int) ([]int, error) { return nil, nil }

// theRecord is the one record a scripted app's start left.
func theRecord(t *testing.T, manager *serve.Manager) serve.Record {
	t.Helper()
	listing, err := manager.List()
	if err != nil || len(listing.Servers) != 1 {
		t.Fatalf("the state holds %+v (%v), want one server", listing, err)
	}
	return listing.Servers[0].Record
}

// A script entry is started, waited on and stopped like any other, whoever holds the
// port its server answers on.
func TestAScriptEntryStartsServesAndStops(t *testing.T) {
	for _, role := range []string{"here", "apart"} {
		t.Run(role, func(t *testing.T) {
			app, manager, errOut := scripted(t, procs.System{}, role, "trap 'kill $server; exit' TERM\nserve\nwait")

			if code := app.start([]string{"cluster", "--wait"}); code != exitOK {
				t.Fatalf("exit code %d, want %d (stderr: %s)", code, exitOK, errOut)
			}
			record := theRecord(t, manager)
			if record.Backend != config.BackendScript || record.BackendVersion != "vllm 0.12.0 on four nodes" {
				t.Errorf("the record says %q, version %q", record.Backend, record.BackendVersion)
			}
			if role == "apart" {
				if ours, pids, err := manager.ListensOn(record); err != nil || ours {
					t.Errorf("the listeners %v (%v) are the script's own, want another process on the port", pids, err)
				}
			}

			if code := app.stop([]string{"cluster"}); code != exitOK || strings.Contains(errOut.String(), "may still be running") {
				t.Errorf("the stop exited %d, stderr: %s", code, errOut)
			}
			if listing, err := manager.List(); err != nil || len(listing.Servers) != 0 {
				t.Errorf("the stop left %+v (%v)", listing, err)
			}
		})
	}
}

// Over a port an earlier run's server still answers on, held by nobody cria can name,
// the wait reports the server this start brought up and never the old one.
func TestAWaitedStartOverAnOldServerReportsTheNewOne(t *testing.T) {
	app, manager, errOut := scripted(t, unlisted{}, "apart", `trap 'kill $server; exit' TERM
sleep 0.3
kill $(cat "$0.old")
sleep 0.5
serve
wait`)
	tree, err := app.tree()
	if err != nil {
		t.Fatal(err)
	}
	old := oldServer(t, tree.Entries[0])

	if code := app.start([]string{"cluster", "--wait"}); code != exitOK {
		t.Fatalf("exit code %d, want %d (stderr: %s)", code, exitOK, errOut)
	}

	record := theRecord(t, manager)
	if answered := answeredBy(record.Port); answered == "" || answered == old {
		t.Errorf("the start is green from %q, want the new server and not the old one (%s)", answered, old)
	}
}

// A script whose server never answers is starting for the whole of the script's own
// window, which is not the one a llama-server is held to.
func TestAScriptThatNeverAnswersIsGivenItsOwnWindow(t *testing.T) {
	app, manager, errOut := scripted(t, procs.System{}, "here", "linger")
	const others, own = 50 * time.Millisecond, 700 * time.Millisecond
	app.startWindow = func(served engine.Engine) time.Duration {
		if served.ID() == config.BackendScript {
			return own
		}
		return others
	}

	began := time.Now()
	code := app.start([]string{"cluster", "--wait"})

	if took := time.Since(began); code != exitFailure || took < own {
		t.Errorf("the wait exited %d after %s, want a failure once %s are over", code, took, own)
	}
	if !strings.Contains(errOut.String(), "still starting after") {
		t.Errorf("cria printed %q, want the phase it gave up in", errOut)
	}
	if status, err := manager.Snapshot(theRecord(t, manager)); err != nil || status.Phase != serve.PhaseStarting {
		t.Errorf("the entry reads %s (%v), want starting", status.Phase, err)
	}
}

// serves is a script whose server ends with it.
const serves = "trap 'kill $server; exit' TERM\nserve\nwait"

// The whole swap between two script entries: the holder is stopped though nobody can say
// whether it is busy, the target answers a completion naming its repo, and the holder
// comes back under the picks its record had.
func TestValidateSwapsScriptEntries(t *testing.T) {
	app, manager, errOut := scripted(t, procs.System{}, "apart", serves)
	tree, err := app.tree()
	if err != nil {
		t.Fatal(err)
	}
	target := tree.Entries[0]
	holder := fmt.Sprintf(`backend = "script"
program = %q
repo = "org/Model"
host = "127.0.0.1"
port = %d
[[choice]]
name = "size"
[[choice.option]]
name = "small"
args = ["--nodes", "1"]
[[choice.option]]
name = "big"
args = ["--nodes", "8"]
`, target.Program, target.Port)
	if err := os.WriteFile(filepath.Join(filepath.Dir(target.Path), "holder.toml"), []byte(holder), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := app.start([]string{"holder", "size=big", "--wait"}); code != exitOK {
		t.Fatalf("starting the holder exited %d (stderr: %s)", code, errOut)
	}
	before := theRecord(t, manager)

	if code := app.validate([]string{"cluster"}); code != exitOK {
		t.Fatalf("the validation exited %d (stderr: %s)", code, errOut)
	}

	if said := errOut.String(); !strings.Contains(said, "a script entry publishes no per-slot signal") || strings.Contains(said, "may still be running") {
		t.Errorf("cria said %q, want the busy question unanswered and nothing killed", said)
	}
	after := theRecord(t, manager)
	if after.EntryID != "holder" || after.PID == before.PID || after.Selection["size"] != "big" || !slices.Equal(after.Command, before.Command) {
		t.Errorf("the port is held by %+v, want the holder started again as it was: %+v", after, before)
	}
	eventually(t, "the holder serves again", func() bool { return answeredBy(target.Port) != "" })
}

// A server that does not know the model by its repo has not proved the entry.
func TestValidateAsksAScriptsServerForTheRepo(t *testing.T) {
	app, manager, errOut := scripted(t, procs.System{}, "apart", strings.Replace(serves, "serve\n", "args=\"$args --model another\"\nserve\n", 1))

	if code := app.validate([]string{"cluster"}); code != exitFailure {
		t.Fatalf("exit code %d, want %d (stderr: %s)", code, exitFailure, errOut)
	}
	if !strings.Contains(errOut.String(), `org/Model`) {
		t.Errorf("cria said %q, want the model the completion named", errOut)
	}
	if listing, err := manager.List(); err != nil || len(listing.Servers) != 0 {
		t.Errorf("the validation left %+v (%v)", listing, err)
	}
}

func TestBenchMeasuresAScriptEntrysServer(t *testing.T) {
	app, _, errOut := scripted(t, procs.System{}, "apart", serves)
	if code := app.start([]string{"cluster", "--wait"}); code != exitOK {
		t.Fatalf("the start exited %d (stderr: %s)", code, errOut)
	}
	out := app.out.(*bytes.Buffer)
	out.Reset()

	if code := app.bench([]string{"--sizes", "96", "--runs", "1", "--json"}); code != exitOK {
		t.Fatalf("the bench exited %d (stderr: %s)", code, errOut)
	}
	var measured struct {
		Backend string `json:"backend"`
		Tasks   []struct {
			Error      string  `json:"error"`
			DecodeRate float64 `json:"decode_tokens_per_second"`
		} `json:"tasks"`
		Sizes []struct {
			Error string `json:"error"`
			Mean  struct {
				PrefillRate float64 `json:"prefill_tokens_per_second"`
				DecodeRate  float64 `json:"decode_tokens_per_second"`
			} `json:"mean"`
		} `json:"sizes"`
	}
	if err := json.Unmarshal(out.Bytes(), &measured); err != nil || measured.Backend != "script" || len(measured.Tasks) == 0 || len(measured.Sizes) != 1 {
		t.Fatalf("the bench printed %s (%v), want a script entry's tasks and one size", out, err)
	}
	for _, task := range measured.Tasks {
		if task.Error != "" || task.DecodeRate <= 0 {
			t.Errorf("a task came back as %+v, want it measured", task)
		}
	}
	if size := measured.Sizes[0]; size.Error != "" || size.Mean.PrefillRate <= 0 || size.Mean.DecodeRate <= 0 {
		t.Errorf("the size came back as %+v, want it measured", size)
	}
}
