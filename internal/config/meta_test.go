package config

import (
	"errors"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const metaEntry = "backend = \"llama\"\nrepo = \"org/name\"\nport = 8080\n"

// metaOption opens an option for a meta key to be written in.
const metaOption = "[[choice]]\nname = \"ctx\"\n  [[choice.option]]\n  name = \"long\"\n  "

// Under a key cria does not define every plain value loads as the file wrote it, on
// the entry and on an option alike (docs/specs/CONFIG.md, The meta table).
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

// definedMeta is each key cria defines, at a value of its type as TOML spells it and
// as it loads.
var definedMeta = map[string]struct {
	spelled string
	loaded  any
}{
	"context_window":    {"131072", int64(131072)},
	"max_output_tokens": {"32768", int64(32768)},
	"slots":             {"1", int64(1)},
	"reasoning":         {"false", false},
	"reasoning_levels":  {`["low", "high"]`, []any{"low", "high"}},
	"vision":            {"true", true},
}

func TestEachDefinedKeyLoadsWithAValueOfItsType(t *testing.T) {
	if len(definedMeta) != len(metaKeys) {
		t.Errorf("cria defines %s, and %d keys are tested", metaKeys.names(), len(definedMeta))
	}
	var together []string
	all := map[string]any{}
	for key, value := range definedMeta {
		line := "meta = { " + key + " = " + value.spelled + " }\n"
		entry, err := loadOne(t, "", metaEntry+line+metaOption+line)
		if err != nil {
			t.Errorf("%s = %s was refused: %v", key, value.spelled, err)
			continue
		}
		want := map[string]any{key: value.loaded}
		if option := entry.Choices[0].Options[0]; !reflect.DeepEqual(entry.Meta, want) || !reflect.DeepEqual(option.Meta, want) {
			t.Errorf("%s = %s loads as %#v and on an option as %#v", key, value.spelled, entry.Meta, option.Meta)
		}
		together = append(together, key+" = "+value.spelled)
		all[key] = value.loaded
	}

	// Each key is checked alone: levels beside a model that does not reason load.
	entry, err := loadOne(t, "", metaEntry+"meta = { "+strings.Join(together, ", ")+" }\n")
	if err != nil || !reflect.DeepEqual(entry.Meta, all) {
		t.Errorf("the keys together load as %#v (%v), want %#v", entry.Meta, err, all)
	}
}

func TestADefinedKeyOfAnotherTypeDisablesItsEntryAlone(t *testing.T) {
	refused := map[string]map[string]string{
		"reasoning_levels": {
			`"high"`:       "want string[], got string",
			`true`:         "want string[], got boolean",
			`3`:            "want string[], got integer",
			`{ a = "b" }`:  "want string[], got table",
			`["high", 2]`:  "element 1: want string, got integer",
			`[true]`:       "element 0: want string, got boolean",
			`[["a"]]`:      "element 0: want string, got array",
			`[{ a = "b"}]`: "element 0: want string, got table",
		},
	}
	for _, key := range []string{"context_window", "max_output_tokens", "slots"} {
		refused[key] = map[string]string{
			`"131072"`:   "want integer, got string",
			`131072.0`:   "want integer, got float",
			`inf`:        "want integer, got float",
			`true`:       "want integer, got boolean",
			`[1]`:        "want integer, got array",
			`0`:          "want an integer above 0, got 0",
			`-1`:         "want an integer above 0, got -1",
			`2026-12-22`: "want integer, got local date",
		}
	}
	for _, key := range []string{"reasoning", "vision"} {
		refused[key] = map[string]string{
			`"true"`:     "want boolean, got string",
			`1`:          "want boolean, got integer",
			`1.0`:        "want boolean, got float",
			`[true]`:     "want boolean, got array",
			`{ a = 1 }`:  "want boolean, got table",
			`2026-12-22`: "want boolean, got local date",
		}
	}
	if len(refused) != len(metaKeys) {
		t.Errorf("cria defines %s, and %d keys are tested", metaKeys.names(), len(refused))
	}

	for key, values := range refused {
		for value, says := range values {
			for at, opening := range map[string]string{"meta": "", "choice.option.meta": metaOption} {
				t.Run(key+" = "+value+" in "+at, func(t *testing.T) {
					err := refusedAlone(t, metaEntry+opening+"meta = { note = 1, "+key+" = "+value+" }\n")
					var refused *KeyError
					if want := strconv.Quote(key) + ": " + says; !errors.As(err, &refused) || refused.Key != at || refused.Reason != want {
						t.Errorf("it was refused with %v, want key %q: %s", err, at, want)
					}
				})
			}
		}
	}
}

// refusedAlone loads one entry cria refuses beside one it takes, and is the
// refusal: the other entry has to load.
func refusedAlone(t *testing.T, content string) error {
	t.Helper()
	tree, err := Load(writeTree(t, map[string]string{"models/bad.toml": content, "models/plain.toml": metaEntry}))
	if err != nil {
		t.Fatalf("it failed the whole tree: %v", err)
	}
	if len(tree.Entries) != 1 || tree.Entries[0].ID != "plain" || len(tree.Broken) != 1 {
		t.Fatalf("it left the entries %v and the broken %v, want the other entry alone loaded", tree.Entries, tree.Broken)
	}
	return tree.Broken[0].Err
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
				err := refusedAlone(t, metaEntry+opening+test.line+"\n")
				var refused *KeyError
				if !errors.As(err, &refused) || refused.Key != key || refused.Reason != test.says {
					t.Errorf("it was refused with %v, want key %q: %s", err, key, test.says)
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

// An empty list is a value like any other: it is how a pick says that its launch
// takes no level.
func TestAnEmptyListOfLevelsReplacesTheEntrys(t *testing.T) {
	entry, err := loadOne(t, "", metaEntry+"meta = { reasoning_levels = [\"low\", \"high\"] }\n"+metaOption+"meta = { reasoning_levels = [] }\n")
	if err != nil {
		t.Fatalf("the entry was refused: %v", err)
	}
	launch, err := Resolve(entry, Selection{"ctx": "long"})
	if want := map[string]any{"reasoning_levels": []any{}}; err != nil || !reflect.DeepEqual(launch.Meta, want) {
		t.Errorf("the launch's table is %#v (%v), want %#v", launch.Meta, err, want)
	}
}

// A key below the [meta] header is the table's, and cria, which accepts any key
// there, cannot say so: both pages an author reads have to.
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

// The page prints the key and its example for the entry and for the option, points
// both at the table of the keys cria defines, and says that the others are the
// exception to the unknown-key rule.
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
		t.Error("`cria docs` does not document the option's meta, or that it takes other keys")
	}
	defined := "META KEYS — the meta table of an entry and of an option\n\n" + keyTable(metaKeys)
	if !strings.Contains(page, defined) {
		t.Errorf("`cria docs` does not hold\n%s", defined)
	}
	for _, s := range []schema{entrySchema, choiceOptionSchema} {
		if rules := s.lookup("meta").rules; !strings.Contains(rules, "META KEYS in `cria docs`") {
			t.Errorf("a meta row does not point at the defined keys: %s", rules)
		}
	}
	if rules := choiceOptionSchema.lookup("meta").rules; !strings.HasPrefix(rules, "laid over the entry's meta table") {
		t.Errorf("the option's row does not say what its table is laid over: %s", rules)
	}
	if words := strings.Join(strings.Fields(string(agentsPage)), " "); !strings.Contains(words,
		"goes in the entry's `meta` table, and a picked option's `meta` is laid over it") {
		t.Error("AGENTS.md does not say which tables a model's facts go in")
	}
}

// The table a reader looks a defined key up in: its name, its type as TOML names
// it, and what it means.
func TestTheMetaKeysTableGivesEachKeyItsType(t *testing.T) {
	rows := strings.Split(keyTable(metaKeys), "\n")
	for key, kind := range map[string]string{
		"context_window": "integer", "max_output_tokens": "integer", "slots": "integer",
		"reasoning": "boolean", "reasoning_levels": "string[]", "vision": "boolean",
	} {
		if !slices.ContainsFunc(rows, func(row string) bool {
			cells := strings.Fields(row)
			return len(cells) > 3 && cells[0] == key && cells[1] == kind
		}) {
			t.Errorf("the table has no row giving %s as %s:\n%s", key, kind, strings.Join(rows, "\n"))
		}
	}
	for _, k := range metaKeys {
		if k.kind == kindInteger && k.accepts(int64(0)) != nil && !strings.HasPrefix(k.rules, "above 0;") {
			t.Errorf("%s refuses 0 and its row does not say so: %s", k.name, k.rules)
		}
	}
}

// The README shows the table as an entry writes it, what it shows loads, and it
// names every key cria defines.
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
	for _, k := range metaKeys {
		if !strings.Contains(string(page), "`"+k.name+"`") {
			t.Errorf("the README does not name %s", k.name)
		}
	}
}
