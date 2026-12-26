package cli

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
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

// runScriptServer answers /v1/models with its pid, on the --host and --port it is given.
func runScriptServer() {
	flags := map[string]string{}
	for i := 1; i+1 < len(os.Args); i++ {
		flags[os.Args[i]] = os.Args[i+1]
	}
	if os.Getenv(scriptServerRole) == "apart" {
		_, _ = syscall.Setsid() // out of the script's group, as a container's server is
	}
	http.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, os.Getpid()) })
	fmt.Fprintln(os.Stderr, http.ListenAndServe(net.JoinHostPort(flags["--host"], flags["--port"]), nil))
	os.Exit(1)
}

// scripted is an app over a real tree, real processes and a cache that holds the
// model, with one entry, "cluster", served by a script that runs body. In it, `serve`
// starts a server and leaves its pid in $server.
func scripted(t *testing.T, role, body string) (a *app, manager *serve.Manager, stderr fmt.Stringer) {
	t.Helper()
	if testing.Short() {
		t.Skip("starts real processes")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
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
serve() { %s=%s '%s' $args & server=$!; }
%s
`, scriptServerRole, role, binary, body), 0o755)
	root := filepath.Join(home, "config")
	put(filepath.Join(root, "models", "cluster.toml"), fmt.Sprintf(
		"backend = \"script\"\nprogram = %q\nrepo = \"org/Model\"\nhost = \"127.0.0.1\"\nport = %d\nargs = [\"--nodes\", \"4\"]\n", program, freePort(t)), 0o644)
	repo := filepath.Join(home, "hub", "models--org--Model")
	put(filepath.Join(repo, "refs", "main"), "abc", 0o644)
	put(filepath.Join(repo, "snapshots", "abc", "config.json"), "{}", 0o644)
	put(filepath.Join(repo, "snapshots", "abc", "model.safetensors"), "weights", 0o644)
	t.Setenv("HF_HUB_CACHE", filepath.Join(home, "hub"))

	manager = serve.New(filepath.Join(home, "state"), procs.System{})
	a, _, errOut := newTestApp(nil, nil)
	a.tree = func() (*config.Tree, error) { return config.Load(root) }
	a.servers = func() (servers, error) { return manager, nil }
	a.poll = 10 * time.Millisecond
	a.startWindow = startWindowOf(20 * time.Second)
	t.Cleanup(func() {
		if listing, err := manager.List(); err == nil {
			for _, server := range listing.Servers {
				_, _ = manager.Stop(server.Record)
			}
		}
	})
	return a, manager, errOut
}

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
			app, manager, errOut := scripted(t, role, "trap 'kill $server; exit' TERM\nserve\nwait")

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

// A script whose server never answers is starting for the whole of the script's own
// window, which is not the one a llama-server is held to.
func TestAScriptThatNeverAnswersIsGivenItsOwnWindow(t *testing.T) {
	app, manager, errOut := scripted(t, "here", "while :; do sleep 0.1; done")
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
