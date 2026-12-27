package config

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// The reference `cria docs` prints. Every key, rule and example value on the page
// is read out of the schema definitions in schema.go — the same ones the parser
// checks a file against — so a key cannot exist without appearing here
// (docs/specs/CONFIG.md, docs/cria.md principle 5).

const (
	// docsWidth is the column the page wraps at: wide enough for a rules column
	// that says something, narrow enough to read in a terminal.
	docsWidth = 88
	// docsIndent is the left margin of everything under a section heading.
	docsIndent = 2
	// columnGap separates two columns of a key table.
	columnGap = 2
)

// Docs renders the config reference: the tree layout, one table per schema, a
// complete example for each backend, for each engine and for config.toml, and
// the one command that proves a freshly written entry actually serves. Plain
// text — it reads in a terminal and pastes into a coding agent's context.
func Docs() string {
	return fmt.Sprintf(docsPage,
		keyTable(entrySchema),
		keyTable(metaKeys),
		keyTable(engineSchema),
		keyTable(treeSchema),
		composedFlagsNote(),
		entryExamples(),
		engineExamples(),
		exampleSettings(),
	)
}

// entryExamples is one complete entry file per backend, each under its own
// heading. It walks the registry: a backend cria serves is a backend the page
// teaches, without this file knowing which they are.
func entryExamples() string {
	var sections strings.Builder
	for _, backend := range Backends() {
		sections.WriteString(fmt.Sprintf(exampleEntrySection, backend, ExampleEntry(backend)))
	}
	return sections.String()
}

// engineExamples is one complete engine file per engine — the router included,
// which no entry declares and which is therefore configured here alone.
func engineExamples() string {
	var sections strings.Builder
	for _, engine := range Engines() {
		sections.WriteString(fmt.Sprintf(exampleEngineSection, engine, exampleEngine(engine)))
	}
	return sections.String()
}

// The headings each example file sits under.
const (
	exampleEntrySection  = "EXAMPLE — models/<id>.toml, backend %q\n\n%s\n"
	exampleEngineSection = "EXAMPLE — engines/%s.toml\n\n%s\n"
)

// composedFlagsNote lists the flags cria composes itself, each with the engine
// it belongs to. It reads the same registry the parser refuses them from, so the
// page cannot name a different set than the one a file is held to.
// It is wrapped and indented here rather than left to the bullet it follows: the
// list grows with the engines, and a line of the page may not run off the edge
// whatever cria comes to compose.
//
// A flag two engines compose is named once, with both engines after it: the
// page lists what args may not restate, and a flag listed twice reads as two.
func composedFlagsNote() string {
	var flags []string
	owners := map[string][]string{}
	for _, engine := range engines {
		if _, seen := owners[engine.modelFlag]; !seen {
			flags = append(flags, engine.modelFlag)
		}
		owners[engine.modelFlag] = append(owners[engine.modelFlag], string(engine.id))
	}
	named := make([]string, 0, len(flags)+2)
	for _, flag := range flags {
		named = append(named, fmt.Sprintf("%s (%s)", flag, strings.Join(owners[flag], ", ")))
	}
	joined := strings.Join(append(named, "--host", "--port"), ", ")

	const indent = 6
	var note strings.Builder
	for _, line := range wrapWords(joined, docsWidth-indent) {
		note.WriteString(strings.Repeat(" ", indent) + line + "\n")
	}
	return note.String()
}

