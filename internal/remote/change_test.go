package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cria/internal/config"
	"cria/internal/hubcache"
	"cria/internal/procs"
	"cria/internal/serve"
	"cria/internal/tools"
)

// driven is a lifecycle whose starts and stops a test scripts and counts; the
// rest of it is the host's own.
type driven struct {
	Servers
	start func(config.Entry, config.Selection) (serve.Record, error)
	stop  func(serve.Record) (bool, error)

	started, stopped atomic.Int32
}

func (d *driven) Start(entry config.Entry, selection config.Selection, report tools.Report) (serve.Record, error) {
	d.started.Add(1)
	if d.start == nil {
		return d.Servers.Start(entry, selection, report)
	}
	return d.start(entry, selection)
}

func (d *driven) Stop(record serve.Record) (bool, error) {
	d.stopped.Add(1)
	if d.stop == nil {
		return d.Servers.Stop(record)
	}
	return d.stop(record)
}

// launched is a start that worked, without a process.
func launched(entry config.Entry, selection config.Selection) (serve.Record, error) {
	return serve.Record{EntryID: entry.ID, Port: entry.Port, Selection: selection, LaunchedAt: time.Now()}, nil
}

// qwen is the entry these tests start: two choices, its default model cached and
// its small one not.
const qwen = `backend = "llama"
repo = "org/Qwen4-35B-GGUF"
host = "127.0.0.1"
port = %d
meta = { context_window = 131072, levels = ["low", "high"] }

[[choice]]
name = "quant"
  [[choice.option]]
  name = "full"
  quant = "Q8_0"
  [[choice.option]]
  name = "small"
  quant = "Q4_K_M"

[[choice]]
name = "effort"
  [[choice.option]]
  name = "high"
  args = ["--effort", "high"]
  [[choice.option]]
  name = "xhigh"
  args = ["--effort", "xhigh"]
  meta = { levels = ["xhigh"], max_output_tokens = 32768 }
`

// startable is a host that could start qwen, under a scripted lifecycle.
func startable(t *testing.T) (*testHost, *driven) {
	t.Helper()
	h := newTestHost(t)
	h.cached(modelRepo, modelFile, modelBlob, "the weights")
	h.write(h.config, "models/qwen.toml", fmt.Sprintf(qwen, 8080))
	h.Tools = func(config.Settings) tools.Report {
		return tools.Report{LlamaServer: tools.Tool{Name: tools.LlamaServer, Status: tools.StatusFound, Path: "/opt/llama-server"}}
	}
	servers := &driven{Servers: h.Servers, start: launched, stop: func(serve.Record) (bool, error) { return false, nil }}
	h.Servers = servers
	return h, servers
}

// post sends one changing request with the host's token.
func (h *testHost) post(path, body string) (int, map[string]any) {
	h.t.Helper()
	return h.send(authorized(httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))))
}

func authorized(request *http.Request) *http.Request {
	request.Header.Set("Authorization", "Bearer "+testToken)
	return request
}

// spawning is a host whose starts spawn a real process, with qwen's default model in
// its cache. What is still running when the test ends is killed.
func spawning(t *testing.T) *testHost {
	t.Helper()
	h := newTestHost(t)
	h.cached(modelRepo, modelFile, modelBlob, "the weights")
	program := h.write(t.TempDir(), "llama-server", "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 9000; exit; fi\nsleep 60\nexit 1\n")
	if err := os.Chmod(program, 0o755); err != nil {
		t.Fatal(err)
	}
	h.Tools = func(config.Settings) tools.Report {
		return tools.Report{LlamaServer: tools.Tool{Name: tools.LlamaServer, Status: tools.StatusFound, Path: program}}
	}
	manager := serve.New(h.state, procs.System{})
	h.Servers = manager
	t.Cleanup(func() {
		listing, _ := manager.List()
		for _, server := range listing.Servers {
			_, _ = manager.Kill(server.Record)
		}
	})
	return h
}

func freePort(t *testing.T) int {
	t.Helper()
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	return socket.Addr().(*net.TCPAddr).Port
}

