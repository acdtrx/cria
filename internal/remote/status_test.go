package remote

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cria/internal/config"
	"cria/internal/hubcache"
	"cria/internal/procs"
	"cria/internal/serve"
)

const idleSlots = `[{"id":0,"is_processing":false},{"id":1,"is_processing":false}]`

// servers is the servers of a status, in the order it lists them.
func servers(t *testing.T, document map[string]any) []map[string]any {
	t.Helper()
	listed, ok := document["servers"].([]any)
	if !ok {
		t.Fatalf("the status lists no servers:\n%s", inFull(document))
	}
	found := make([]map[string]any, len(listed))
	for i := range listed {
		found[i] = listed[i].(map[string]any)
	}
	return found
}

// The whole document of one live server, key for key (docs/specs/REMOTE.md, GET
// /v1/status): the keys `cria status --json` has, and the ones the listener adds.
func TestStatusIsTheDocumentTheContractSpells(t *testing.T) {
	h := newTestHost(t)
	h.cached(modelRepo, modelFile, modelBlob, "the weights")
	address, port := modelServer(t, idleSlots)
	record := h.record(func(r *serve.Record) {
		r.Host, r.Port = address, port
		r.Selection = config.Selection{"effort": "xhigh", "context": "128k"}
		r.Client = map[string]any{"context_window": 131072, "levels": []string{"high"}}
	})
	h.write(h.state, "logs/qwen.log", "main: server is listening\n")

	status, document := h.ask(http.MethodGet, "/v1/status")

	if status != http.StatusOK {
		t.Fatalf("answered %d:\n%s", status, inFull(document))
	}
	uptime, ok := servers(t, document)[0]["uptime_seconds"].(float64)
	if !ok || uptime == 0 {
		t.Errorf("uptime_seconds is %v, want how long the server has run", uptime)
	}
	name, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	want := asJSON(t, fmt.Sprintf(`{
		"cria": "9.9.9-test",
		"host": {"name": %q, "os": %q, "arch": %q, "memory_bytes": 274877906944},
		"servers": [{
			"entry": "qwen", "backend": "llama", "backend_version": "version: 9000 (abc)",
			"repo": "org/Qwen4-35B-GGUF", "quant": "Q8_0",
			"picks": {"effort": "xhigh", "context": "128k"},
			"client": {"context_window": 131072, "levels": ["high"]},
			"host": %q, "port": %d, "pid": 4242, "phase": "running",
			"launched_at": "2026-12-22T18:04:11Z",
			"uptime_seconds": 0, "rss_bytes": 431288320, "cpu_percent": 0.3,
			"health": {"url": "http://%[4]s:%[5]d/health", "green": true, "status": 200, "detail": "200 OK"},
			"progress": {"bytes": 0, "total": 0, "known": false, "reason": ""},
			"busy": "idle", "busy_detail": "",
			"endpoint": {"port": %[5]d, "base_path": "/v1", "api": "openai", "models": ["org/Qwen4-35B-GGUF:Q8_0", "qwen"], "models_detail": ""},
			"cache": {"revision": %[6]q, "whole": true, "files": [{"name": %[7]q, "bytes": 11, "oid": %[8]q}], "detail": ""},
			"command": ["/opt/llama-server", "--port", "8080"],
			"log": %[9]q, "log_tail": ""
		}],
		"broken": [], "router": null
	}`, name, runtime.GOOS, runtime.GOARCH, address, port, revision, modelFile, modelBlob, record.LogPath))
	servers(t, document)[0]["uptime_seconds"] = 0.0
	if !reflect.DeepEqual(document, want) {
		t.Errorf("the status is\n%s\nwant\n%s", inFull(document), inFull(want))
	}
}

