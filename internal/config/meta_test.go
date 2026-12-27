package config

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

const metaEntry = "backend = \"llama\"\nrepo = \"org/name\"\nport = 8080\n"

// metaOption opens an option for a meta key to be written in.
const metaOption = "[[choice]]\nname = \"ctx\"\n  [[choice.option]]\n  name = \"long\"\n  "

// Every plain value loads as the file wrote it, under any key, on the entry and on
// an option alike (docs/specs/CONFIG.md, The meta table).
func TestAMetaTableHoldsPlainValuesUnderAnyKey(t *testing.T) {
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
		entry, err := loadOne(t, "", metaEntry+"meta = "+spelled+"\n"+metaOption+"meta = "+spelled+"\n")
		if err != nil {
			t.Errorf("meta = %s was refused: %v", spelled, err)
			continue
		}
		if option := entry.Choices[0].Options[0]; !reflect.DeepEqual(entry.Meta, want) || !reflect.DeepEqual(option.Meta, want) {
			t.Errorf("meta = %s loads as %#v and on an option as %#v, want %#v", spelled, entry.Meta, option.Meta, want)
		}
		if entry.Port != 8080 {
			t.Errorf("meta = %s changed the entry's port to %d", spelled, entry.Port)
		}
	}
}

// The table is flat: any other shape disables its entry, and that entry alone,
// naming the key and what it holds.
func TestAMetaValueThatIsNotPlainDisablesItsEntryAlone(t *testing.T) {
	const (
		value   = `want string, integer, float, boolean or a list of those, got `
		element = `want string, integer, float or boolean, got `
	)
	for name, test := range map[string]struct{ line, says string }{
		"an inline table":            {`meta = { ok = 1, a = { b = 1 } }`, `"a": ` + value + "table"},
		"an empty table":             {`meta = { a = {} }`, `"a": ` + value + "table"},
		"a dotted table":             {`meta.a.b = 1`, `"a": ` + value + "table"},
		"a very deep dotted table":   {"meta" + strings.Repeat(".a", 10_005) + " = 1", `"a": ` + value + "table"},
		"a list of tables":           {`meta = { a = [1, { b = 1 }] }`, `"a": element 1: ` + element + "table"},
		"a list of lists":            {`meta = { a = [[1]] }`, `"a": element 0: ` + element + "array"},
		"a list of an empty list":    {`meta = { a = [[]] }`, `"a": element 0: ` + element + "array"},
		"a datetime":                 {`meta = { a = 2026-12-22T18:04:11Z }`, `"a": ` + value + "datetime"},
		"a local datetime":           {`meta = { a = 2026-12-22T18:04:11 }`, `"a": ` + value + "local datetime"},
		"a local date":               {`meta = { a = 2026-12-22 }`, `"a": ` + value + "local date"},
		"a local time":               {`meta = { a = 18:04:11 }`, `"a": ` + value + "local time"},
		"a date in a list":           {`meta = { a = [2026-12-22] }`, `"a": element 0: ` + element + "local date"},
		"inf":                        {`meta = { a = inf }`, `"a": ` + value + "inf"},
		"-inf":                       {`meta = { a = -inf }`, `"a": ` + value + "inf"},
		"nan":                        {`meta = { a = nan }`, `"a": ` + value + "nan"},
		"inf in a list":              {`meta = { a = [1.5, inf] }`, `"a": element 1: ` + element + "inf"},
		"nan in a list":              {`meta = { a = [nan] }`, `"a": element 0: ` + element + "nan"},
		"a key that breaks the line": {`meta = { "a\nb" = nan }`, `"a\nb": ` + value + "nan"},
	} {
		for key, opening := range map[string]string{"meta": "", "choice.option.meta": metaOption} {
			t.Run(name+" in "+key, func(t *testing.T) {
				tree, err := Load(writeTree(t, map[string]string{
					"models/bad.toml":   metaEntry + opening + test.line + "\n",
					"models/plain.toml": metaEntry,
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
func TestAMetaListOfTablesUnderItsOwnHeaderIsRefused(t *testing.T) {
	_, err := loadOne(t, "", metaEntry+"[meta]\nok = 1\n[[meta.limits]]\nat = 1\n")
	if err == nil || !strings.Contains(err.Error(), `"limits": element 0:`) {
		t.Errorf("[[meta.limits]] was answered with %v, want it refused by its key", err)
	}
}

func TestAnEntryWithoutAMetaTableHasNone(t *testing.T) {
	entry, err := loadOne(t, "", metaEntry)
	if err != nil || len(entry.Meta) != 0 {
		t.Errorf("the entry's meta is %v (%v), want none", entry.Meta, err)
	}
}

func TestAMetaThatIsNotATableIsRefused(t *testing.T) {
	for name, test := range map[string]struct{ entry, key string }{
		"a string on the entry":         {"meta = \"131072\"\n", "meta"},
		"a list of tables on the entry": {"[[meta]]\ncontext_window = 1\n", "meta"},
		"a number on an option":         {metaOption + "meta = 131072\n", "choice.option.meta"},
	} {
		t.Run(name, func(t *testing.T) {
			entry, err := loadOne(t, "", metaEntry+test.entry)
			var refused *KeyError
			if !errors.As(err, &refused) || refused.Key != test.key || !strings.Contains(refused.Reason, "want table") {
				t.Errorf("loaded %+v (%v), want it refused naming %s", entry.Meta, err, test.key)
			}
		})
	}
}

// Two options picked at once have no winner between them, and the refusal names
// the key and both of them; the entry's own keys are the level under them.
func TestOptionsOfTwoChoicesMayNotSetOneMetaKey(t *testing.T) {
	loaded, err := loadOne(t, "", metaEntry+`meta = { context_window = 1 }
[[choice]]
name = "context"
  [[choice.option]]
  name = "default"
  [[choice.option]]
  name = "256k"
  meta = { context_window = 262144, note = "a" }
[[choice]]
name = "slots"
  [[choice.option]]
  name = "one"
  meta = { reasoning = true }
  [[choice.option]]
  name = "four"
  meta = { context_window = 65536 }
`)
	var refused *KeyError
	if !errors.As(err, &refused) || refused.Key != "choice.option.meta" {
		t.Fatalf("loaded %+v (%v), want the collision refused", loaded, err)
	}
	for _, want := range []string{`"context_window" is set by`, `option "256k" of choice "context"`, `option "four" of choice "slots"`} {
		if !strings.Contains(refused.Reason, want) {
			t.Errorf("the refusal is %q, want it to name %s", refused.Reason, want)
		}
	}
}

// A key is any string TOML can spell, and the refusal is printed on one row.
func TestTheMetaCollisionQuotesItsKey(t *testing.T) {
	for key, want := range map[string]string{
		`""`:           `"" is set by`,
		`"a\nb\u001b"`: `"a\nb\x1b" is set by`,
	} {
		_, err := loadOne(t, "", metaEntry+
			"[[choice]]\nname = \"a\"\n  [[choice.option]]\n  name = \"x\"\n  meta = { "+key+" = 1 }\n"+
			"[[choice]]\nname = \"b\"\n  [[choice.option]]\n  name = \"y\"\n  meta = { "+key+" = 2 }\n")
		if err == nil || !strings.Contains(err.Error(), want) || strings.ContainsAny(err.Error(), "\n\x1b") {
			t.Errorf("the key %s was refused with %q, want one line saying %s", key, err, want)
		}
	}
}

// A picked option's table is laid over the entry's key by key: its value
// replaces the entry's under the same key, a list included, whole. Options of one choice
// share a key freely, and no launch changes what the next one resolves from.
func TestAPickedOptionsMetaTableIsLaidOverTheEntrys(t *testing.T) {
	entry, err := loadOne(t, "", metaEntry+`
[meta]
context_window = 131072
reasoning = true
levels = ["low", "medium", "high"]

[[choice]]
name = "context"
  [[choice.option]]
  name = "128k"
  [[choice.option]]
  name = "256k"
  meta = { context_window = 262144 }
  [[choice.option]]
  name = "512k"
  meta = { context_window = 524288 }

[[choice]]
name = "effort"
  [[choice.option]]
  name = "as-is"
  [[choice.option]]
  name = "fixed"
  meta = { levels = ["high"], max_output_tokens = 8192 }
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
		if !reflect.DeepEqual(launch.Meta, test.want) {
			t.Errorf("under %s and %s the meta table is\n  %v\nwant\n  %v", test.context, test.effort, launch.Meta, test.want)
		}
	}
}

// A key below the [meta] header is the table's, and cria, which reads none of
// them, cannot say so: both pages an author reads have to.
func TestTheDocsSayWhoseAKeyBelowTheMetaHeaderIs(t *testing.T) {
	entry, err := loadOne(t, "default_port = 9090\n", "backend = \"llama\"\nrepo = \"org/name\"\n[meta]\nreasoning = true\nport = 8080\n")
	if err != nil || entry.Port != 9090 || entry.Meta["port"] != int64(8080) {
		t.Fatalf("a port below [meta] loaded as port %d and meta %v (%v), want it in the table", entry.Port, entry.Meta, err)
	}

	for name, page := range map[string]string{"cria docs": Docs(), "AGENTS.md": string(agentsPage)} {
		words := strings.Join(strings.Fields(strings.ReplaceAll(page, "`", "")), " ")
		if !strings.Contains(words, "a key written below a [meta] header belongs to it") {
			t.Errorf("%s does not say whose a key below [meta] is", name)
		}
	}
}

// The example a new entry starts from states nothing about its model until
// somebody uncomments it, and the line is a valid one when they do.
func TestTheExampleMetaTableIsCommentedOut(t *testing.T) {
	for _, backend := range Backends() {
		example := ExampleEntry(backend)
		entry, err := loadOne(t, "", example)
		if err != nil || entry.Meta != nil {
			t.Errorf("the %q example loaded with the meta table %v (%v), want none", backend, entry.Meta, err)
		}

		uncommented := strings.Replace(example, "\n# meta = ", "\nmeta = ", 1)
		if entry, err = loadOne(t, "", uncommented); err != nil || len(entry.Meta) == 0 {
			t.Errorf("the %q example with its meta line uncommented loaded as %v (%v), want its table", backend, entry.Meta, err)
		}
	}
}

// The page prints the key and its example for the entry and for the option, and
// says that its keys are the exception to the unknown-key rule.
func TestDocsTeachesTheMetaTable(t *testing.T) {
	page := Docs()
	for _, s := range []schema{entrySchema, choiceOptionSchema} {
		k := s.lookup("meta")
		if k == nil {
			t.Fatalf("the schema with the keys %s declares no meta", s.names())
		}
		for _, backend := range Backends() {
			if example := "meta = " + k.exampleFor(backend); !strings.Contains(page, example) {
				t.Errorf("`cria docs` does not hold %q", example)
			}
		}
	}
	if !strings.Contains(page, "choice.option.meta") || !strings.Contains(page, "an unknown key is accepted is a meta table") {
		t.Error("`cria docs` does not document the option's meta, or that its keys are not cria's")
	}
}

// The README shows the table as an entry writes it, and what it shows loads.
func TestTheReadmeShowsAMetaTableThatLoads(t *testing.T) {
	page, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, after, found := strings.Cut(string(page), "in the entry's `meta` table")
	if !found {
		t.Fatal("the README does not say which table an entry's facts go in")
	}
	_, after, _ = strings.Cut(after, "```toml\n")
	shown, _, _ := strings.Cut(after, "```")
	if entry, err := loadOne(t, "", metaEntry+shown); err != nil || len(entry.Meta) == 0 {
		t.Errorf("the README's example\n%s\nloaded with the meta table %v (%v), want one", shown, entry.Meta, err)
	}
}