// A whole start and stop over a real process: the start answers what it
// launched, the status then shows that launch, and the stop answers once the
// process and its record are gone. Each writes one line, without the body.
func TestAStartSpawnsTheEntryAndAStopEndsIt(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a real process")
	}
	h := spawning(t)
	port := freePort(t)
	h.write(h.config, "models/qwen.toml", fmt.Sprintf(qwen, port))

	status, answered := h.post("/v1/start", `{"id": "qwen", "picks": {"effort": "xhigh"}}`)

	if status != http.StatusOK {
		t.Fatalf("the start answered %d %v", status, answered)
	}
	launchedAt, _ := answered["launched_at"].(string)
	want := map[string]any{"entry": "qwen", "picks": map[string]any{"quant": "full", "effort": "xhigh"}, "port": float64(port), "launched_at": launchedAt}
	if !reflect.DeepEqual(answered, want) || !strings.HasSuffix(launchedAt, "Z") {
		t.Errorf("the start answered %v, want %v with its time in UTC", answered, want)
	}
	_, document := h.ask(http.MethodGet, "/v1/status")
	listed := servers(t, document)
	if len(listed) != 1 || listed[0]["launched_at"] != launchedAt || listed[0]["phase"] != "starting" {
		t.Fatalf("the status after it reads\n%s\nwant qwen, starting since %s", inFull(document), launchedAt)
	}
	if _, err := os.Stat(filepath.Join(h.state, "choices.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the start left a picks store behind (%v), want nothing stored", err)
	}

	// The meta table is the launch's: the entry's with the picked option's laid
	// over it, whatever the file says afterwards.
	meta := map[string]any{"context_window": 131072.0, "levels": []any{"xhigh"}, "max_output_tokens": 32768.0}
	if !reflect.DeepEqual(listed[0]["meta"], meta) {
		t.Errorf("the started server's meta is %v, want %v", listed[0]["meta"], meta)
	}
	h.write(h.config, "models/qwen.toml", strings.ReplaceAll(fmt.Sprintf(qwen, port), "131072", "4096"))
	if _, document = h.ask(http.MethodGet, "/v1/status"); !reflect.DeepEqual(servers(t, document)[0]["meta"], meta) {
		t.Errorf("once the entry is edited the server's meta is %v, want the launch's %v", servers(t, document)[0]["meta"], meta)
	}

	if status, answered = h.post("/v1/start", `{"id": "qwen", "picks": {"effort": "xhigh"}}`); status != http.StatusConflict || answered["error"] != "already_running" {
		t.Errorf("the same start again answered %d %v, want already_running", status, answered)
	}

	status, answered = h.post("/v1/stop", `{"id": "qwen"}`)
	if status != http.StatusOK || !reflect.DeepEqual(answered, map[string]any{"entry": "qwen", "killed": false}) {
		t.Errorf("the stop answered %d %v, want the entry, not killed", status, answered)
	}
	if _, found, err := (procs.System{}).Identify(int(listed[0]["pid"].(float64))); err != nil || found {
		t.Errorf("the process is still there (found %v, %v) once the stop has answered", found, err)
	}
	if _, document = h.ask(http.MethodGet, "/v1/status"); len(servers(t, document)) != 0 {
		t.Errorf("the status after the stop reads\n%s\nwant no server", inFull(document))
	}

	lines := strings.Split(strings.TrimSuffix(h.out.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("the listener wrote %q, want a line for each of the three", lines)
	}
	for i, want := range []string{`start "qwen": started`, `start "qwen": already_running`, `stop "qwen": stopped`} {
		when, what, _ := strings.Cut(lines[i], " ")
		if _, err := time.Parse(time.RFC3339, when); err != nil || what != want {
			t.Errorf("line %d is %q, want when and %q", i, lines[i], want)
		}
	}
}

