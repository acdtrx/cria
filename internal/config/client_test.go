package config

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

const clientEntry = "backend = \"llama\"\nrepo = \"org/name\"\nport = 8080\n"

// clientOption opens an option for a client key to be written in.
const clientOption = "[[choice]]\nname = \"ctx\"\n  [[choice.option]]\n  name = \"long\"\n  "

// Every plain value loads as the file wrote it, under any key, on the entry and on
// an option alike (docs/specs/CONFIG.md, The client table).
func TestAClientTableHoldsPlainValuesUnderAnyKey(t *testing.T) {
	for spelled, want := range map[string]map[string]any{
		`{ context_window = 131072 }`:           {"context_window": int64(131072)},
		`{ exact = 9007199254740993 }`:          {"exact": int64(9007199254740993)},
		`{ temperature = 0.7 }`:                 {"temperature": 0.7},
		`{ reasoning = true }`:                  {"reasoning": true},
		`{ flag = "--effort" }`:                 {"flag": "--effort"},
		`{ port = "not cria's", "a key" = "" }`: {"port": "not cria's", "a key": ""},
		`{ levels = ["low", 2, 0.5, false] }`:   {"levels": []any{"low", int64(2), 0.5, false}},
		`{ levels = [] }`:                       {"levels": []any{}},
		`{}`:                                    {},
	} {
		entry, err := loadOne(t, "", clientEntry+"client = "+spelled+"\n"+clientOption+"client = "+spelled+"\n")
		if err != nil {
			t.Errorf("client = %s was refused: %v", spelled, err)
			continue
		}
		if option := entry.Choices[0].Options[0]; !reflect.DeepEqual(entry.Client, want) || !reflect.DeepEqual(option.Client, want) {
			t.Errorf("client = %s loads as %#v and on an option as %#v, want %#v", spelled, entry.Client, option.Client, want)
		}
		if entry.Port != 8080 {
			t.Errorf("client = %s changed the entry's port to %d", spelled, entry.Port)
		}
	}
}

// The table is flat: any other shape disables its entry, and that entry alone,
// naming the key and what it holds.
func TestAClientValueThatIsNotPlainDisablesItsEntryAlone(t *testing.T) {
	const (
		value   = `want string, integer, float, boolean or a list of those, got `
		element = `want string, integer, float or boolean, got `
	)
	for name, test := range map[string]struct{ line, says string }{
		"an inline table":            {`client = { ok = 1, a = { b = 1 } }`, `"a": ` + value + "table"},
		"an empty table":             {`client = { a = {} }`, `"a": ` + value + "table"},
		"a dotted table":             {`client.a.b = 1`, `"a": ` + value + "table"},
		"a very deep dotted table":   {"client" + strings.Repeat(".a", 10_005) + " = 1", `"a": ` + value + "table"},
		"a list of tables":           {`client = { a = [1, { b = 1 }] }`, `"a": element 1: ` + element + "table"},
		"a list of lists":            {`client = { a = [[1]] }`, `"a": element 0: ` + element + "array"},
		"a list of an empty list":    {`client = { a = [[]] }`, `"a": element 0: ` + element + "array"},
		"a datetime":                 {`client = { a = 2026-12-22T18:04:11Z }`, `"a": ` + value + "datetime"},
		"a local datetime":           {`client = { a = 2026-12-22T18:04:11 }`, `"a": ` + value + "local datetime"},
		"a local date":               {`client = { a = 2026-12-22 }`, `"a": ` + value + "local date"},
		"a local time":               {`client = { a = 18:04:11 }`, `"a": ` + value + "local time"},
		"a date in a list":           {`client = { a = [2026-12-22] }`, `"a": element 0: ` + element + "local date"},
		"inf":                        {`client = { a = inf }`, `"a": ` + value + "inf"},
		"-inf":                       {`client = { a = -inf }`, `"a": ` + value + "inf"},
		"nan":                        {`client = { a = nan }`, `"a": ` + value + "nan"},
		"inf in a list":              {`client = { a = [1.5, inf] }`, `"a": element 1: ` + element + "inf"},
		"nan in a list":              {`client = { a = [nan] }`, `"a": element 0: ` + element + "nan"},
		"a key that breaks the line": {`client = { "a\nb" = nan }`, `"a\nb": ` + value + "nan"},
	} {
		for key, opening := range map[string]string{"client": "", "choice.option.client": clientOption} {
			t.Run(name+" in "+key, func(t *testing.T) {
				tree, err := Load(writeTree(t, map[string]string{
					"models/bad.toml":   clientEntry + opening + test.line + "\n",
					"models/plain.toml": clientEntry,
				}))
				if err != nil {
					t.Fatalf("it failed the whole tree: %v", err)
				}
				if len(tree.Entries) != 1 || tree.Entries[0].ID != "plain" || len(tree.Broken) != 1 {
					t.Fatalf("it left the entries %v and the broken %v, want the other entry alone loaded", tree.Entries, tree.Broken)
				}
				var refused *KeyError
				if !errors.As(tree.Broken[0].Err, &refused) || refused.Key != key || refused.Reason != test.says {
					t.Errorf("it was refused with %v, want key %q: %s", tree.Broken[0].Err, key, test.says)
				}
			})
		}
	}
}

