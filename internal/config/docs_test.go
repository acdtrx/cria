package config

import (
	"path"
	"strings"
	"testing"
)

// The docs are generated from the schema definitions, so these tests read the
// definitions too: nothing here spells a key name or a rules line of its own —
// that would be the second source the design exists to avoid.

// TestDocsNamesEveryDefinedKey is the coverage guard: a key added to a schema
// shows up in `cria docs` or this fails.
func TestDocsNamesEveryDefinedKey(t *testing.T) {
	page := Docs()
	for _, name := range definedKeyNames() {
		if !strings.Contains(page, name) {
			t.Errorf("`cria docs` never names key %q", name)
		}
	}
}

// The examples are the templates agents copy, so every key a backend takes must
// appear in that backend's example at its example value — the keys of a nested
// block under that block's own header.
func TestDocsExamplesShowEveryKeyOfTheirBackend(t *testing.T) {
	var walk func(t *testing.T, s schema, prefix, example string, backend Backend)
	walk = func(t *testing.T, s schema, prefix, example string, backend Backend) {
		for _, k := range s {
			if !k.takenBy(backend) {
				if strings.Contains(example, k.name+" =") {
					t.Errorf("the %q example sets %q, a key %s", backend, k.name, k.takenByNamed())
				}
				continue
			}
			if k.kind.holdsKeys() {
				if header := k.header(prefix); !strings.Contains(example, header) {
					t.Errorf("the %q example has no %s block", backend, header)
				}
				walk(t, k.keys, prefix+k.name+".", example, backend)
				continue
			}
			if assignment := k.name + " = " + k.exampleFor(backend); !strings.Contains(example, assignment) {
				t.Errorf("the %q example does not hold %q", backend, assignment)
			}
		}
	}

	for _, backend := range Backends() {
		t.Run(string(backend), func(t *testing.T) {
			example := ExampleEntry(backend)
			walk(t, entrySchema, "", example, backend)
			if !strings.Contains(Docs(), example) {
				t.Errorf("the %q example is not part of the `cria docs` page", backend)
			}

			engine := exampleEngine(backend)
			walk(t, engineSchema, "", engine, backend)
			if !strings.Contains(Docs(), engine) {
				t.Errorf("the %q engine example is not part of the `cria docs` page", backend)
			}
		})
	}
}

// Every key answers for every backend the tree may declare: a key states one
// example that holds under all of them, or one example per backend. A
// per-backend table that misses a backend is the fallback the design rules out
// — that backend's template would quietly carry another backend's value
// (schema.go, exampleFor).
func TestEveryKeyExamplesEveryBackend(t *testing.T) {
	var walk func(s schema, prefix string, ids []Backend)
	walk = func(s schema, prefix string, ids []Backend) {
		for _, k := range s {
			if k.kind.holdsKeys() {
				walk(k.keys, prefix+k.name+".", ids)
				continue
			}
			switch {
			case k.example != "" && k.examples != nil:
				t.Errorf("key %q declares a shared example and a per-backend one; it takes exactly one of the two", prefix+k.name)
			case k.example == "" && k.examples == nil:
				t.Errorf("key %q declares no example, so it lands in a template with nothing after the '='", prefix+k.name)
			case k.examples != nil:
				for _, id := range ids {
					if !k.takenBy(id) {
						continue
					}
					if k.examples[id] == "" {
						t.Errorf("key %q has no example for %q, so that template would take another one's value", prefix+k.name, id)
					}
				}
			}
		}
	}
	walk(entrySchema, "", Backends())
	walk(engineSchema, "", Engines())
	walk(treeSchema, "", Backends())
}