// Every key cria defines and every flat value under a key it does not reach the
// record and both answers as the file wrote them, from the entry's own table and
// from a picked option's.
func TestAMetaTableReachesTheRecordAndBothAnswersUnchanged(t *testing.T) {
	if testing.Short() {
		t.Skip("starts real processes")
	}
	const written = `{ context_window = 131072, max_output_tokens = 32768, slots = 2, reasoning = false, reasoning_levels = ["low", "high"], vision = true, ` +
		`flag = "--effort", order = 3, temperature = 0.7, streams = true, levels = ["low", 2, 0.5, false] }`
	meta := asJSON(t, `{"context_window": 131072, "max_output_tokens": 32768, "slots": 2, "reasoning": false, "reasoning_levels": ["low", "high"], "vision": true,
		"flag": "--effort", "order": 3, "temperature": 0.7, "streams": true, "levels": ["low", 2, 0.5, false]}`)
	h := spawning(t)
	const entry = "backend = \"llama\"\nrepo = \"org/Qwen4-35B-GGUF\"\nquant = \"Q8_0\"\nhost = \"127.0.0.1\"\nport = %d\n"
	h.write(h.config, "models/own.toml", fmt.Sprintf(entry, freePort(t))+"meta = "+written+"\n")
	h.write(h.config, "models/picked.toml", fmt.Sprintf(entry, freePort(t))+
		"[[choice]]\nname = \"facts\"\n  [[choice.option]]\n  name = \"stated\"\n  meta = "+written+"\n")

	_, document := h.ask(http.MethodGet, "/v1/entries")
	declared := document["entries"].([]any)
	if len(declared) != 2 {
		t.Fatalf("the entries are\n%s\nwant both", inFull(document))
	}
	if own := declared[0].(map[string]any); !reflect.DeepEqual(own["meta"], any(meta)) {
		t.Errorf("the entry's table is answered as %v, want %v", own["meta"], meta)
	}
	option := declared[1].(map[string]any)["choices"].([]any)[0].(map[string]any)["options"].([]any)[0].(map[string]any)
	if !reflect.DeepEqual(option["meta"], any(meta)) {
		t.Errorf("the option's table is answered as %v, want %v", option["meta"], meta)
	}

	for _, id := range []string{"own", "picked"} {
		if status, answered := h.post("/v1/start", `{"id": "`+id+`"}`); status != http.StatusOK {
			t.Fatalf("the start of %s answered %d %v", id, status, answered)
		}
		record, err := os.ReadFile(filepath.Join(h.state, "servers", id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if held := asJSON(t, string(record))["meta"]; !reflect.DeepEqual(held, any(meta)) {
			t.Errorf("the record of %s holds %v, want %v", id, held, meta)
		}
	}
	_, document = h.ask(http.MethodGet, "/v1/status")
	served := servers(t, document)
	if len(served) != 2 {
		t.Fatalf("the status is\n%s\nwant both servers", inFull(document))
	}
	for _, server := range served {
		if !reflect.DeepEqual(server["meta"], any(meta)) {
			t.Errorf("the server of %v is answered with %v, want %v", server["entry"], server["meta"], meta)
		}
	}
}

// The layers are a local start's: what was sent, over what the host stored,
// over the config defaults. The store is left as it was.
func TestAStartLayersItsPicksAndStoresNothing(t *testing.T) {
	for name, test := range map[string]struct {
		stored, body string
		want         map[string]any
	}{
		"nothing picked": {"", `{"id":"qwen"}`, map[string]any{"quant": "full", "effort": "high"}},
		"null picks":     {"", `{"id":"qwen","picks":null}`, map[string]any{"quant": "full", "effort": "high"}},
		"stored":         {`{"qwen":{"effort":"xhigh"}}`, `{"id":"qwen","picks":{}}`, map[string]any{"quant": "full", "effort": "xhigh"}},
		"sent": {`{"qwen":{"effort":"xhigh","quant":"small"}}`, `{"id":"qwen","picks":{"effort":"high","quant":"full"}}`,
			map[string]any{"quant": "full", "effort": "high"}},
		"sent for one choice": {`{"qwen":{"effort":"xhigh","quant":"small"}}`, `{"id":"qwen","picks":{"quant":"full"}}`,
			map[string]any{"quant": "full", "effort": "xhigh"}},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := startable(t)
			store := filepath.Join(h.state, "choices.json")
			if test.stored != "" {
				h.write(h.state, "choices.json", test.stored)
			}

			status, answered := h.post("/v1/start", test.body)

			if status != http.StatusOK || !reflect.DeepEqual(answered["picks"], test.want) {
				t.Errorf("answered %d %v, want the picks %v", status, answered, test.want)
			}
			if held, err := os.ReadFile(store); string(held) != test.stored || (err != nil && !errors.Is(err, os.ErrNotExist)) {
				t.Errorf("the store holds %q (%v) after it, want %q", held, err, test.stored)
			}
		})
	}
}

// A flat entry has nothing to pick, and says so with an object, not a null.
func TestAStartOfAFlatEntryAnswersNoPicks(t *testing.T) {
	h, _ := startable(t)
	h.write(h.config, "models/flat.toml", "backend = \"llama\"\nrepo = \"org/Qwen4-35B-GGUF\"\nquant = \"Q8_0\"\nport = 8080\n")

	status, answered := h.post("/v1/start", `{"id":"flat"}`)

	if picks, ok := answered["picks"].(map[string]any); status != http.StatusOK || !ok || len(picks) != 0 {
		t.Errorf("answered %d %v, want empty picks", status, answered)
	}
}

// A store cria cannot read leaves the defaults, and the host is told which file.
func TestAStartWithAnUnreadablePicksStoreTakesTheDefaultsAndSaysSo(t *testing.T) {
	h, _ := startable(t)
	h.write(h.state, "choices.json", "not json")

	status, answered := h.post("/v1/start", `{"id":"qwen"}`)

	if want := map[string]any{"quant": "full", "effort": "high"}; status != http.StatusOK || !reflect.DeepEqual(answered["picks"], want) {
		t.Errorf("answered %d %v, want a start under %v", status, answered, want)
	}
	if line := h.out.String(); strings.Count(line, "\n") != 1 || !strings.Contains(line, `start "qwen": started`) || !strings.Contains(line, filepath.Join(h.state, "choices.json")) {
		t.Errorf("the listener wrote %q, want the start's one line, naming the store's file", line)
	}
}