const docsPage = `cria config — the tree at ~/.config/cria

You write this tree; cria reads it and drives what it declares. cria never edits a
file here: its only writes are creating the root, models/ and AGENTS.md when they
are missing.

LAYOUT

  ~/.config/cria/
  ├── AGENTS.md            created on first run when missing
  ├── config.toml          tree-wide settings; the file itself is optional
  ├── engines/
  │   └── <engine>.toml    what this machine serves every model of one engine
  │                        with; optional, one file per engine
  └── models/
      └── <id>.toml        one launchable entry per file

  An entry's id is its filename minus .toml — the name "cria start <id>" takes. An
  id holds letters, digits, '-', '_' and '.'; anything else is refused. One file is
  one launchable thing: another model is another entry, while one model run in
  variations declares them as [[choice]] axes inside its own file.

  "cria new <id> [--<backend>]" writes a new entry file holding the example below for
  that backend, llama when none is named, and opens it in $VISUAL or $EDITOR when one
  is set. Writing the file yourself is the same thing.

ENTRY KEYS — models/<id>.toml

%s
META KEYS — the meta table of an entry and of an option

%s
  Each is optional; where one is there, it has this type and this meaning, and a
  value of another type disables the entry. A meta table takes any other key too.

ENGINE KEYS — engines/<engine>.toml

%s
  An entry names the engine that serves it — "llama", "mlx", "vllm", "splash" or
  "script", one server per entry. The router is an engine no entry declares: one
  llama-server per host, serving many models behind one port, and engines/router.toml
  configures it. Its args are what every model it serves starts from, and its own
  flags — how many models may be resident, and the rest — go in router_args.

  Which entries the router serves is in no file here: cria keeps it as its own state.
  "cria router include <id> [choice=option ...]" adds a llama entry under the
  combination you name, which may differ from the one a bare "cria start" uses;
  "cria router exclude <id>" drops it, and "cria router models" lists what it holds.
  Clients ask for it by its entry id. "cria router start", "stop" and "status" drive
  the process.

TREE KEYS — config.toml

%s
ARGS ARE THE SERVER'S OWN FLAGS

  - An args list is the command line the server takes, token for token: what you
    would type after the program name, as TOML strings. Copy the flags out of the
    server's own --help — cria reads none of them and reformats nothing.
  - Take a model's parameters from its provider's own recommendation, and note the
    source in a comment.
  - Write one flag to a line when a value deserves a comment:

      args = [
        "-ngl", "99",
        # 262144 tokens, the whole window for a single slot
        "-c", "262144",
        "--jinja",
      ]

  - Three levels compose into one command line, least specific first:
    engines/<engine>.toml, then the entry, then the options its picks land on. A
    flag written at a more specific level replaces every occurrence of it in the
    levels below and keeps the place of the first one, so an override changes
    what is passed and not the order the files read in.
  - A flag takes the value tokens that follow it with it: overriding "-c 262144"
    with "-c 65536" replaces both tokens. Passing one flag twice inside one list
    is yours to mean — cria hands the list on as written.
  - Two options of different choices may not set the same flag: both are picked
    at once, so there is no winner. Options of one choice share flags freely —
    only one of them is ever picked.
  - cria composes the model reference, the host and the port itself from the keys
    above, so args may not restate them:

%s

THE SCRIPT CONTRACT

  An entry with backend = "script" is served by a script you write, which its program
  names. It is for a server cria has no engine for, and for one that is no process on
  this host, such as containers across a cluster. cria starts, watches and stops the
  script; the script makes whatever it starts live and die with it. It owes cria this:

  - Its command line is <program> --model <repo> --host <host> --port <port>, then the
    args the entry, its engine file and its picks compose, verbatim. HF_TOKEN is in
    its environment when this host holds one.
  - Its own options are args like any other: an image, a node count, an environment
    variable for its server. It takes out the flags it knows and hands the rest to its
    server.
  - It stays in the foreground for as long as its server serves, and exits when the
    server, or any part of it on any machine, is gone. That exit is how cria learns of
    it. What it writes to stdout and stderr is the log.
  - On SIGTERM it ends everything it started, wherever that runs, and then exits. It
    has 60 seconds; after them cria kills the script, and what it had not ended yet
    may go on running.
  - A start first removes what an earlier run left behind, before it starts a server:
    a kill cannot be trapped, and nothing else will remove it. Having removed a server
    that held its port, it waits a second before it starts its own: cria tells the old
    server from the new one by seeing the port refuse a connection between them. Over a
    port that still answers, cria waits those 60 seconds for that, and then ends the
    script and refuses the start.
  - Its server answers /v1/models, /v1/completions and /v1/chat/completions on that
    host and port, and names the model by its repo. A 2xx from /v1/models is what cria
    reads as serving; a cached model has 30 minutes to get there.
  - It serves the model from this host's Hugging Face hub cache. Where another machine
    needs a copy, the script checks for it, and refuses to start without one.
  - <program> --version prints one line, promptly: what serves, as you want it
    recorded.

  Try it before cria does: run in a terminal and interrupted, it leaves nothing
  running anywhere.

HOW THE TREE IS READ

  - Unknown keys and wrong types are errors, never silent defaults: a typo fails
    loudly instead of behaving like something you did not write. The one place
    an unknown key is accepted is a meta table, beside the keys META KEYS lists.
  - An entry file cria refuses disables only itself; the report names the file and
    the offending key. config.toml and the engine files are read by every entry
    they govern, so a broken one is reported and nothing loads until it is fixed.
  - Everything a server takes beyond the composed flags belongs in args, passed
    verbatim. cria types no server flags of its own, so read the server's own
    --help for what goes there.

%s%sEXAMPLE — config.toml

%s
VALIDATE WHAT YOU WROTE

  cria validate <id> [choice=option ...]

  One blocking command, and the machine ends as it began: cria stops whatever server
  holds the entry's port, starts the entry, waits until it serves, asks it for one
  real completion, stops it, and puts the displaced server back under its own picks.
  Nothing on another port is touched.

  0  it serves
  1  it does not; the last line says what failed
  2  cria refused and touched nothing — unknown entry or pick, a missing tool or
     program, or a port held by something it must not stop
  3  the swap was left half done; the last line says what is serving now

  Where the last line names a log, read it: it is the server's own output, and it
  stays after the validation.

  The manual verbs are still there: cria start <id> [--wait] starts one and leaves it
  running, cria status --json reports pid, port, phase, health and log path, and
  cria stop <id> stops it.
`

