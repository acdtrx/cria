package remote

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"cria/internal/hubcache"
)

// The whole document of a tree with an entry that has choices, a flat one and a
// broken one, key for key (docs/specs/REMOTE.md, GET /v1/entries). Each client
// table is as the file wrote it: the stored pick's is not laid over the entry's.
// So is the program, whether or not this host has it.
func TestEntriesIsTheDocumentTheContractSpells(t *testing.T) {
	h := newTestHost(t)
	h.cached(modelRepo, modelFile, modelBlob, "the weights")
	h.write(h.config, "config.toml", "default_port = 8080\n")
	h.write(h.config, "engines/llama.toml", "args = [\"--log-verbosity\", \"1\"]\n")
	h.write(h.config, "models/qwen.toml", `backend = "llama"
repo = "org/Qwen4-35B-GGUF"
quant = "Q8_0"
name = "Qwen4 35B"
host = "127.0.0.1"
args = ["--jinja", "-c", "4096"]
program = "/src/llama.cpp-pr/build/bin/llama-server"

[client]
context_window = 4096
reasoning = true
flag = "--effort"
levels = ["high", "xhigh"]

[[choice]]
name = "effort"
  [[choice.option]]
  name = "high"
  args = ["--effort", "high"]
  [[choice.option]]
  name = "xhigh"
  args = ["--effort", "xhigh"]
  client = { context_window = 2048, levels = ["xhigh"] }

[[choice]]
name = "quant"
  [[choice.option]]
  name = "as-is"
  [[choice.option]]
  name = "small"
  quant = "Q4_K_M"
  program = "/src/fork/llama-server"
  [[choice.option]]
  name = "same"
  quant = "Q8_0"
`)
	h.write(h.config, "models/plain.toml", "backend = \"splash\"\nrepo = \"org/Plain-MLX\"\nport = 8090\n")
	broken := h.write(h.config, "models/gemma.toml", "backend = \"llama\"\nrepo = \"org/Gemma-GGUF\"\nport = \"8080\"\n")
	h.write(h.state, "choices.json", `{"qwen": {"effort": "xhigh", "quant": "gone"}, "deleted": {"a": "b"}}`)

	status, document := h.ask(http.MethodGet, "/v1/entries")

	if status != http.StatusOK {
		t.Fatalf("answered %d:\n%s", status, inFull(document))
	}
	refused := document["broken"].([]any)
	if len(refused) != 1 {
		t.Fatalf("broken is %v, want the one refused file", refused)
	}
	if entry := refused[0].(map[string]any); entry["entry"] != "gemma" || entry["path"] != broken || !strings.Contains(entry["error"].(string), "port") {
		t.Errorf("the refused file reads %v, want its id, its path and the key", entry)
	}
	delete(document, "broken")
	want := asJSON(t, `{"entries": [
		{
			"id": "plain", "name": "plain", "backend": "splash", "repo": "org/Plain-MLX", "quant": "",
			"host": "0.0.0.0", "port": 8090, "args": [], "program": "", "client": {}, "choices": [],
			"models": [{"repo": "org/Plain-MLX", "quant": "", "cached": false, "bytes": 0}]
		},
		{
			"id": "qwen", "name": "Qwen4 35B", "backend": "llama", "repo": "org/Qwen4-35B-GGUF", "quant": "Q8_0",
			"host": "127.0.0.1", "port": 8080, "args": ["--jinja", "-c", "4096"],
			"program": "/src/llama.cpp-pr/build/bin/llama-server",
			"client": {"context_window": 4096, "reasoning": true, "flag": "--effort", "levels": ["high", "xhigh"]},
			"choices": [
				{"name": "effort", "default": "high", "pick": "xhigh", "options": [
					{"name": "high", "repo": "", "quant": "", "args": ["--effort", "high"], "program": "", "client": {}},
					{"name": "xhigh", "repo": "", "quant": "", "args": ["--effort", "xhigh"], "program": "", "client": {"context_window": 2048, "levels": ["xhigh"]}}
				]},
				{"name": "quant", "default": "as-is", "pick": "as-is", "options": [
					{"name": "as-is", "repo": "", "quant": "", "args": [], "program": "", "client": {}},
					{"name": "small", "repo": "", "quant": "Q4_K_M", "args": [], "program": "/src/fork/llama-server", "client": {}},
					{"name": "same", "repo": "", "quant": "Q8_0", "args": [], "program": "", "client": {}}
				]}
			],
			"models": [
				{"repo": "org/Qwen4-35B-GGUF", "quant": "Q8_0", "cached": true, "bytes": 11},
				{"repo": "org/Qwen4-35B-GGUF", "quant": "Q4_K_M", "cached": false, "bytes": 0}
			]
		}
	]}`)
	if !reflect.DeepEqual(document, want) {
		t.Errorf("the entries are\n%s\nwant\n%s", inFull(document), inFull(want))
	}
}

// Only what a start can reach is a model of the entry: its own quant is not one
// when every option replaces it, and a repo choice crosses with a quant choice.
func TestModelsAreTheReachableCombinations(t *testing.T) {
	h := newTestHost(t)
	h.write(h.config, "models/qwen.toml", `backend = "llama"
repo = "org/Base-GGUF"
quant = "Q2_K"
port = 8080

[[choice]]
name = "tune"
  [[choice.option]]
  name = "base"
  [[choice.option]]
  name = "coder"
  repo = "org/Coder-GGUF"

[[choice]]
name = "quant"
  [[choice.option]]
  name = "q4"
  quant = "Q4_K_M"
  [[choice.option]]
  name = "q8"
  quant = "Q8_0"
`)

	_, document := h.ask(http.MethodGet, "/v1/entries")

	var models []string
	for _, row := range document["entries"].([]any)[0].(map[string]any)["models"].([]any) {
		model := row.(map[string]any)
		models = append(models, model["repo"].(string)+":"+model["quant"].(string))
	}
	want := []string{"org/Base-GGUF:Q4_K_M", "org/Base-GGUF:Q8_0", "org/Coder-GGUF:Q4_K_M", "org/Coder-GGUF:Q8_0"}
	if !reflect.DeepEqual(models, want) {
		t.Errorf("the models are %q, want %q", models, want)
	}
}