// Every refusal a start can meet, under its own code and status, with nothing
// spawned. Each case holds one reason more than the one after it in the
// contract's order would, so the order is what is tested too.
func TestAStartIsRefusedUnderTheReasonsOwnCode(t *testing.T) {
	running := func(selection config.Selection) func(*testHost) {
		return func(h *testHost) {
			h.record(func(r *serve.Record) { r.Port, r.Selection = 8080, selection })
		}
	}
	noTool := func(h *testHost) {
		h.Tools = func(config.Settings) tools.Report {
			return tools.Report{LlamaServer: tools.Tool{Name: tools.LlamaServer, Status: tools.StatusMissing, Disables: "starting llama entries", Fix: "install llama.cpp"}}
		}
	}
	ownProgramGone := func(h *testHost) {
		h.write(h.config, "models/qwen.toml", "program = \"/nowhere/llama-server\"\n"+fmt.Sprintf(qwen, 8080))
	}
	noModel := func(h *testHost) { h.Cache = func() (*hubcache.Cache, error) { return hubcache.Read(t.TempDir()) } }
	otherOnThePort := func(h *testHost) {
		h.record(func(r *serve.Record) { r.EntryID, r.Port = "gemma", 8080 })
	}

	for _, test := range []struct {
		name   string
		body   string
		host   []func(*testHost)
		status int
		code   string
		detail []string
	}{
		{"a tree-wide file is broken", `{"id":"qwen"}`, []func(*testHost){func(h *testHost) { h.write(h.config, "config.toml", "default_prot = 1\n") }},
			409, "config_broken", []string{"config.toml", "default_prot"}},
		{"no such entry", `{"id":"qwn","picks":{"quant":"q9"}}`, nil, 404, "unknown_entry", []string{`"qwn"`}},
		{"the entry's file is broken", `{"id":"gemma"}`, []func(*testHost){func(h *testHost) {
			h.write(h.config, "models/gemma.toml", "backend = \"llama\"\nrepo = \"org/G-GGUF\"\nport = \"x\"\n")
		}}, 409, "entry_broken", []string{"gemma.toml", "port"}},
		{"a choice that is not there", `{"id":"qwen","picks":{"qunt":"full"}}`, []func(*testHost){running(nil)}, 400, "unknown_choice", []string{"qunt", "quant, effort"}},
		{"an option that is not there", `{"id":"qwen","picks":{"quant":"q9"}}`, []func(*testHost){running(nil)}, 400, "unknown_choice", []string{"q9", "full, small"}},
		{"running as asked", `{"id":"qwen"}`, []func(*testHost){running(config.Selection{"quant": "full", "effort": "high"}), noTool}, 409, "already_running", []string{"pid 4242"}},
		{"running as something else", `{"id":"qwen"}`, []func(*testHost){running(config.Selection{"quant": "full", "effort": "xhigh"}), noTool}, 409, "running_other_picks", []string{"pid 4242"}},
		{"no tool", `{"id":"qwen"}`, []func(*testHost){noTool, noModel, otherOnThePort}, 409, "tool_missing", []string{"llama-server", "install llama.cpp"}},
		{"the entry's own program is not there", `{"id":"qwen"}`, []func(*testHost){ownProgramGone, noModel, otherOnThePort}, 409, "tool_missing",
			[]string{"/nowhere/llama-server", "no such file", "qwen.toml"}},
		{"nothing cached", `{"id":"qwen"}`, []func(*testHost){noModel, otherOnThePort}, 409, "not_cached", []string{modelRepo + ":Q8_0", "`cria start qwen`"}},
		{"the pick's quant is not cached", `{"id":"qwen","picks":{"quant":"small"}}`, []func(*testHost){otherOnThePort}, 409, "not_cached", []string{modelRepo + ":Q4_K_M"}},
		{"another entry on the port", `{"id":"qwen"}`, []func(*testHost){otherOnThePort}, 409, "port_busy", []string{"8080", "gemma"}},
		{"the router on the port", `{"id":"qwen"}`, []func(*testHost){func(h *testHost) {
			record := h.record(func(r *serve.Record) {
				r.EntryID, r.Backend, r.Repo, r.Quant, r.Preset, r.Port, r.PID = "router", config.BackendRouter, "", "", "/state/preset.ini", 8080, 777
			})
			h.move(record, "engines/router/server.json")
		}}, 409, "refused", []string{"router", "`cria router stop`"}},
		{"a stranger on the port", `{"id":"qwen"}`, []func(*testHost){func(h *testHost) {
			h.processes.alive[9001] = procs.Identity{Command: "python -m http.server 8080"}
			h.processes.listening = map[int][]int{8080: {9001}}
		}}, 409, "port_foreign", []string{"pid 9001", "python -m http.server 8080", "/Users/u/models"}},
		{"the cache cannot be read", `{"id":"qwen"}`, []func(*testHost){func(h *testHost) {
			h.Cache = func() (*hubcache.Cache, error) { return nil, errors.New("permission denied") }
		}}, 500, "internal", []string{"permission denied"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, servers := startable(t)
			for _, change := range test.host {
				change(h)
			}

			status, answered := h.post("/v1/start", test.body)

			if status != test.status || answered["error"] != test.code {
				t.Fatalf("answered %d %v, want %d %s", status, answered, test.status, test.code)
			}
			for _, want := range test.detail {
				if !strings.Contains(answered["detail"].(string), want) {
					t.Errorf("the detail is %q, want %q in it", answered["detail"], want)
				}
			}
			if servers.started.Load() != 0 {
				t.Error("a refused start was begun")
			}
			if line := h.out.String(); strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, ": "+test.code+"\n") || strings.Contains(line, "{") {
				t.Errorf("the listener wrote %q, want one line ending in the code", line)
			}
		})
	}
}