// An axis is opt-in structure, so the example carries it commented out: what
// `cria new` writes is a launchable flat entry, and uncommenting the block is all
// it takes to start varying the entry.
func TestDocsExamplesCarryTheAxisCommentedOut(t *testing.T) {
	for _, backend := range Backends() {
		t.Run(string(backend), func(t *testing.T) {
			example := ExampleEntry(backend)
			for _, k := range entrySchema {
				if !k.kind.holdsKeys() {
					continue
				}
				if !strings.Contains(example, "# "+k.header("")) {
					t.Errorf("the %q example does not offer a commented-out %s block", backend, k.header(""))
				}
				if strings.Contains(example, "\n"+k.header("")) {
					t.Errorf("the %q example declares a live %s block; the template must stay flat", backend, k.header(""))
				}
			}

			entry, err := loadOne(t, "", example)
			if err != nil {
				t.Fatalf("the %q example was refused: %v", backend, err)
			}
			if len(entry.Choices) != 0 {
				t.Errorf("the %q example loaded with axes %+v, want a flat entry", backend, entry.Choices)
			}

			uncommented, err := loadOne(t, "", uncommentAxis(example))
			if err != nil {
				t.Fatalf("the %q example with its axis uncommented was refused: %v", backend, err)
			}
			if len(uncommented.Choices) != 1 || len(uncommented.Choices[0].Options) != 1 {
				t.Errorf("the uncommented %q example loaded axes %+v, want one axis of one option", backend, uncommented.Choices)
			}
		})
	}
}

// uncommentAxis takes the comment markers off the block an example ends with —
// what someone does by hand when they start varying an entry.
func uncommentAxis(example string) string {
	lines := strings.Split(example, "\n")
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "# [[") {
			start = i
			break
		}
	}
	if start < 0 {
		return example
	}
	for i := start; i < len(lines); i++ {
		if lines[i] == "#" {
			lines[i] = ""
			continue
		}
		lines[i] = strings.TrimPrefix(lines[i], "# ")
	}
	return strings.Join(lines, "\n")
}

func TestDocsSettingsExampleShowsEveryTreeKey(t *testing.T) {
	example := exampleSettings()
	for _, k := range treeSchema {
		if k.kind == kindTable {
			if !strings.Contains(example, k.header("")) {
				t.Errorf("the config.toml example has no %s section", k.header(""))
			}
			for _, sub := range k.keys {
				if !strings.Contains(example, sub.name+" = "+sub.example) {
					t.Errorf("the config.toml example does not hold %q", sub.name+" = "+sub.example)
				}
			}
			continue
		}
		if !strings.Contains(example, k.name+" = "+k.example) {
			t.Errorf("the config.toml example does not hold %q", k.name+" = "+k.example)
		}
	}
	if !strings.Contains(Docs(), example) {
		t.Errorf("the config.toml example is not part of the `cria docs` page")
	}
}