// A script's server is one of the servers: what was launched, as its record has it,
// and what this host's cache holds of its model.
func TestStatusOfAScriptServer(t *testing.T) {
	h := newTestHost(t)
	h.cached("org/Cluster-FP8", "model.safetensors", modelBlob, "the weights")
	address, port := modelServer(t, "")
	h.record(func(r *serve.Record) {
		r.EntryID, r.Backend, r.Repo, r.Quant, r.Host, r.Port = "cluster", config.BackendScript, "org/Cluster-FP8", "", address, port
		r.BackendVersion = "vllm 0.12.0 on four nodes"
		r.Command = []string{"/home/u/serve-cluster", "--model", "org/Cluster-FP8", "--nodes", "4"}
		r.Selection = config.Selection{"nodes": "four"}
		r.Client = map[string]any{"context_window": 131072}
	})

	_, document := h.ask(http.MethodGet, "/v1/status")

	server := servers(t, document)[0]
	for key, want := range map[string]any{
		"backend":         "script",
		"backend_version": "vllm 0.12.0 on four nodes",
		"phase":           "running",
		"command":         []any{"/home/u/serve-cluster", "--model", "org/Cluster-FP8", "--nodes", "4"},
		"picks":           map[string]any{"nodes": "four"},
		"client":          map[string]any{"context_window": 131072.0},
		"busy":            "unverifiable",
		"cache": map[string]any{"revision": revision, "whole": true, "detail": "",
			"files": []any{map[string]any{"name": "model.safetensors", "bytes": 11.0, "oid": modelBlob}}},
	} {
		if !reflect.DeepEqual(server[key], want) {
			t.Errorf("%s is %v, want %v", key, server[key], want)
		}
	}
}

// A host serving nothing answers the same shape, with nothing in it.
func TestStatusOfAnIdleHost(t *testing.T) {
	status, document := newTestHost(t).ask(http.MethodGet, "/v1/status")

	if status != http.StatusOK || len(servers(t, document)) != 0 {
		t.Errorf("answered %d:\n%s\nwant no servers", status, inFull(document))
	}
	for _, key := range []string{"cria", "host", "servers", "broken", "router"} {
		if _, present := document[key]; !present {
			t.Errorf("the status has no %q", key)
		}
	}
}

// Busy is what the server's own slots say, and unverifiable says why there is no
// answer.
func TestStatusSaysWhetherAServerIsBusy(t *testing.T) {
	for _, test := range []struct {
		name, slots, backend, want, detail string
	}{
		{name: "every slot free", slots: idleSlots, want: "idle"},
		{name: "one slot working", slots: `[{"is_processing":false},{"is_processing":true}]`, want: "busy"},
		{name: "the endpoint refused", slots: "", want: "unverifiable", detail: "501 Not Implemented"},
		{name: "an engine without the signal", slots: idleSlots, backend: "splash", want: "unverifiable", detail: "splash publishes no per-slot signal"},
		{name: "a script entry", slots: idleSlots, backend: "script", want: "unverifiable", detail: "a script entry publishes no per-slot signal"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newTestHost(t)
			h.cached(modelRepo, modelFile, modelBlob, "the weights")
			address, port := modelServer(t, test.slots)
			h.record(func(r *serve.Record) {
				r.Host, r.Port = address, port
				if test.backend != "" {
					r.Backend = config.Backend(test.backend)
					r.Identity.Command = "/opt/splash --port 8080"
					r.Command = []string{"/opt/splash", "--port", "8080"}
				}
				if r.Backend == config.BackendScript {
					r.Quant = "" // its model reference is the repo alone
				}
			})

			_, document := h.ask(http.MethodGet, "/v1/status")

			server := servers(t, document)[0]
			detail, _ := server["busy_detail"].(string)
			if server["busy"] != test.want || (test.detail == "") != (detail == "") || !strings.Contains(detail, test.detail) {
				t.Errorf("busy is %v (%q), want %s saying %q", server["busy"], detail, test.want, test.detail)
			}
		})
	}
}