// move puts a record a test wrote under the entries where the router's lives.
func (h *testHost) move(record serve.Record, name string) {
	h.t.Helper()
	target := filepath.Join(h.state, name)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(h.state, "servers", record.EntryID+".json"), target); err != nil {
		h.t.Fatal(err)
	}
}

// The entry's own record being unreadable refuses the start, whose server it
// could orphan; a start that failed at the spawn or after it is this host's
// failure.
func TestAStartTheLifecycleTurnsDown(t *testing.T) {
	t.Run("its record is unreadable", func(t *testing.T) {
		h, servers := startable(t)
		path := h.write(h.state, "servers/qwen.json", "not json")
		// Its server is alive all the same, on the port the start asks for.
		h.processes.alive[4242] = procs.Identity{Command: "/opt/llama-server --port 8080"}
		h.processes.listening = map[int][]int{8080: {4242}}

		status, answered := h.post("/v1/start", `{"id":"qwen"}`)

		if status != http.StatusConflict || answered["error"] != "refused" || !strings.Contains(answered["detail"].(string), path) {
			t.Errorf("answered %d %v, want refused naming %s", status, answered, path)
		}
		if servers.started.Load() != 0 {
			t.Error("a start over an unreadable record was begun")
		}
	})
	t.Run("something out of sight kept the port", func(t *testing.T) {
		h, servers := startable(t)
		servers.start = func(config.Entry, config.Selection) (serve.Record, error) {
			return serve.Record{}, &serve.StartRefusal{Port: 8080, Unseen: &serve.Unseen{Within: time.Minute, Script: serve.Record{EntryID: "qwen"}}}
		}

		status, answered := h.post("/v1/start", `{"id":"qwen"}`)

		if status != http.StatusConflict || answered["error"] != "refused" || !strings.Contains(answered["detail"].(string), "8080") {
			t.Errorf("answered %d %v, want refused naming the port", status, answered)
		}
	})
	t.Run("... and its script could not be ended", func(t *testing.T) {
		h, servers := startable(t)
		servers.start = func(config.Entry, config.Selection) (serve.Record, error) {
			return serve.Record{}, &serve.StartRefusal{Port: 8080, Unseen: &serve.Unseen{Within: time.Minute, EndErr: errors.New("pid 4242 is still running")}}
		}

		status, answered := h.post("/v1/start", `{"id":"qwen"}`)

		if status != http.StatusInternalServerError || answered["error"] != "internal" || !strings.Contains(answered["detail"].(string), "pid 4242") {
			t.Errorf("answered %d %v, want internal with the reason", status, answered)
		}
	})
	t.Run("the spawn failed", func(t *testing.T) {
		h, servers := startable(t)
		servers.start = func(config.Entry, config.Selection) (serve.Record, error) {
			return serve.Record{}, errors.New("cannot start qwen: exec format error")
		}

		status, answered := h.post("/v1/start", `{"id":"qwen"}`)

		if status != http.StatusInternalServerError || answered["error"] != "internal" || !strings.Contains(answered["detail"].(string), "exec format error") {
			t.Errorf("answered %d %v, want internal with the reason", status, answered)
		}
	})
}

// scriptModel is a script entry served by the program at path.
func (h *testHost) scriptModel(repo string) {
	h.t.Helper()
	program := h.write(h.t.TempDir(), "serve-cluster", "#!/bin/sh\necho fake 1.0\n")
	if err := os.Chmod(program, 0o755); err != nil {
		h.t.Fatal(err)
	}
	h.write(h.config, "models/cluster.toml", fmt.Sprintf("backend = \"script\"\nprogram = %q\nrepo = %q\nport = 8080\n", program, repo))
}

// A script entry starts from here like any other, and like any other only when its
// model is whole in this host's cache.
func TestAScriptEntrysModelHasToBeCached(t *testing.T) {
	h, lifecycle := startable(t)
	h.scriptModel("org/Cluster-FP8")

	status, answered := h.post("/v1/start", `{"id":"cluster"}`)
	if status != http.StatusConflict || answered["error"] != "not_cached" || !strings.Contains(answered["detail"].(string), "org/Cluster-FP8") {
		t.Errorf("with nothing cached it answered %d %v, want not_cached naming the model", status, answered)
	}
	if lifecycle.started.Load() != 0 {
		t.Error("a start was begun whose model is not there")
	}

	h.cached("org/Cluster-FP8", "model.safetensors", modelBlob, "the weights")
	if status, answered = h.post("/v1/start", `{"id":"cluster"}`); status != http.StatusOK || answered["entry"] != "cluster" {
		t.Errorf("with the model whole it answered %d %v, want the start", status, answered)
	}
}