// A list of tables has a spelling of its own, a header, which only an entry's
// table can take.
func TestAClientListOfTablesUnderItsOwnHeaderIsRefused(t *testing.T) {
	_, err := loadOne(t, "", clientEntry+"[client]\nok = 1\n[[client.limits]]\nat = 1\n")
	if err == nil || !strings.Contains(err.Error(), `"limits": element 0:`) {
		t.Errorf("[[client.limits]] was answered with %v, want it refused by its key", err)
	}
}

func TestAnEntryWithoutAClientTableHasNone(t *testing.T) {
	entry, err := loadOne(t, "", clientEntry)
	if err != nil || len(entry.Client) != 0 {
		t.Errorf("the entry's client is %v (%v), want none", entry.Client, err)
	}
}

func TestAClientThatIsNotATableIsRefused(t *testing.T) {
	for name, test := range map[string]struct{ entry, key string }{
		"a string on the entry":         {"client = \"131072\"\n", "client"},
		"a list of tables on the entry": {"[[client]]\ncontext_window = 1\n", "client"},
		"a number on an option":         {clientOption + "client = 131072\n", "choice.option.client"},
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

// A picked option's table is laid over the entry's key by key: its value
// replaces the entry's under the same key, a list included, whole. Options of one choice
// share a key freely, and no launch changes what the next one resolves from.
func TestAPickedOptionsClientTableIsLaidOverTheEntrys(t *testing.T) {
	entry, err := loadOne(t, "", clientEntry+`
[client]
context_window = 131072
reasoning = true
levels = ["low", "medium", "high"]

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
  client = { levels = ["high"], max_output_tokens = 8192 }
`)
	if err != nil {
		t.Fatalf("the entry was refused: %v", err)
	}
	all := []any{"low", "medium", "high"}

	for _, test := range []struct {
		context, effort string
		want            map[string]any
	}{
		{"256k", "fixed", map[string]any{
			"context_window": int64(262144), "reasoning": true, "max_output_tokens": int64(8192), "levels": []any{"high"},
		}},
		{"512k", "as-is", map[string]any{"context_window": int64(524288), "reasoning": true, "levels": all}},
		{"128k", "as-is", map[string]any{"context_window": int64(131072), "reasoning": true, "levels": all}},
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
func TestTheDocsSayWhoseAKeyBelowTheClientHeaderIs(t *testing.T) {
	entry, err := loadOne(t, "default_port = 9090\n", "backend = \"llama\"\nrepo = \"org/name\"\n[client]\nreasoning = true\nport = 8080\n")
	if err != nil || entry.Port != 9090 || entry.Client["port"] != int64(8080) {
		t.Fatalf("a port below [client] loaded as port %d and client %v (%v), want it in the table", entry.Port, entry.Client, err)
	}

	for name, page := range map[string]string{"cria docs": Docs(), "AGENTS.md": string(agentsPage)} {
		words := strings.Join(strings.Fields(strings.ReplaceAll(page, "`", "")), " ")
		if !strings.Contains(words, "a key written below a [client] header belongs to it") {
			t.Errorf("%s does not say whose a key below [client] is", name)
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
	if !strings.Contains(page, "choice.option.client") || !strings.Contains(page, "an unknown key is accepted is a client table") {
		t.Error("`cria docs` does not document the option's client, or that its keys are not cria's")
	}
}
