package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cria/internal/config"
	"cria/internal/picks"
	"cria/internal/tools"
)

// namingProgram is a llama entry on testTree's port that names the program
// serving it.
func namingProgram(id, program string) config.Entry {
	entry := testTree().Entries[0]
	entry.ID, entry.Name = id, id
	entry.Path = "/home/u/.config/cria/models/" + id + ".toml"
	entry.Program = program
	return entry
}

// printing is a program that answers whatever it is asked with one line.
func printing(t *testing.T, line string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "llama-server")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho '"+line+"'\n"), 0o755); err != nil {
		t.Fatalf("cannot write %s: %v", path, err)
	}
	return path
}

// A start is refused over the program its entry names, before any port is asked
// about, and the refusal sends the reader to the key (docs/specs/TOOLS.md, A
// program an entry names).
func TestStartRefusesAProgramCriaCannotRun(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatalf("cannot write %s: %v", plain, err)
	}

	for reason, program := range map[string]string{
		"no such file":         filepath.Join(dir, "gone"),
		"it is a directory":    dir,
		"it is not executable": plain,
	} {
		t.Run(reason, func(t *testing.T) {
			entry := namingProgram("qwen-pr", program)
			fake := &fakeServers{record: testRecord()}
			app, _, errOut := newTestApp(&config.Tree{Root: "/home/u/.config/cria", Entries: []config.Entry{entry}}, fake)

			if code := app.start([]string{"qwen-pr"}); code != exitFailure {
				t.Fatalf("exit code %d, want %d", code, exitFailure)
			}
			for _, want := range []string{program + " is missing", reason, "correct `program` in " + entry.Path} {
				if !strings.Contains(errOut.String(), want) {
					t.Errorf("cria printed %q, want it to contain %q", errOut, want)
				}
			}
			if len(fake.asked) != 0 || len(fake.started) != 0 {
				t.Errorf("cria went on to check a port (%v) or spawn (%+v)", fake.asked, fake.started)
			}
		})
	}
}

// With the host's llama-server missing, an entry naming a usable program starts
// and the one beside it is still refused.
func TestStartNeedsOnlyTheProgramItsEntryNames(t *testing.T) {
	tree := testTree()
	tree.Entries = append(tree.Entries, namingProgram("qwen-pr", printing(t, "version: 9000 (8c7957ca3)")))
	fake := &fakeServers{record: testRecord()}
	app, _, errOut := newTestApp(tree, fake)
	app.tools = func(config.Settings) tools.Report {
		report := usableReport()
		report.LlamaServer = tools.Tool{Name: tools.LlamaServer, Status: tools.StatusMissing}
		return report
	}

	if code := app.start([]string{"qwen-pr"}); code != exitOK {
		t.Fatalf("exit code %d, want %d (stderr: %s)", code, exitOK, errOut)
	}
	if code := app.start([]string{"qwen"}); code != exitFailure {
		t.Errorf("the entry the host's llama-server serves exited %d, want %d", code, exitFailure)
	}
	if len(fake.started) != 1 || fake.started[0].ID != "qwen-pr" {
		t.Errorf("cria started %+v, want the entry that names its program alone", fake.started)
	}
}

// A start is judged by the program of the combination it was asked for: the pick
// typed, else the stored one, else the default.
func TestStartUsesTheProgramOfThePickedOption(t *testing.T) {
	entry := testTree().Entries[0]
	entry.Choices = []config.Choice{{Name: "build", Options: []config.ChoiceOption{
		{Name: "host"},
		{Name: "pr", Program: printing(t, "version: 9000 (8c7957ca3)")},
		{Name: "gone", Program: "/nowhere/llama-server"},
	}}}
	tree := &config.Tree{Root: "/home/u/.config/cria", Entries: []config.Entry{entry}}

	for _, test := range []struct {
		name   string
		args   []string
		stored config.Selection
		option string // the option the start carries; empty when it is refused
		refuse string
	}{
		{name: "the pick typed", args: []string{"qwen", "build=pr"}, option: "pr"},
		{name: "the stored pick", args: []string{"qwen"}, stored: config.Selection{"build": "pr"}, option: "pr"},
		{name: "the default", args: []string{"qwen"}, refuse: "llama-server is missing"},
		{name: "a pick whose program is not there", args: []string{"qwen", "build=gone"}, stored: config.Selection{"build": "pr"}, refuse: "/nowhere/llama-server is missing"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := &fakeServers{record: testRecord()}
			app, _, errOut := newTestApp(tree, fake)
			app.picksStore = func() (picks.Picks, error) { return picks.Picks{"qwen": test.stored}, nil }
			// With the host's own missing, only a combination that names a program starts.
			app.tools = func(config.Settings) tools.Report {
				return tools.Report{LlamaServer: tools.Tool{Name: tools.LlamaServer, Status: tools.StatusMissing}}
			}

			code := app.start(test.args)

			if test.refuse != "" {
				if code != exitFailure || !strings.Contains(errOut.String(), test.refuse) || len(fake.started) != 0 {
					t.Errorf("the start exited %d saying %q and started %d, want it refused over %q", code, errOut, len(fake.started), test.refuse)
				}
				return
			}
			if code != exitOK || len(fake.picked) != 1 || fake.picked[0]["build"] != test.option {
				t.Errorf("the start exited %d (%s) carrying %v, want build=%s", code, errOut, fake.picked, test.option)
			}
		})
	}
}