// killed is the stop's own answer, and a stop that killed and still failed says what
// the kill may have left.
func TestAStopSaysWhetherItKilled(t *testing.T) {
	for _, killed := range []bool{true, false} {
		h, lifecycle := startable(t)
		h.record(func(r *serve.Record) { r.EntryID, r.Backend, r.Quant = "cluster", config.BackendScript, "" })
		lifecycle.stop = func(serve.Record) (bool, error) { return killed, nil }

		status, answered := h.post("/v1/stop", `{"id":"cluster"}`)

		if want := map[string]any{"entry": "cluster", "killed": killed}; status != http.StatusOK || !reflect.DeepEqual(answered, want) {
			t.Errorf("answered %d %v, want %v", status, answered, want)
		}
	}

	h, lifecycle := startable(t)
	h.record(func(r *serve.Record) { r.EntryID, r.Backend, r.Quant = "cluster", config.BackendScript, "" })
	lifecycle.stop = func(serve.Record) (bool, error) { return true, errors.New("pid 4242 is still running") }
	status, answered := h.post("/v1/stop", `{"id":"cluster"}`)
	detail, _ := answered["detail"].(string)
	if status != http.StatusInternalServerError || !strings.Contains(detail, "pid 4242") || !strings.Contains(detail, "may still be running") {
		t.Errorf("a stop that failed after its kill answered %d %v, want both said", status, answered)
	}
}

// A stop acts on the entry's live server and on nothing else, and never reads
// the tree.
func TestAStopActsOnALiveServerAlone(t *testing.T) {
	for _, test := range []struct {
		name    string
		body    string
		host    func(*testHost, *driven)
		status  int
		code    string
		detail  string
		stopped int32
	}{
		{name: "a live entry, its tree broken", body: `{"id":"qwen"}`, host: func(h *testHost, _ *driven) {
			h.record(nil)
			h.write(h.config, "config.toml", "not toml at all")
		}, status: 200, stopped: 1},
		{name: "an entry that is not running", body: `{"id":"qwen"}`, status: 409, code: "not_running"},
		{name: "an id nothing declares", body: `{"id":"nobody"}`, status: 409, code: "not_running", detail: `"nobody"`},
		{name: "a crashed entry", body: `{"id":"qwen"}`, host: func(h *testHost, _ *driven) {
			delete(h.processes.alive, h.record(nil).PID)
		}, status: 409, code: "not_running"},
		{name: "the router", body: `{"id":"router"}`, host: func(h *testHost, _ *driven) {
			h.move(h.record(func(r *serve.Record) {
				r.EntryID, r.Backend, r.Repo, r.Quant, r.Preset = "router", config.BackendRouter, "", "", "/state/preset.ini"
			}), "engines/router/server.json")
		}, status: 409, code: "not_running"},
		{name: "an unreadable record", body: `{"id":"qwen"}`, host: func(h *testHost, _ *driven) {
			h.write(h.state, "servers/qwen.json", "not json")
		}, status: 409, code: "refused", detail: "servers/qwen.json"},
		{name: "a server that survives", body: `{"id":"qwen"}`, host: func(h *testHost, d *driven) {
			h.record(nil)
			d.stop = func(serve.Record) (bool, error) {
				return true, errors.New("qwen did not exit: pid 4242 is still running")
			}
		}, status: 500, code: "internal", detail: "pid 4242", stopped: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, servers := startable(t)
			if test.host != nil {
				test.host(h, servers)
			}
			records, _ := filepath.Glob(filepath.Join(h.state, "servers", "*"))

			status, answered := h.post("/v1/stop", test.body)

			if code, _ := answered["error"].(string); status != test.status || code != test.code {
				t.Fatalf("answered %d %v, want %d %s", status, answered, test.status, test.code)
			}
			if detail, _ := answered["detail"].(string); !strings.Contains(detail, test.detail) {
				t.Errorf("the detail is %q, want %q in it", detail, test.detail)
			}
			if servers.stopped.Load() != test.stopped {
				t.Errorf("%d servers were stopped, want %d", servers.stopped.Load(), test.stopped)
			}
			if left, _ := filepath.Glob(filepath.Join(h.state, "servers", "*")); !reflect.DeepEqual(left, records) {
				t.Errorf("the records are %q after it, want %q", left, records)
			}
			if strings.Count(h.out.String(), "\n") != 1 {
				t.Errorf("the listener wrote %q, want one line", h.out)
			}
		})
	}
}

