package config

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const clientEntry = "backend = \"llama\"\nrepo = \"org/name\"\nport = 8080\n"

// cria checks that client is a table and nothing more: every key in it, and
// every value TOML can spell, is its reader's (docs/specs/CONFIG.md, The client
// table). What JSON cannot spell is carried as its text, however deep it sits.
func TestAClientTableIsCarriedUnread(t *testing.T) {
	entry, err := loadOne(t, "", clientEntry+`
[client]
context_window = 131072
exact = 9007199254740993
temperature = 0.7
reasoning = true
port = "not cria's port"
"a key with spaces" = ""
modes = ["low", 2, { until = 2026-12-22 }]
unlimited = inf
below = -inf
unknown = nan
released = 2026-12-22T18:04:11.5+02:00
cutoff = 2026-10-01T00:00:00
day = 2026-12-22
hour = 07:32:00

[client.thinking]
flag = "--effort"
rates = [nan, 1.5]

[[client.limits]]
at = 07:32:00
`)
	if err != nil {
		t.Fatalf("the entry was refused: %v", err)
	}

	want := map[string]any{
		"context_window":    int64(131072),
		"exact":             int64(9007199254740993),
		"temperature":       0.7,
		"reasoning":         true,
		"port":              "not cria's port",
		"a key with spaces": "",
		"modes":             []any{"low", int64(2), map[string]any{"until": "2026-12-22"}},
		"unlimited":         "inf",
		"below":             "-inf",
		"unknown":           "nan",
		"released":          "2026-12-22T18:04:11.5+02:00",
		"cutoff":            "2026-10-01T00:00:00",
		"day":               "2026-12-22",
		"hour":              "07:32:00",
		"thinking":          map[string]any{"flag": "--effort", "rates": []any{"nan", 1.5}},
		"limits":            []any{map[string]any{"at": "07:32:00"}},
	}
	if !reflect.DeepEqual(entry.Client, want) {
		t.Errorf("the client table reads\n  %#v\nwant\n  %#v", entry.Client, want)
	}
	if _, err := json.Marshal(entry.Client); err != nil {
		t.Errorf("the client table has no JSON spelling: %v", err)
	}
	if entry.Port != 8080 {
		t.Errorf("the entry's port is %d; a key inside client changed it", entry.Port)
	}
}

func TestAnEntryWithoutAClientTableHasNone(t *testing.T) {
	entry, err := loadOne(t, "", clientEntry)
	if err != nil || len(entry.Client) != 0 {
		t.Errorf("the entry's client is %v (%v), want none", entry.Client, err)
	}
}

func TestAClientThatIsNotATableIsRefused(t *testing.T) {
	const option = "[[choice]]\nname = \"ctx\"\n  [[choice.option]]\n  name = \"long\"\n  "
	for name, test := range map[string]struct{ entry, key string }{
		"a string on the entry":         {"client = \"131072\"\n", "client"},
		"a list of tables on the entry": {"[[client]]\ncontext_window = 1\n", "client"},
		"a number on an option":         {option + "client = 131072\n", "choice.option.client"},
	} {
		t.Run(name, func(t *testing.T) {
			entry, err := loadOne(t, "", clientEntry+test.entry)
			var refused *KeyError
			if !errors.As(err, &refused) || refused.Key != test.key || !strings.Contains(refused.Reason, "want table") {
				t.Errorf("loaded %+v (%v), want it refused naming %s", entry.Client, err, test.key)
			}
		})
	}
}