// A server whose process is gone reads exited with the end of its log, and is
// asked nothing; what the cache holds for it is answered as for any other.
func TestStatusOfACrashedServerCarriesTheEndOfItsLog(t *testing.T) {
	h := newTestHost(t)
	h.cached(modelRepo, modelFile, modelBlob, "the weights")
	var asked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	defer server.Close()
	address, port := addressOf(t, server.URL)
	record := h.record(func(r *serve.Record) { r.Host, r.Port = address, port })
	delete(h.processes.alive, record.PID)
	var log strings.Builder
	for i := range 80 {
		fmt.Fprintf(&log, "line %d\n", i)
	}
	h.write(h.state, "logs/qwen.log", log.String())

	_, document := h.ask(http.MethodGet, "/v1/status")

	crashed := servers(t, document)[0]
	if crashed["phase"] != "exited" {
		t.Errorf("phase is %v, want exited", crashed["phase"])
	}
	tail := strings.Split(crashed["log_tail"].(string), "\n")
	if len(tail) != 50 || tail[0] != "line 30" || tail[49] != "line 79" {
		t.Errorf("log_tail is %d lines, %q…%q; want the last 50", len(tail), tail[0], tail[len(tail)-1])
	}
	if crashed["busy"] != "unverifiable" || crashed["busy_detail"] != hasExited {
		t.Errorf("busy is %v (%v), want unverifiable because it has exited", crashed["busy"], crashed["busy_detail"])
	}
	endpoint := crashed["endpoint"].(map[string]any)
	if models, ok := endpoint["models"].([]any); !ok || len(models) != 0 || endpoint["models_detail"] != hasExited {
		t.Errorf("the endpoint is %v, want no models because it has exited", endpoint)
	}
	if files := crashed["cache"].(map[string]any)["files"].([]any); len(files) != 1 {
		t.Errorf("cache.files is %v, want the model's one file", files)
	}
	if asked.Load() != 0 {
		t.Errorf("the port of a dead server was asked %d times, want never", asked.Load())
	}
}

func TestStatusOfACrashWhoseLogIsGoneStillAnswers(t *testing.T) {
	h := newTestHost(t)
	record := h.record(nil)
	delete(h.processes.alive, record.PID)

	status, document := h.ask(http.MethodGet, "/v1/status")

	if status != http.StatusOK || servers(t, document)[0]["log_tail"] != "" {
		t.Errorf("answered %d:\n%s\nwant an empty log_tail", status, inFull(document))
	}
}

// Servers that take the connection and never say a word cost a status their
// probes' bounds, side by side, and it answers for them all the same.
func TestStatusAnswersWhileServersHang(t *testing.T) {
	h := newTestHost(t)
	h.cached(modelRepo, modelFile, modelBlob, "the weights")
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	defer socket.Close() // nothing ever accepts: the kernel does, and that is all
	for i := range 4 {
		h.record(func(r *serve.Record) {
			r.EntryID = fmt.Sprintf("hung-%d", i)
			r.PID += i
			r.Port = socket.Addr().(*net.TCPAddr).Port
		})
	}

	began := time.Now()
	status, document := h.ask(http.MethodGet, "/v1/status")
	took := time.Since(began)

	if status != http.StatusOK {
		t.Fatalf("answered %d:\n%s", status, inFull(document))
	}
	if took > 6*time.Second {
		t.Errorf("answering took %s, want about one probe's bound for all four", took)
	}
	for _, server := range servers(t, document) {
		endpoint := server["endpoint"].(map[string]any)
		if server["phase"] != "starting" || server["busy"] != "unverifiable" ||
			!strings.Contains(server["busy_detail"].(string), "no answer within") ||
			!strings.Contains(endpoint["models_detail"].(string), "no answer within") {
			t.Errorf("a hung server reads\n%s\nwant it starting, with both details saying nothing answered", inFull(server))
		}
	}
}

// A cache that cannot be read costs the files and says why; what the server
// itself says stands, a server that has never answered green included.
func TestStatusStandsWithoutTheCache(t *testing.T) {
	h := newTestHost(t)
	h.Cache = func() (*hubcache.Cache, error) {
		return nil, errors.New("cannot read the hub cache: permission denied")
	}
	address, port := modelServer(t, idleSlots)
	h.record(func(r *serve.Record) { r.Host, r.Port = address, port })
	h.record(func(r *serve.Record) { r.EntryID, r.PID = "silent", 4343 })

	status, document := h.ask(http.MethodGet, "/v1/status")

	if status != http.StatusOK {
		t.Fatalf("answered %d:\n%s", status, inFull(document))
	}
	for i, phase := range []string{"running", "starting"} {
		server := servers(t, document)[i]
		cache := server["cache"].(map[string]any)
		if server["phase"] != phase {
			t.Errorf("%v is %v, want %s", server["entry"], server["phase"], phase)
		}
		if files, ok := cache["files"].([]any); !ok || len(files) != 0 || !strings.Contains(cache["detail"].(string), "permission denied") {
			t.Errorf("%v's cache is %v, want no files and the reason", server["entry"], cache)
		}
	}
}