// keyTable renders one schema as the reference table: name, type, whether the key
// is required, and the rules that govern it. Sub-table keys follow their table
// under their dotted names.
func keyTable(s schema) string {
	rows := append([]docsRow{{name: "key", kind: "type", required: "required", rules: "rules"}}, schemaRows(s, "")...)

	nameWidth, kindWidth, requiredWidth := 0, 0, 0
	for _, row := range rows {
		nameWidth = max(nameWidth, len(row.name))
		kindWidth = max(kindWidth, len(row.kind))
		requiredWidth = max(requiredWidth, len(row.required))
	}
	margin := docsIndent + nameWidth + columnGap + kindWidth + columnGap + requiredWidth + columnGap
	rulesWidth := docsWidth - margin

	var table strings.Builder
	for i, row := range rows {
		if i == 1 {
			table.WriteString(strings.Repeat(" ", docsIndent) +
				dashes(nameWidth) + strings.Repeat(" ", columnGap) +
				dashes(kindWidth) + strings.Repeat(" ", columnGap) +
				dashes(requiredWidth) + strings.Repeat(" ", columnGap) +
				dashes(rulesWidth) + "\n")
		}
		lines := wrapWords(row.rules, rulesWidth)
		table.WriteString(strings.Repeat(" ", docsIndent) +
			pad(row.name, nameWidth) + strings.Repeat(" ", columnGap) +
			pad(row.kind, kindWidth) + strings.Repeat(" ", columnGap) +
			pad(row.required, requiredWidth) + strings.Repeat(" ", columnGap) +
			lines[0] + "\n")
		for _, line := range lines[1:] {
			table.WriteString(strings.Repeat(" ", margin) + line + "\n")
		}
	}
	return table.String()
}

// docsRow is one line of a key table, already flattened: a sub-table's keys carry
// their dotted names, so the table reads as the file does.
type docsRow struct {
	name     string
	kind     string
	required string
	rules    string
}