// A body that is not what the contract spells is refused, and none of it is
// written down.
func TestABodyTheContractDoesNotSpellIsRefused(t *testing.T) {
	for path, bodies := range map[string]map[string]string{
		"/v1/start": {
			"empty": "", "not JSON": "id=qwen", "an array": `["qwen"]`, "null": "null", "two documents": `{"id":"qwen"} {"id":"qwen"}`,
			"no id": `{"picks":{}}`, "an empty id": `{"id":""}`, "a null id": `{"id":null}`, "an id that is a number": `{"id":7}`,
			"an unknown key": `{"id":"qwen","port":9000}`, "a key in another case": `{"ID":"qwen"}`, "a second key in another case": `{"id":"qwen","Picks":{}}`,
			"the id twice": `{"id":"qwen","id":"qwen"}`, "the id twice, once escaped": `{"id":"qwen","\u0069d":"qwen"}`,
			"a choice picked twice": `{"id":"qwen","picks":{"quant":"full","quant":"full"}}`,
			"cut short":             `{"id":"qwen"`, "a comma too many": `{"id":"qwen",}`, "no comma": `{"id":"qwen" "picks":{}}`, "a key that is a number": `{1:"qwen"}`,
			"picks that are a list": `{"id":"qwen","picks":["full"]}`, "a pick that is a number": `{"id":"qwen","picks":{"quant":8}}`,
			"a pick that is null": `{"id":"qwen","picks":{"quant":null}}`, "too long": `{"id":"` + strings.Repeat("q", changeLimit) + `"}`,
		},
		"/v1/stop": {"empty": "", "no id": "{}", "a start's key": `{"id":"qwen","picks":{}}`},
	} {
		for name, body := range bodies {
			t.Run(path+" "+name, func(t *testing.T) {
				h, servers := startable(t)
				h.record(nil)

				status, answered := h.post(path, body)

				if status != http.StatusBadRequest || answered["error"] != "bad_request" || answered["detail"] == "" {
					t.Errorf("answered %d %v, want 400 bad_request", status, answered)
				}
				if servers.started.Load()+servers.stopped.Load() != 0 {
					t.Error("a refused body changed something")
				}
				line := h.out.String()
				if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, ": bad_request\n") || strings.Contains(line, "qwen") {
					t.Errorf("the listener wrote %q, want one line without the body", line)
				}
			})
		}
	}
}

// An id is the caller's text: it cannot forge a line, and cannot put the token
// on the output.
func TestAnIDIsWrittenSafely(t *testing.T) {
	h, _ := startable(t)

	h.post("/v1/stop", `{"id":"a\nb"}`)
	h.post("/v1/start", `{"id":"x`+testToken+`"}`)

	if said := h.out.String(); strings.Count(said, "\n") != 2 || strings.Contains(said, testToken) {
		t.Errorf("the listener wrote %q, want two lines without the token", said)
	}
}

// One changing request at a time: a start that arrives while a stop is in hand
// is begun after it, and a status asked meanwhile is answered at once.
func TestAStartWaitsForTheStopInHand(t *testing.T) {
	h, lifecycle := startable(t)
	h.record(func(r *serve.Record) { r.EntryID, r.PID = "gemma", 4343 })
	stopping, release := make(chan struct{}), make(chan struct{})
	var inHand, overlapped atomic.Int32
	enter := func() {
		if inHand.Add(1) > 1 {
			overlapped.Add(1)
		}
	}
	lifecycle.stop = func(serve.Record) (bool, error) {
		enter()
		defer inHand.Add(-1)
		close(stopping)
		<-release
		return false, nil
	}
	lifecycle.start = func(entry config.Entry, selection config.Selection) (serve.Record, error) {
		enter()
		defer inHand.Add(-1)
		return launched(entry, selection)
	}
	handler, queued := queueing(h)
	address, end := serving(t, handler)
	defer end()

	var asking sync.WaitGroup
	ask := func(path, body string) {
		if status, document := over(t, address, http.MethodPost, path, body); status != http.StatusOK {
			t.Errorf("%s answered %d %v", path, status, document)
		}
	}
	asking.Go(func() { ask("/v1/stop", `{"id":"gemma"}`) })
	<-stopping
	asking.Go(func() { ask("/v1/start", `{"id":"qwen"}`) })

	<-queued
	if status, _ := over(t, address, http.MethodGet, "/v1/status", ""); status != http.StatusOK {
		t.Errorf("a status asked meanwhile answered %d", status)
	}
	if lifecycle.started.Load() != 0 {
		t.Error("the start was begun with the stop still in hand")
	}
	close(release)
	asking.Wait()

	lines := strings.Split(h.out.String(), "\n")
	if len(lines) != 3 || !strings.HasSuffix(lines[0], `stop "gemma": stopped`) || !strings.HasSuffix(lines[1], `start "qwen": started`) {
		t.Errorf("the listener wrote %q, want the stop's line and then the start's", lines)
	}
	if overlapped.Load() != 0 {
		t.Error("the two ran at once")
	}
}

// over asks a listening listener, over its socket.
func over(t *testing.T, address, method, path, body string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequest(method, "http://"+address+path, strings.NewReader(body))
	if err != nil {
		t.Error(err)
		return 0, nil
	}
	response, err := http.DefaultClient.Do(authorized(request))
	if err != nil {
		t.Errorf("%s %s: %v", method, path, err)
		return 0, nil
	}
	defer response.Body.Close()
	var document map[string]any
	if err := json.NewDecoder(response.Body).Decode(&document); err != nil {
		t.Errorf("%s %s answered no document: %v", method, path, err)
	}
	return response.StatusCode, document
}