// One status walks the cache once, however many servers it reports.
func TestStatusWalksTheCacheOnce(t *testing.T) {
	h := newTestHost(t)
	h.cached(modelRepo, modelFile, modelBlob, "the weights")
	var walks atomic.Int32
	read := h.Cache
	h.Cache = func() (*hubcache.Cache, error) { walks.Add(1); return read() }
	for i := range 3 {
		h.record(func(r *serve.Record) { r.EntryID = fmt.Sprintf("entry-%d", i); r.PID += i })
	}

	h.ask(http.MethodGet, "/v1/status")

	if walks.Load() != 1 {
		t.Errorf("the cache was walked %d times for one status, want once", walks.Load())
	}
}

// Where cria cannot name the files a server serves, the list is empty and says
// why.
func TestStatusSaysWhyTheCacheNamesNoFiles(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*serve.Record)
		detail string
	}{
		{"a GGUF repo with no quant", func(r *serve.Record) { r.Quant = "" }, "no quant"},
		{"a quant that is not there", func(r *serve.Record) { r.Quant = "Q2_K" }, "no whole file of " + modelRepo + ":Q2_K"},
		{"a repo that is not there", func(r *serve.Record) { r.Repo = "org/Other-GGUF" }, "nothing of org/Other-GGUF"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newTestHost(t)
			h.cached(modelRepo, modelFile, modelBlob, "the weights")
			record := h.record(test.change)
			delete(h.processes.alive, record.PID) // so nothing asks the Hub what it lacks

			_, document := h.ask(http.MethodGet, "/v1/status")

			cache := servers(t, document)[0]["cache"].(map[string]any)
			if files, ok := cache["files"].([]any); !ok || len(files) != 0 || !strings.Contains(cache["detail"].(string), test.detail) {
				t.Errorf("the cache is %v, want no files, saying %q", cache, test.detail)
			}
		})
	}
}

// A flat entry's server has no combination, so `picks` is absent, as in `cria
// status --json`; a record cria refuses is listed with its reason; and a record
// an older cria wrote has no version and no client table.
func TestStatusReportsFlatOldAndBrokenRecords(t *testing.T) {
	h := newTestHost(t)
	h.cached(modelRepo, modelFile, modelBlob, "the weights")
	h.record(func(r *serve.Record) { r.BackendVersion = "" })
	path := h.write(h.state, "servers/broken.json", `{"entry_id":"broken","surprise":1}`)

	_, document := h.ask(http.MethodGet, "/v1/status")

	server := servers(t, document)[0]
	if _, present := server["picks"]; present {
		t.Errorf("a flat entry's server has picks %v, want none", server["picks"])
	}
	if server["backend_version"] != "" {
		t.Errorf("backend_version is %v, want empty", server["backend_version"])
	}
	if client, ok := server["client"].(map[string]any); !ok || len(client) != 0 {
		t.Errorf("client is %v, want {}", server["client"])
	}
	broken := document["broken"].([]any)
	if len(broken) != 1 {
		t.Fatalf("broken is %v, want the one refused record", broken)
	}
	if refused := broken[0].(map[string]any); refused["entry"] != "broken" || refused["path"] != path || !strings.Contains(refused["error"].(string), "surprise") {
		t.Errorf("the refused record reads %v, want its entry, its file and the key", refused)
	}
}

// The listener remembers which servers have answered green for as long as it
// runs, which is what tells an unhealthy server from one still starting.
func TestAServerThatStoppedAnsweringReadsUnhealthy(t *testing.T) {
	h := newTestHost(t)
	h.cached(modelRepo, modelFile, modelBlob, "the weights")
	healthy := atomic.Bool{}
	healthy.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	address, port := addressOf(t, server.URL)
	h.record(func(r *serve.Record) { r.Host, r.Port = address, port })

	for _, want := range []string{"running", "unhealthy"} {
		_, document := h.ask(http.MethodGet, "/v1/status")
		if phase := servers(t, document)[0]["phase"]; phase != want {
			t.Errorf("phase is %v, want %s", phase, want)
		}
		healthy.Store(false)
	}
}

