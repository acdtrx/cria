// Package scripttest is what the tests of script entries share: a script that starts a
// real server, and that server, which is a copy of the test binary. Nothing it starts
// outlives the test, nor, if the test is itself killed, a minute.
package scripttest

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"cria/internal/config"
	"cria/internal/procs"
)

// Version is what a written script answers --version with.
const Version = "vllm 0.12.0 on four nodes"

// Where a script's server runs.
type Where string

const (
	InGroup Where = "here"  // in the script's own process group
	Apart   Where = "apart" // in a session of its own, as a container's server is
)

// role makes a copy of a test binary the server, and says where it runs.
const role = "CRIA_SCRIPT_SERVER"

// lifetime is the ceiling on a server nothing stops.
const lifetime = time.Minute

// ServeIfAsked is the server when this process was started as one, and returns when it
// was not. A package whose tests write scripts calls it first in its TestMain.
//
// The server answers /v1/models with its pid, and completions of its --model alone, on
// the --host and --port it is given. It shares its port with another of its kind, so that
// a script can have one take over from the other with no gap between them.
func ServeIfAsked() {
	where := Where(os.Getenv(role))
	if where == "" {
		return
	}
	time.AfterFunc(lifetime, func() { os.Exit(0) })
	flags := map[string]string{}
	for i := 1; i+1 < len(os.Args); i++ {
		flags[os.Args[i]] = os.Args[i+1]
	}
	if where == Apart {
		_, _ = syscall.Setsid()
	}
	http.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"data": [{"id": "%d"}]}`, os.Getpid())
	})
	http.HandleFunc("/v1/completions", completing(flags["--model"]))
	http.HandleFunc("/v1/chat/completions", completing(flags["--model"]))
	shared := net.ListenConfig{Control: sharePort}
	socket, err := shared.Listen(context.Background(), "tcp", net.JoinHostPort(flags["--host"], flags["--port"]))
	if err == nil {
		err = http.Serve(socket, nil)
	}
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// sharePort sets SO_REUSEPORT, which syscall does not name on linux/amd64.
func sharePort(_, _ string, socket syscall.RawConn) error {
	option := 0x200 // darwin
	if runtime.GOOS == "linux" {
		option = 0xf
	}
	var failed error
	if err := socket.Control(func(fd uintptr) {
		failed = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, option, 1)
	}); err != nil {
		return err
	}
	return failed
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

// Write writes a script in a folder of its own that runs one shell body, and hands back
// its path. In the body, `serve` starts a server and leaves its pid in $server, and
// `linger` stays without one. Whatever the script started is ended with the test.
func Write(t *testing.T, where Where, body string) (path string) {
	t.Helper()
	if testing.Short() {
		t.Skip("starts real processes")
	}
	path = filepath.Join(t.TempDir(), "serve-cluster")
	content := fmt.Sprintf(`#!/bin/sh
if [ "$1" = --version ]; then echo "%s"; exit; fi
args="$*"
serve() { %s=%s '%s' $args & server=$!; echo $server >> "$0.servers"; }
linger() { for _ in $(seq 600); do sleep 0.1; done; }
%s
`, Version, role, where, Binary(t), body)
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("writing the script %s: %v", path, err)
	}
	t.Cleanup(func() { KillServers(t, path) })
	return path
}

// KillServers ends every server a script started, by the pids the script wrote down,
// whether or not the script is still there to.
func KillServers(t *testing.T, script string) {
	t.Helper()
	started, _ := os.ReadFile(script + ".servers")
	for _, line := range strings.Fields(string(started)) {
		pid, err := strconv.Atoi(line)
		if err != nil {
			continue
		}
		// Only while it is still that server: the pid of one that has ended may be
		// somebody else's.
		if now, found, err := (procs.System{}).Identify(pid); err == nil && found && strings.HasPrefix(now.Command, Binary(t)+" ") {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// OldServer is a server an earlier run left on an entry's port, already answering. The
// entry's script reads its pid from $0.old.
func OldServer(t *testing.T, entry config.Entry) (pid string) {
	t.Helper()
	old := exec.Command(Binary(t), "--host", entry.Host, "--port", strconv.Itoa(entry.Port))
	old.Env = append(os.Environ(), role+"="+string(InGroup))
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
	Eventually(t, "the old server answers", func() bool { return AnsweredBy(entry.Port) == pid })
	return pid
}

// AnsweredBy is the pid of the server answering a port, or empty.
func AnsweredBy(port int) string {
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

// Unlisted is this host's process table with nobody holding a port: what `lsof` run by
// the user says of a container's server.
type Unlisted struct{ procs.System }

func (Unlisted) Listeners(int) ([]int, error) { return nil, nil }

// Binary is the path to run to get another copy of this process.
func Binary(t *testing.T) string {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatalf("finding this test binary: %v", err)
	}
	return program
}

// FreePort is a port nothing listens on.
func FreePort(t *testing.T) int {
	t.Helper()
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("finding a free port: %v", err)
	}
	defer socket.Close()
	return socket.Addr().(*net.TCPAddr).Port
}

// Eventually waits for what another process is about to make true.
func Eventually(t *testing.T, what string, holds func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !holds(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("it never came to be that %s", what)
		}
	}
}