// blocked is a lifecycle with a stop of gemma in hand until release is closed.
func blocked(t *testing.T) (h *testHost, lifecycle *driven, stopping, release chan struct{}) {
	t.Helper()
	h, lifecycle = startable(t)
	h.record(func(r *serve.Record) { r.EntryID, r.PID = "gemma", 4343 })
	stopping, release = make(chan struct{}), make(chan struct{})
	lifecycle.stop = func(serve.Record) (bool, error) {
		close(stopping)
		<-release
		return false, nil
	}
	return h, lifecycle, stopping, release
}

// queueing is the host's listener, telling of each request that waits its turn.
func queueing(h *testHost) (http.Handler, chan struct{}) {
	handler, queued := Handler(h.Host).(*listener), make(chan struct{}, 1)
	handler.waiting = func() { queued <- struct{}{} }
	return handler, queued
}

// eventually waits for what another goroutine is about to make true.
func eventually(t *testing.T, what string, holds func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !holds(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s never happened", what)
		}
	}
}

// A coordinator that gave up while its start waited does not get a model started
// later; one that gave up on the request in hand does not cut it off.
func TestAWaitingRequestWhoseClientHasGoneIsDropped(t *testing.T) {
	h, lifecycle, stopping, release := blocked(t)
	handler, queued := queueing(h)
	address, end := serving(t, handler)
	defer end()

	give := func(path, body string) (giveUp context.CancelFunc, gaveUp chan struct{}) {
		ctx, giveUp := context.WithCancel(context.Background())
		gaveUp = make(chan struct{})
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+address+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			defer close(gaveUp)
			if response, err := http.DefaultClient.Do(authorized(request)); err == nil {
				response.Body.Close()
			}
		}()
		return giveUp, gaveUp
	}
	leaveStop, leftStop := give("/v1/stop", `{"id":"gemma"}`)
	<-stopping
	leaveStart, leftStart := give("/v1/start", `{"id":"qwen"}`)
	<-queued
	leaveStart()
	leaveStop()
	<-leftStart
	<-leftStop

	eventually(t, "dropping the start", func() bool { return strings.Contains(h.out.String(), `start "qwen": dropped`) })
	close(release)
	eventually(t, "finishing the stop", func() bool { return strings.Contains(h.out.String(), `stop "gemma": stopped`) })

	if lifecycle.started.Load() != 0 {
		t.Error("a start nobody was waiting for was begun")
	}
}

// Waiting longer than a client is given to send its request is not the client
// having gone.
func TestAWaitOutlastsTheTimeToSendARequest(t *testing.T) {
	h, _, stopping, release := blocked(t)
	handler, queued := queueing(h)
	server := httptest.NewUnstartedServer(handler)
	server.Config.ReadTimeout = 100 * time.Millisecond
	server.Start()
	defer server.Close()
	address := strings.TrimPrefix(server.URL, "http://")

	var asking sync.WaitGroup
	asking.Go(func() { over(t, address, http.MethodPost, "/v1/stop", `{"id":"gemma"}`) })
	<-stopping
	asking.Go(func() {
		if status, answered := over(t, address, http.MethodPost, "/v1/start", `{"id":"qwen"}`); status != http.StatusOK {
			t.Errorf("the start that waited answered %d %v, want it started", status, answered)
		}
	})
	<-queued
	time.Sleep(4 * server.Config.ReadTimeout) // the wait this test is about
	close(release)
	asking.Wait()
}

// Told to stop, the listener finishes the request in hand and begins no other.
func TestAListenerToldToStopBeginsNothingElse(t *testing.T) {
	h, lifecycle, stopping, release := blocked(t)
	handler, queued := queueing(h)
	address, end := serving(t, handler)

	var asking sync.WaitGroup
	asking.Go(func() {
		if status, answered := over(t, address, http.MethodPost, "/v1/stop", `{"id":"gemma"}`); status != http.StatusOK {
			t.Errorf("the stop in hand answered %d %v, want it finished", status, answered)
		}
	})
	<-stopping
	asking.Go(func() {
		if status, answered := over(t, address, http.MethodPost, "/v1/start", `{"id":"qwen"}`); status != http.StatusConflict || answered["error"] != "refused" {
			t.Errorf("the start that waited answered %d %v, want it refused", status, answered)
		}
	})
	<-queued

	ended := make(chan struct{})
	go func() { defer close(ended); end() }()
	eventually(t, "dropping the start", func() bool { return strings.Contains(h.out.String(), `start "qwen": dropped`) })
	close(release)
	asking.Wait()
	<-ended
	if lifecycle.started.Load() != 0 {
		t.Error("a start was begun after the listener was told to stop")
	}
}
