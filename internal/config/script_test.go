package config

import (
	"errors"
	"strings"
	"testing"
)

const scriptEntry = `backend = "script"
program = "/home/me/bin/serve-cluster"
repo = "Qwen/Qwen3-8B"
port = 8080
args = ["--nodes", "4"]
`

func TestAScriptEntryLoads(t *testing.T) {
	entry, err := loadOne(t, "", scriptEntry)
	if err != nil {
		t.Fatalf("loading a script entry: %v", err)
	}
	if entry.Backend != BackendScript || entry.Program != "/home/me/bin/serve-cluster" {
		t.Errorf("the entry loaded as %+v, want the script backend and its program", entry)
	}
}

// A script entry has no program but the one it names, no quant, and no say in the
// flags cria composes; each refusal names the key at fault.
func TestAScriptEntryIsRefusedAtLoadNamingTheKey(t *testing.T) {
	for _, test := range []struct{ name, entry, key, reason string }{
		{"no program", strings.Replace(scriptEntry, "program = \"/home/me/bin/serve-cluster\"\n", "", 1), "program", `required when the backend is "script"`},
		{"only an option names one", strings.Replace(scriptEntry, "program = \"/home/me/bin/serve-cluster\"\n", "", 1) +
			"[[choice]]\nname = \"b\"\n[[choice.option]]\nname = \"x\"\nprogram = \"/bin/x\"\n[[choice.option]]\nname = \"y\"\n", "program", "required"},
		{"a quant", scriptEntry + "quant = \"Q8_0\"\n", "quant", "script"},
		{"the model restated", strings.Replace(scriptEntry, "--nodes", "--model", 1), "args", "--model"},
		{"the host restated", strings.Replace(scriptEntry, "--nodes", "--host", 1), "args", "--host"},
		{"the port restated", strings.Replace(scriptEntry, "--nodes", "--port", 1), "args", "--port"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadOne(t, "", test.entry)
			var refused *KeyError
			if !errors.As(err, &refused) || refused.Key != test.key || !strings.Contains(refused.Reason, test.reason) {
				t.Errorf("the load answered %v, want a refusal of %q saying %q", err, test.key, test.reason)
			}
		})
	}
}

// The page holds what somebody needs to write a script entry: the entry, the
// engine file, and the contract its script is written against.
func TestDocsPrintsTheScriptEntryItsEngineFileAndTheContract(t *testing.T) {
	page := strings.Join(strings.Fields(Docs()), " ")
	for _, want := range []string{
		`EXAMPLE — models/<id>.toml, backend "script"`,
		`backend = "script"`,
		`program = "/home/me/bin/serve-cluster"`,
		"Required: backend, repo, program.",
		"EXAMPLE — engines/script.toml",
		"THE SCRIPT CONTRACT",
		"<program> --model <repo> --host <host> --port <port>",
		"HF_TOKEN",
		"stays in the foreground",
		"On SIGTERM it ends everything it started",
		"A start first removes what an earlier run left behind",
		"Having removed a server that held its port, it waits a second before it starts its own",
		"/v1/models, /v1/completions and /v1/chat/completions",
		"names the model by its repo",
		"Hugging Face hub cache",
		"<program> --version prints one line",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("`cria docs` does not hold %q", want)
		}
	}
	if agents := string(agentsPage); !strings.Contains(agents, `backend = "script"`) || !strings.Contains(agents, "--script") {
		t.Errorf("%s does not teach script entries", agentsFile)
	}
}