// TOML nests as deep as a file likes and JSON does not, so a table past the limit
// disables its own entry at load, instead of failing every answer about the host
// and the record of a server that is already up. Lists nest as tables do.
func TestAClientTableNestedTooDeepDisablesItsEntryAlone(t *testing.T) {
	// Each spells a table of that many levels, the client table itself the first.
	dotted := func(levels int) string { return "client" + strings.Repeat(".a", levels) + " = 1\n" }
	lists := func(levels int) string {
		return "client = { a = " + strings.Repeat("[", levels-1) + strings.Repeat("]", levels-1) + " }\n"
	}
	const option = "[[choice]]\nname = \"ctx\"\n  [[choice.option]]\n  name = \"long\"\n  "

	// The parser caps lists itself, at 10,000, and dotted tables nowhere.
	for name, test := range map[string]struct {
		opening, key string
		client       func(int) string
		deep         int
	}{
		"tables on the entry": {"", "client", dotted, 10_005},
		"lists on the entry":  {"", "client", lists, 9_999},
		"tables on an option": {option, "choice.option.client", dotted, 10_005},
		"lists on an option":  {option, "choice.option.client", lists, 9_999},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := loadOne(t, "", clientEntry+test.opening+test.client(clientDepth)); err != nil {
				t.Errorf("%d levels were refused: %v", clientDepth, err)
			}
			for _, levels := range []int{clientDepth + 1, test.deep} {
				tree, err := Load(writeTree(t, map[string]string{
					"models/deep.toml":  clientEntry + test.opening + test.client(levels),
					"models/plain.toml": clientEntry,
				}))
				if err != nil {
					t.Fatalf("%d levels failed the whole tree: %v", levels, err)
				}
				if len(tree.Entries) != 1 || tree.Entries[0].ID != "plain" || len(tree.Broken) != 1 {
					t.Fatalf("%d levels left the entries %v and the broken %v, want the other entry alone loaded", levels, tree.Entries, tree.Broken)
				}
				var refused *KeyError
				if !errors.As(tree.Broken[0].Err, &refused) || refused.Key != test.key || !strings.Contains(refused.Reason, "32 levels") {
					t.Errorf("%d levels were refused with %v, want %s and the limit named", levels, tree.Broken[0].Err, test.key)
				}
			}
		})
	}
}

// Two options picked at once have no winner between them, and the refusal names
// the key and both of them; the entry's own keys are the level under them.
func TestOptionsOfTwoChoicesMayNotSetOneClientKey(t *testing.T) {
	loaded, err := loadOne(t, "", clientEntry+`client = { context_window = 1 }
[[choice]]
name = "context"
  [[choice.option]]
  name = "default"
  [[choice.option]]
  name = "256k"
  client = { context_window = 262144, note = "a" }
[[choice]]
name = "slots"
  [[choice.option]]
  name = "one"
  client = { reasoning = true }
  [[choice.option]]
  name = "four"
  client = { context_window = 65536 }
`)
	var refused *KeyError
	if !errors.As(err, &refused) || refused.Key != "choice.option.client" {
		t.Fatalf("loaded %+v (%v), want the collision refused", loaded, err)
	}
	for _, want := range []string{`"context_window" is set by`, `option "256k" of choice "context"`, `option "four" of choice "slots"`} {
		if !strings.Contains(refused.Reason, want) {
			t.Errorf("the refusal is %q, want it to name %s", refused.Reason, want)
		}
	}
}

// A key is any string TOML can spell, and the refusal is printed on one row.
func TestTheClientCollisionQuotesItsKey(t *testing.T) {
	for key, want := range map[string]string{
		`""`:           `"" is set by`,
		`"a\nb\u001b"`: `"a\nb\x1b" is set by`,
	} {
		_, err := loadOne(t, "", clientEntry+
			"[[choice]]\nname = \"a\"\n  [[choice.option]]\n  name = \"x\"\n  client = { "+key+" = 1 }\n"+
			"[[choice]]\nname = \"b\"\n  [[choice.option]]\n  name = \"y\"\n  client = { "+key+" = 2 }\n")
		if err == nil || !strings.Contains(err.Error(), want) || strings.ContainsAny(err.Error(), "\n\x1b") {
			t.Errorf("the key %s was refused with %q, want one line saying %s", key, err, want)
		}
	}
}