// A model's size is its own files': another quant's unfinished download, and a
// copy a newer one superseded, are in the repo and are not it.
func TestAModelsBytesAreItsOwnFiles(t *testing.T) {
	const newer = "aaaa0d1e9f2c0d1e9f2c0d1e9f2c0d1e9f2c0d1e"
	h := newTestHost(t)
	h.cached(modelRepo, modelFile, modelBlob, "the weights as they were published first")
	h.cached("org/Whole-MLX", "model.safetensors", strings.Repeat("a", 64), "the first weights")
	for repo, file := range map[string]string{modelRepo: modelFile, "org/Whole-MLX": "model.safetensors"} {
		dir := filepath.Join(h.cache, "models--"+strings.ReplaceAll(repo, "/", "--"))
		blob := h.write(dir, "blobs/"+strings.Repeat("b", 64), "the weights")
		h.write(dir, "refs/main", newer)
		h.write(dir, "blobs/"+strings.Repeat("c", 64)+".incomplete", "somebody else's bytes, still landing")
		link := filepath.Join(dir, "snapshots", newer, file)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(blob, link); err != nil {
			t.Fatal(err)
		}
	}
	h.write(h.config, "models/gguf.toml", "backend = \"llama\"\nrepo = \"org/Qwen4-35B-GGUF\"\nquant = \"Q8_0\"\nport = 8080\n")
	h.write(h.config, "models/missing.toml", "backend = \"llama\"\nrepo = \"org/Qwen4-35B-GGUF\"\nquant = \"Q4_K_M\"\nport = 8080\n")
	h.write(h.config, "models/whole.toml", "backend = \"mlx\"\nrepo = \"org/Whole-MLX\"\nport = 8080\n")

	_, document := h.ask(http.MethodGet, "/v1/entries")

	want := map[string]float64{"gguf": 11, "missing": 0, "whole": 11}
	listed := document["entries"].([]any)
	if len(listed) != len(want) {
		t.Fatalf("the entries are\n%s\nwant three", inFull(document))
	}
	for _, row := range listed {
		entry := row.(map[string]any)
		if model := entry["models"].([]any)[0].(map[string]any); model["bytes"] != want[entry["id"].(string)] {
			t.Errorf("%v is %v bytes, want %v", entry["id"], model["bytes"], want[entry["id"].(string)])
		}
	}
}

func TestEntriesOfAnEmptyTree(t *testing.T) {
	status, document := newTestHost(t).ask(http.MethodGet, "/v1/entries")

	if want := asJSON(t, `{"entries": [], "broken": []}`); status != http.StatusOK || !reflect.DeepEqual(document, want) {
		t.Errorf("answered %d %v, want both lists, empty", status, document)
	}
}

// A tree-wide file cria refused is the author's to fix: the answer names the
// file and the key.
func TestEntriesOfABrokenTreeNameTheFileAndTheKey(t *testing.T) {
	for file, content := range map[string]string{
		"config.toml":        "default_prot = 8080\n",
		"engines/llama.toml": "arsg = []\n",
	} {
		t.Run(file, func(t *testing.T) {
			h := newTestHost(t)
			path := h.write(h.config, file, content)
			key, _, _ := strings.Cut(content, " ")

			status, document := h.ask(http.MethodGet, "/v1/entries")

			detail, _ := document["detail"].(string)
			if status != http.StatusConflict || document["error"] != "config_broken" || !strings.Contains(detail, path) || !strings.Contains(detail, key) {
				t.Errorf("answered %d %v, want 409 config_broken naming %s and %s", status, document, path, key)
			}
		})
	}
}

// A picks store cria cannot read is not a reason to refuse: the config defaults
// are what a start would then take.
func TestEntriesWithAnUnreadablePicksStoreShowTheDefaults(t *testing.T) {
	h := newTestHost(t)
	h.write(h.state, "choices.json", "not json")
	h.write(h.config, "models/qwen.toml", `backend = "llama"
repo = "org/Base-GGUF"
port = 8080
[[choice]]
name = "effort"
  [[choice.option]]
  name = "high"
  [[choice.option]]
  name = "low"
`)

	status, document := h.ask(http.MethodGet, "/v1/entries")

	if status != http.StatusOK {
		t.Fatalf("answered %d %v", status, document)
	}
	choice := document["entries"].([]any)[0].(map[string]any)["choices"].([]any)[0].(map[string]any)
	if choice["pick"] != "high" {
		t.Errorf("the pick is %v, want the default", choice["pick"])
	}
}

// Saying "not cached" of every model because the cache could not be read would
// be a lie, so the answer is that it could not be.
func TestEntriesWithoutTheCacheAreRefused(t *testing.T) {
	h := newTestHost(t)
	h.write(h.config, filepath.Join("models", "qwen.toml"), "backend = \"llama\"\nrepo = \"org/Base-GGUF\"\nport = 8080\n")
	h.Cache = func() (*hubcache.Cache, error) { return nil, errors.New("permission denied") }

	status, document := h.ask(http.MethodGet, "/v1/entries")

	if status != http.StatusInternalServerError || document["error"] != "internal" || document["detail"] != "permission denied" {
		t.Errorf("answered %d %v, want 500 internal with the reason", status, document)
	}
}