// routed is a host whose lifecycle also answers for a router.
type routed struct {
	Servers
	router serve.Record
}

func (r routed) RouterServer() (serve.Server, bool, error) {
	return serve.Server{Record: r.router, Live: true}, true, nil
}
func (r routed) RouterSnapshot(record serve.Record) (serve.Status, error) {
	return serve.Status{Record: record, Phase: serve.PhaseRunning}, nil
}
func (r routed) RouterChildren(serve.Record) serve.RouterChildren {
	return serve.RouterChildren{Children: []serve.RouterChild{{Model: "qwen", State: "loaded"}}}
}

// The router is reported as `cria status --json` reports it, its time in UTC.
func TestStatusReportsTheRouter(t *testing.T) {
	h := newTestHost(t)
	h.Servers = routed{h.Servers, serve.Record{
		EntryID: "router", Backend: config.BackendRouter, Preset: "/state/preset.ini", Port: 8081, PID: 99,
		LaunchedAt: time.Date(2026, 12, 22, 20, 4, 11, 0, time.FixedZone("EET", 2*60*60)),
	}}

	_, document := h.ask(http.MethodGet, "/v1/status")

	router, ok := document["router"].(map[string]any)
	if !ok {
		t.Fatalf("the status reports no router:\n%s", inFull(document))
	}
	if router["entry"] != "router" || router["phase"] != "running" || router["launched_at"] != "2026-12-22T18:04:11Z" || len(router["models"].([]any)) != 1 {
		t.Errorf("the router reads\n%s\nwant it running since 18:04:11 UTC with its one model", inFull(router))
	}
}

// A router record cria refuses costs the router and nothing else.
func TestAnUnreadableRouterRecordIsListedAsBroken(t *testing.T) {
	h := newTestHost(t)
	h.cached(modelRepo, modelFile, modelBlob, "the weights")
	h.record(nil)
	h.write(h.state, "servers/other.json", "not json")
	path := h.write(h.state, "engines/router/server.json", `{"entry_id":"router","surprise":1}`)

	status, document := h.ask(http.MethodGet, "/v1/status")

	if status != http.StatusOK || len(servers(t, document)) != 1 || document["router"] != nil {
		t.Fatalf("answered %d:\n%s\nwant the one server, and no router", status, inFull(document))
	}
	broken := document["broken"].([]any)
	if len(broken) != 2 {
		t.Fatalf("broken is %v, want both refused records", broken)
	}
	if refused := broken[1].(map[string]any); refused["entry"] != "router" || refused["path"] != path || !strings.Contains(refused["error"].(string), "surprise") {
		t.Errorf("the router's record reads %v, want its name, its file and the key", refused)
	}
}

// A process table that cannot be read is this host's failure and says so: every
// server would otherwise read as exited.
func TestAStatusThatCannotBeTakenIsInternal(t *testing.T) {
	h := newTestHost(t)
	h.record(nil)
	h.Servers = serve.New(h.state, unreadable{h.processes})

	status, document := h.ask(http.MethodGet, "/v1/status")

	if status != http.StatusInternalServerError || document["error"] != "internal" || !strings.Contains(document["detail"].(string), "ps did not answer") {
		t.Errorf("answered %d %v, want 500 internal with the reason", status, document)
	}
}

type unreadable struct{ procs.Host }

func (unreadable) Identify(int) (procs.Identity, bool, error) {
	return procs.Identity{}, false, errors.New("ps did not answer within 3s")
}

// The status answers on a host whose config tree is broken: it does not read it.
func TestStatusDoesNotReadTheTree(t *testing.T) {
	h := newTestHost(t)
	h.write(h.config, "config.toml", "default_prot = 8080\n")
	h.write(h.config, filepath.Join("models", "qwen.toml"), "not toml at all")

	if status, document := h.ask(http.MethodGet, "/v1/status"); status != http.StatusOK {
		t.Errorf("answered %d:\n%s\nwant a status", status, inFull(document))
	}
}