// schemaRows flattens a schema into table rows, a table's own keys following it.
func schemaRows(s schema, prefix string) []docsRow {
	var rows []docsRow
	for _, k := range s {
		rules := k.backendNote() + k.rules
		rows = append(rows, docsRow{name: prefix + k.name, kind: k.kind.String(), required: k.requiredNote(), rules: rules})
		if k.kind.holdsKeys() {
			rows = append(rows, schemaRows(k.keys, prefix+k.name+".")...)
		}
	}
	return rows
}

// ExampleEntry renders a complete entry file for one backend: every key that
// backend takes, each under the rules that govern it. It is the template an agent
// copies, and it is built from the schema, so a new key joins the template the
// moment it is declared.
//
// It is exported because `cria new` writes it into the tree as a fresh entry
// file: the template someone is handed and the template `cria docs` teaches are
// the same string, not two copies that drift (docs/cria.md, principle 5).
func ExampleEntry(backend Backend) string {
	var file strings.Builder
	writeComment(&file, fmt.Sprintf(exampleEntryPreamble, backend, entrySchema.requiredNames(backend)))
	for _, k := range entrySchema {
		if k.kind.holdsKeys() || !k.takenBy(backend) {
			continue
		}
		if k.uncomment != "" && !k.requiredUnder(backend) {
			writeExampleCommented(&file, k, backend)
			continue
		}
		writeExampleKey(&file, k, backend)
	}
	for _, k := range entrySchema {
		if k.kind.holdsKeys() {
			writeExampleAxis(&file, k, backend)
		}
	}
	return file.String()
}

const exampleEntryPreamble = "A complete models/<id>.toml for the %q backend: every key cria understands, " +
	"each under the rules that govern it. Required: %s. Delete the keys you do not " +
	"need — cria never rewrites this file, so the comments you leave here stay."

// writeExampleCommented writes a key commented out, because its example value would
// be wrong in the entry it is copied into. A program that is not on this host would
// keep the entry from starting. A meta table would state another model's facts,
// and cria, which checks them for their type alone, could not warn about it.
func writeExampleCommented(file *strings.Builder, k key, backend Backend) {
	file.WriteString("\n")
	writeComment(file, k.rulesFor(backend)+". "+k.uncomment)
	file.WriteString("# " + k.name + " = " + k.exampleFor(backend) + "\n")
}

// writeExampleAxis writes an axis the entry could declare, commented out. An
// entry needs none — the template someone is handed has to be launchable as it
// lands — so the block shows the shape and the keys at their example values,
// ready to have the comment markers taken off.
func writeExampleAxis(file *strings.Builder, k key, backend Backend) {
	file.WriteString("\n")
	writeComment(file, strings.TrimRight(k.rules, ".")+". "+exampleAxisNote)
	file.WriteString("#\n")
	for _, line := range exampleBlockLines(k, "", "", backend) {
		if line == "" {
			file.WriteString("#\n")
			continue
		}
		file.WriteString("# " + line + "\n")
	}
}

const exampleAxisNote = "Uncomment the block below to declare one, and repeat its option table for every " +
	"further pick."

// exampleBlockLines renders one [[table]] block and the blocks nested in it as
// the plain TOML an author would write, each key at its example value. Scalar
// keys come before the nested blocks because TOML gives every key after a header
// to that header's table. A key examples carry commented out stays a comment here,
// so uncommenting the block does not switch it on.
func exampleBlockLines(k key, prefix, indent string, backend Backend) []string {
	lines := []string{indent + k.header(prefix)}
	for _, sub := range k.keys {
		if sub.kind.holdsKeys() || !sub.takenBy(backend) {
			continue
		}
		assignment := sub.name + " = " + sub.exampleFor(backend)
		if sub.uncomment != "" {
			lines = append(lines, indent+"# "+sub.uncomment, indent+"# "+assignment)
			continue
		}
		lines = append(lines, indent+assignment)
	}
	for _, sub := range k.keys {
		if !sub.kind.holdsKeys() {
			continue
		}
		lines = append(lines, "")
		lines = append(lines, exampleBlockLines(sub, prefix+k.name+".", indent+"  ", backend)...)
	}
	return lines
}