// A picked option's table is laid over the entry's at the top level alone: its
// value replaces the entry's under the same key, whole. Options of one choice
// share a key freely, and no launch changes what the next one resolves from.
func TestAPickedOptionsClientTableIsLaidOverTheEntrys(t *testing.T) {
	entry, err := loadOne(t, "", clientEntry+`
[client]
context_window = 131072
reasoning = true
thinking = { flag = "--effort", levels = ["low", "high"] }

[[choice]]
name = "context"
  [[choice.option]]
  name = "128k"
  [[choice.option]]
  name = "256k"
  client = { context_window = 262144 }
  [[choice.option]]
  name = "512k"
  client = { context_window = 524288 }

[[choice]]
name = "effort"
  [[choice.option]]
  name = "as-is"
  [[choice.option]]
  name = "fixed"
  client = { thinking = { flag = "--think" }, max_output_tokens = 8192 }
`)
	if err != nil {
		t.Fatalf("the entry was refused: %v", err)
	}
	both := map[string]any{"flag": "--effort", "levels": []any{"low", "high"}}

	for _, test := range []struct {
		context, effort string
		want            map[string]any
	}{
		{"256k", "fixed", map[string]any{
			"context_window": int64(262144), "reasoning": true, "max_output_tokens": int64(8192), "thinking": map[string]any{"flag": "--think"},
		}},
		{"512k", "as-is", map[string]any{"context_window": int64(524288), "reasoning": true, "thinking": both}},
		{"128k", "as-is", map[string]any{"context_window": int64(131072), "reasoning": true, "thinking": both}},
	} {
		launch, err := Resolve(entry, Selection{"context": test.context, "effort": test.effort})
		if err != nil {
			t.Fatalf("resolving %s and %s: %v", test.context, test.effort, err)
		}
		if !reflect.DeepEqual(launch.Client, test.want) {
			t.Errorf("under %s and %s the client table is\n  %v\nwant\n  %v", test.context, test.effort, launch.Client, test.want)
		}
	}
}

// A key below the [client] header is the table's, and cria, which reads none of
// them, cannot say so: both pages an author reads have to.
func TestTheDocsSayTheClientTableGoesLast(t *testing.T) {
	entry, err := loadOne(t, "default_port = 9090\n", "backend = \"llama\"\nrepo = \"org/name\"\n[client]\nreasoning = true\nport = 8080\n")
	if err != nil || entry.Port != 9090 || entry.Client["port"] != int64(8080) {
		t.Fatalf("a port below [client] loaded as port %d and client %v (%v), want it in the table", entry.Port, entry.Client, err)
	}

	for name, page := range map[string]string{"cria docs": Docs(), "AGENTS.md": string(agentsPage)} {
		words := strings.Join(strings.Fields(strings.ReplaceAll(page, "`", "")), " ")
		if !strings.Contains(words, "Written as a [client] table it goes last") {
			t.Errorf("%s does not say that [client] goes last", name)
		}
	}
}

// The example a new entry starts from states nothing about its model until
// somebody uncomments it, and the line is a valid one when they do.
func TestTheExampleClientTableIsCommentedOut(t *testing.T) {
	for _, backend := range Backends() {
		example := ExampleEntry(backend)
		entry, err := loadOne(t, "", example)
		if err != nil || entry.Client != nil {
			t.Errorf("the %q example loaded with the client table %v (%v), want none", backend, entry.Client, err)
		}

		uncommented := strings.Replace(example, "\n# client = ", "\nclient = ", 1)
		if entry, err = loadOne(t, "", uncommented); err != nil || len(entry.Client) == 0 {
			t.Errorf("the %q example with its client line uncommented loaded as %v (%v), want its table", backend, entry.Client, err)
		}
	}
}

// The page prints the key and its example for the entry and for the option, and
// says that its keys are the exception to the unknown-key rule.
func TestDocsTeachesTheClientTable(t *testing.T) {
	page := Docs()
	for _, s := range []schema{entrySchema, choiceOptionSchema} {
		k := s.lookup("client")
		if k == nil {
			t.Fatalf("the schema with the keys %s declares no client", s.names())
		}
		for _, backend := range Backends() {
			if example := "client = " + k.exampleFor(backend); !strings.Contains(page, example) {
				t.Errorf("`cria docs` does not hold %q", example)
			}
		}
	}
	if !strings.Contains(page, "choice.option.client") || !strings.Contains(page, "is inside a client table") {
		t.Error("`cria docs` does not document the option's client, or that its keys are not cria's")
	}
}
