package remote

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"cria/internal/config"
	"cria/internal/hubcache"
	"cria/internal/picks"
	"cria/internal/procs"
	"cria/internal/serve"
	"cria/internal/tools"
)

// The host these tests answer from is real but for its process table: a config
// tree, a state root and a hub cache in temp directories, the real lifecycle
// over them, and local listeners standing in for the model servers.

const (
	testToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	modelRepo = "org/Qwen4-35B-GGUF"
	modelFile = "Qwen4-35B-Q8_0.gguf"
	modelBlob = "3f227079003add2511437e5b1e94812e363385225bf6a9b47b0054a72bc8b01e"
	revision  = "9f2c0d1e9f2c0d1e9f2c0d1e9f2c0d1e9f2c0d1e"
)

// fakeProcesses is the process table: the pids that exist, what each runs, and
// who listens on which port.
type fakeProcesses struct {
	alive     map[int]procs.Identity
	listening map[int][]int
}

func (p *fakeProcesses) Identify(pid int) (procs.Identity, bool, error) {
	identity, found := p.alive[pid]
	return identity, found, nil
}
func (p *fakeProcesses) Stats(int) (procs.Stats, bool, error) {
	return procs.Stats{RSSBytes: 431288320, CPUPercent: 0.3}, true, nil
}
func (p *fakeProcesses) Servers() ([]procs.Process, error)    { panic("the listener scans for no server") }
func (p *fakeProcesses) WorkingDir(int) (string, bool, error) { return "/Users/u/models", true, nil }
func (p *fakeProcesses) Listeners(port int) ([]int, error)    { return p.listening[port], nil }
func (p *fakeProcesses) TerminateGroup(int) error             { panic("no server is signalled here") }
func (p *fakeProcesses) KillGroup(int) error                  { panic("no server is signalled here") }
func (p *fakeProcesses) Kill(int) error                       { panic("no server is signalled here") }

// testHost is one host under test.
type testHost struct {
	t         *testing.T
	state     string // the state root
	config    string // the config tree
	cache     string // the hub cache
	processes *fakeProcesses
	out       *lockedBuffer
	Host
}

// lockedBuffer is the listener's output, read while requests may still write it.
type lockedBuffer struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

func newTestHost(t *testing.T) *testHost {
	t.Helper()
	h := &testHost{
		t: t, state: t.TempDir(), config: t.TempDir(), cache: t.TempDir(),
		processes: &fakeProcesses{alive: map[int]procs.Identity{}},
		out:       &lockedBuffer{},
	}
	h.Host = Host{
		Version:     "9.9.9-test",
		MemoryBytes: 256 << 30,
		Token:       testToken,
		Servers:     serve.New(h.state, h.processes),
		Tree:        func() (*config.Tree, error) { return config.Load(h.config) },
		Picks:       func() (picks.Picks, error) { return picks.Load(h.state) },
		Cache:       func() (*hubcache.Cache, error) { return hubcache.Read(h.cache) },
		Tools:       func(config.Settings) tools.Report { return tools.Report{} },
		Out:         h.out,
	}
	return h
}

// write puts one file under one of the host's roots.
func (h *testHost) write(root, name, content string) string {
	h.t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.t.Fatalf("making room for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		h.t.Fatalf("writing %s: %v", path, err)
	}
	return path
}

// cached puts one whole file of a repo in the hub cache, as huggingface_hub
// lands it: bytes under their hash, and a revision naming them.
func (h *testHost) cached(repo, file, blob, content string) {
	h.t.Helper()
	dir := "models--" + strings.ReplaceAll(repo, "/", "--")
	target := h.write(h.cache, filepath.Join(dir, "blobs", blob), content)
	h.write(h.cache, filepath.Join(dir, "refs", "main"), revision)
	link := filepath.Join(h.cache, dir, "snapshots", revision, file)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		h.t.Fatalf("making the snapshot: %v", err)
	}
	if err := os.Symlink(target, link); err != nil {
		h.t.Fatalf("linking %s: %v", link, err)
	}
}

// record writes down a server as a launch would have, its process alive.
func (h *testHost) record(change func(*serve.Record)) serve.Record {
	h.t.Helper()
	record := serve.Record{
		EntryID:        "qwen",
		Backend:        config.BackendLlama,
		Repo:           modelRepo,
		Quant:          "Q8_0",
		Host:           "127.0.0.1",
		Port:           1, // nothing answers here; a test that serves says where
		PID:            4242,
		Identity:       procs.Identity{Command: "/opt/llama-server --port 8080", StartedAt: "Tue Dec 22 18:04:11 2026"},
		Command:        []string{"/opt/llama-server", "--port", "8080"},
		LogPath:        filepath.Join(h.state, "logs", "qwen.log"),
		LaunchedAt:     time.Date(2026, 12, 22, 20, 4, 11, 0, time.FixedZone("EET", 2*60*60)),
		BackendVersion: "version: 9000 (abc)",
	}
	if change != nil {
		change(&record)
	}
	data, err := json.Marshal(record)
	if err != nil {
		h.t.Fatalf("encoding the record: %v", err)
	}
	h.write(h.state, filepath.Join("servers", record.EntryID+".json"), string(data))
	h.processes.alive[record.PID] = record.Identity
	return record
}

// ask sends one request to the host's listener with its token, and returns the
// status and the decoded document.
func (h *testHost) ask(method, path string) (int, map[string]any) {
	h.t.Helper()
	request := httptest.NewRequest(method, path, nil)
	request.Header.Set("Authorization", "Bearer "+testToken)
	return h.send(request)
}

func (h *testHost) send(request *http.Request) (int, map[string]any) {
	h.t.Helper()
	answered := httptest.NewRecorder()
	Handler(h.Host).ServeHTTP(answered, request)
	if kind := answered.Header().Get("Content-Type"); kind != "application/json" {
		h.t.Errorf("%s %s answered as %q, want JSON", request.Method, request.URL.Path, kind)
	}
	var document map[string]any
	if err := json.Unmarshal(answered.Body.Bytes(), &document); err != nil {
		h.t.Fatalf("%s %s answered %q, which is not a JSON object: %v", request.Method, request.URL.Path, answered.Body, err)
	}
	return answered.Code, document
}

// modelServer stands in for a llama-server: healthy, listing one model, with the
// slots a test gives it.
func modelServer(t *testing.T, slots string) (host string, port int) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"org/Qwen4-35B-GGUF:Q8_0"},{"id":"qwen"}]}`))
		case "/slots":
			if slots == "" {
				w.WriteHeader(http.StatusNotImplemented)
				return
			}
			_, _ = w.Write([]byte(slots))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return addressOf(t, server.URL)
}

func addressOf(t *testing.T, address string) (string, int) {
	t.Helper()
	parsed, err := url.Parse(address)
	if err != nil {
		t.Fatalf("parsing %s: %v", address, err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("the port of %s: %v", address, err)
	}
	return parsed.Hostname(), port
}

// asJSON is a document a test spells by hand, decoded the way an answer is.
func asJSON(t *testing.T, text string) map[string]any {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal([]byte(text), &document); err != nil {
		t.Fatalf("the expected document is not JSON: %v\n%s", err, text)
	}
	return document
}

// inFull prints a document for a failure.
func inFull(document any) string {
	text, _ := json.MarshalIndent(document, "", "  ")
	return string(text)
}