// exampleEngine renders a complete engines/<engine>.toml for one engine: what
// this machine would serve every model of that engine with, and — for the router
// — what the router process itself runs as. Built from the same definitions the
// parser checks the file against, like every other example here.
func exampleEngine(engine Backend) string {
	var file strings.Builder
	writeComment(&file, enginePreamble(engine))
	for _, k := range engineSchema {
		if !k.takenBy(engine) {
			continue
		}
		writeExampleKey(&file, k, engine)
	}
	return file.String()
}

// enginePreamble opens one engine's example. The router's says something else
// because the file is something else: no entry declares the router, so this file
// is the whole of its configuration, and without it there is no router at all.
func enginePreamble(engine Backend) string {
	if engine == BackendRouter {
		return exampleRouterPreamble
	}
	return fmt.Sprintf(exampleEnginePreamble, engine, engine)
}

const (
	exampleEnginePreamble = "A complete engines/%s.toml: what this machine serves every %q entry with. " +
		"The file is optional and so is every key in it — without one, entries carry their own args alone."

	exampleRouterPreamble = "A complete engines/router.toml: the one router process this host runs. No entry " +
		"declares the router — it serves the models included in it, each of which is an ordinary entry — so " +
		"this file is all of its configuration, and without a port there is no router to start."
)

// exampleSettings renders a complete config.toml. Scalar keys come before any
// table because TOML gives every key after a [table] header to that table; the
// tree settings nest one level, and a deeper table would need this to recurse.
func exampleSettings() string {
	var file strings.Builder
	writeComment(&file, exampleSettingsPreamble)
	for _, k := range treeSchema {
		if k.kind != kindTable {
			writeExampleKey(&file, k, "")
		}
	}
	for _, k := range treeSchema {
		if k.kind != kindTable {
			continue
		}
		file.WriteString("\n")
		writeComment(&file, k.rules)
		file.WriteString(k.header("") + "\n")
		for _, sub := range k.keys {
			writeExampleKey(&file, sub, "")
		}
	}
	return file.String()
}

const exampleSettingsPreamble = "A complete config.toml: the tree-wide settings, every one of them optional — " +
	"and so is the file itself."

// writeExampleKey writes one key of an example file: the rules as a comment, then
// the key at its example value.
func writeExampleKey(file *strings.Builder, k key, backend Backend) {
	file.WriteString("\n")
	writeComment(file, k.rulesFor(backend))
	file.WriteString(k.name + " = " + k.exampleFor(backend) + "\n")
}

// writeComment writes text as TOML comment lines, wrapped to the page width.
func writeComment(file *strings.Builder, text string) {
	for _, line := range wrapWords(text, docsWidth-len("# ")) {
		file.WriteString("# " + line + "\n")
	}
}

// requiredNames lists the keys a backend's file must set, for its example's preamble.
func (s schema) requiredNames(backend Backend) string {
	var names []string
	for _, k := range s {
		if k.requiredUnder(backend) {
			names = append(names, k.name)
		}
	}
	return strings.Join(names, ", ")
}

// wrapWords breaks text into lines of at most width columns, splitting on spaces
// only: a rules line quotes values that must survive intact.
func wrapWords(text string, width int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(text) {
		switch {
		case line == "":
			line = word
		case utf8.RuneCountInString(line)+1+utf8.RuneCountInString(word) <= width:
			line += " " + word
		default:
			lines = append(lines, line)
			line = word
		}
	}
	return append(lines, line)
}

// pad right-pads a column value; every padded column holds ascii names only.
func pad(value string, width int) string {
	return value + strings.Repeat(" ", width-len(value))
}

func dashes(width int) string {
	return strings.Repeat("-", width)
}