// The one-source rule, proved by moving the source: a key invented here appears
// in the page — table, rules and example alike — without docs.go knowing it.
func TestDocsFollowsTheDefinitions(t *testing.T) {
	original := entrySchema
	t.Cleanup(func() { entrySchema = original })
	entrySchema = append(append(schema{}, original...), key{
		name:    "invented_key",
		kind:    kindString,
		rules:   "a key invented by a test to prove the docs follow the definitions",
		example: `"invented"`,
	})

	page := Docs()
	for _, want := range []string{
		"invented_key",
		"a key invented by a test to prove the docs follow the definitions",
		`invented_key = "invented"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("`cria docs` does not hold %q after the definition was added", want)
		}
	}
}

// The examples are copied into real trees, so they must load as real trees: what
// the page prints is written to a config tree and read back through the loader.
func TestDocsExamplesLoadAsAConfigTree(t *testing.T) {
	files := map[string]string{settingsFile: exampleSettings()}
	for _, backend := range Backends() {
		files[path.Join(entriesDir, string(backend)+"-example.toml")] = ExampleEntry(backend)
		files[path.Join(enginesDir, string(backend)+tomlExt)] = exampleEngine(backend)
	}
	root := writeTree(t, files)

	tree, err := Load(root)
	if err != nil {
		t.Fatalf("the config.toml example failed to load: %v", err)
	}
	if len(tree.Broken) != 0 {
		for _, broken := range tree.Broken {
			t.Errorf("the example entry %s was refused: %v", broken.ID, broken.Err)
		}
		t.FailNow()
	}
	if len(tree.Entries) != len(Backends()) {
		t.Fatalf("the examples loaded as %d entries, want one per backend: %d", len(tree.Entries), len(Backends()))
	}

	for _, entry := range tree.Entries {
		if entry.ID != string(entry.Backend)+"-example" {
			t.Errorf("the %s example loaded as backend %q", entry.ID, entry.Backend)
		}
		// quant is the key llama and splash take — a GGUF repo's variant; every
		// other backend's quantization is its own repo.
		if takesQuant := entry.Backend == BackendLlama || entry.Backend == BackendSplash; takesQuant != (entry.Quant != "") {
			t.Errorf("the %s example resolved with quant %q", entry.ID, entry.Quant)
		}
		if entry.Repo == "" || entry.Port == 0 || entry.Host == "" || entry.Name == "" || len(entry.Args) == 0 {
			t.Errorf("the %s example resolved incompletely: %+v", entry.ID, entry)
		}
		// The engine example is a file of the same tree, so it reaches the
		// entries that backend serves — the level the page says they start from.
		if len(entry.EngineArgs) == 0 {
			t.Errorf("the %s example resolved without the %q engine example's args", entry.ID, entry.Backend)
		}
	}
}

// Each backend's example teaches that backend's model. The values are the
// schema's to choose — nothing here spells one — but an example that fell back
// to the shared one would hand an agent a repo the backend it names cannot
// serve, and the two examples reading alike is how that shows.
func TestEachBackendsExampleTeachesItsOwnModel(t *testing.T) {
	files := map[string]string{}
	for _, backend := range Backends() {
		files[path.Join(entriesDir, string(backend)+"-example.toml")] = ExampleEntry(backend)
	}
	tree, err := Load(writeTree(t, files))
	if err != nil {
		t.Fatalf("loading the examples: %v", err)
	}
	if len(tree.Entries) != len(Backends()) {
		t.Fatalf("the examples loaded as %d entries, want one per backend: %d", len(tree.Entries), len(Backends()))
	}

	taught := map[string]Backend{}
	for _, entry := range tree.Entries {
		if other, taken := taught[entry.Repo]; taken {
			t.Errorf("the %q and %q examples both name the repo %q; each backend's example teaches a model that backend can serve",
				other, entry.Backend, entry.Repo)
		}
		taught[entry.Repo] = entry.Backend
	}
}

// The page is read in a terminal and pasted into an agent's context; nothing on it
// runs off the edge.
func TestDocsFitsTheWidth(t *testing.T) {
	for i, line := range strings.Split(Docs(), "\n") {
		if width := len([]rune(line)); width > docsWidth {
			t.Errorf("line %d is %d columns wide, want at most %d:\n%s", i+1, width, docsWidth, line)
		}
	}
}

// The page teaches splash like every backend it serves: a complete entry for a
// GGUF variant and the engine file that carries the machine's --allowed-host
// (docs/specs/CONFIG.md).
func TestDocsPrintsASplashEntryAndASplashEngineFile(t *testing.T) {
	page := Docs()
	for _, want := range []string{
		`EXAMPLE — models/<id>.toml, backend "splash"`,
		`backend = "splash"`,
		`repo = "unsloth/Qwen3.8-27B-GGUF"`,
		`args = ["--max-context", "128K"]`,
		"EXAMPLE — engines/splash.toml",
		`args = ["--allowed-host", "mymac.local"]`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("`cria docs` does not hold %q", want)
		}
	}
	// The splash entry names a GGUF variant, and its commented option another.
	example := ExampleEntry(BackendSplash)
	for _, want := range []string{
		"\nquant = \"UD-Q4_K_XL\"\n",
		"#   quant = \"UD-Q4_K_M\"\n",
		"#   repo = \"unsloth/Qwen3.6-35B-A3B-GGUF\"\n",
	} {
		if !strings.Contains(example, want) {
			t.Errorf("the splash example does not hold %q:\n%s", want, example)
		}
	}
}

// What omitting quant does is each server's own: llama-server picks the repo's
// default, and Splash refuses a repo that holds several models. A backend's
// example carries its own sentence and never the other's, while the reference
// table, which speaks for both, states both (docs/specs/CONFIG.md).
func TestEachExampleSaysWhatOmittingItsQuantDoes(t *testing.T) {
	const (
		llamaRule  = "the server picks the repo's default"
		splashRule = "refuses one that holds several"
	)
	unwrapped := func(text string) string {
		return strings.Join(strings.Fields(strings.ReplaceAll(text, "# ", " ")), " ")
	}
	llama, splash := unwrapped(ExampleEntry(BackendLlama)), unwrapped(ExampleEntry(BackendSplash))
	if !strings.Contains(llama, llamaRule) || strings.Contains(llama, splashRule) {
		t.Errorf("the llama example's quant rule is not llama's own:\n%s", ExampleEntry(BackendLlama))
	}
	if !strings.Contains(splash, splashRule) || strings.Contains(splash, llamaRule) {
		t.Errorf("the splash example's quant rule is not Splash's own:\n%s", ExampleEntry(BackendSplash))
	}
	table := unwrapped(keyTable(entrySchema))
	for _, want := range []string{"llama-server picks the repo's default", splashRule} {
		if !strings.Contains(table, want) {
			t.Errorf("the reference table's quant rule does not say %q", want)
		}
	}
}

// The page is what an agent reads before it writes an entry, so it must teach the
// one command that proves the entry serves — with the four outcomes the agent
// branches on (docs/cria.md, principle 5).
func TestDocsTeachesValidateAsTheCheck(t *testing.T) {
	page := Docs()
	for _, want := range []string{
		"cria validate <id> [choice=option ...]",
		"0  it serves",
		"1  it does not",
		"2  cria refused and touched nothing",
		"3  the swap was left half done",
		"cria status --json",
		"cria stop <id>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("`cria docs` does not hold %q", want)
		}
	}
}

// The page opens with what cria writes into the tree, and shows the tree
// docs/specs/CONFIG.md lays out.
func TestDocsOpensWithCriasWritesAndTheLayout(t *testing.T) {
	const want = `cria config — the tree at ~/.config/cria

You write this tree; cria reads it and drives what it declares. cria never edits a
file here: its only writes are creating the root and models/ when they are missing,
and the new entry files "cria new" scaffolds.

LAYOUT

  ~/.config/cria/
  ├── config.toml          tree-wide settings; the file itself is optional
  ├── engines/
  │   └── <engine>.toml    what this machine serves every model of one engine
  │                        with; optional, one file per engine
  └── models/
      └── <id>.toml        one launchable entry per file

`
	if page := Docs(); !strings.HasPrefix(page, want) {
		t.Errorf("`cria docs` opens with\n%s\nwant\n%s", page[:min(len(page), len(want))], want)
	}
}

// The page is the one text an agent learns the tree from, so it also teaches what no
// key table can: how an entry file is scaffolded, where parameters come from, which
// part of the router's configuration is in no file, and where a failed validation's
// evidence is.
func TestDocsTeachesWhatIsNotAKey(t *testing.T) {
	for _, test := range []struct {
		heading, next string // the section, and the one after it
		sentences     []string
	}{
		{"LAYOUT", "ENTRY KEYS", []string{
			`"cria new <id> [--<backend>]" writes a new entry file holding the example below for that backend, llama when none is named`,
		}},
		{"ENGINE KEYS", "TREE KEYS", []string{
			"Which entries the router serves is in no file here: cria keeps it as its own state.",
			`"cria router include <id> [choice=option ...]" adds a llama entry under the combination you name, which may differ from the one a bare "cria start" uses`,
			`"cria router exclude <id>" drops it, and "cria router models" lists what it holds.`,
			"Clients ask for it by its entry id.",
			`"cria router start", "stop" and "status" drive the process.`,
		}},
		{"ARGS ARE THE SERVER'S OWN FLAGS", "THE SCRIPT CONTRACT", []string{
			"Take a model's parameters from its provider's own recommendation, and note the source in a comment.",
		}},
		{"VALIDATE WHAT YOU WROTE", "", []string{
			"Where the last line names a log, read it: it is the server's own output, and it stays after the validation.",
		}},
	} {
		_, section, found := strings.Cut(Docs(), "\n"+test.heading)
		if !found {
			t.Fatalf("`cria docs` has no section %s", test.heading)
		}
		if test.next != "" {
			section, _, _ = strings.Cut(section, "\n"+test.next)
		}
		words := strings.Join(strings.Fields(section), " ")
		for _, sentence := range test.sentences {
			if !strings.Contains(words, sentence) {
				t.Errorf("%s does not say %q", test.heading, sentence)
			}
		}
	}
}

// definedKeyNames lists every key the schemas declare, sub-table keys under their
// dotted names.
func definedKeyNames() []string {
	var names []string
	var walk func(s schema, prefix string)
	walk = func(s schema, prefix string) {
		for _, k := range s {
			names = append(names, prefix+k.name)
			if k.kind.holdsKeys() {
				walk(k.keys, prefix+k.name+".")
			}
		}
	}
	walk(entrySchema, "")
	walk(metaKeys, "")
	walk(engineSchema, "")
	walk(treeSchema, "")
	return names
}
