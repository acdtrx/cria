package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cria/internal/config"
	"cria/internal/picks"
	"cria/internal/serve"
	"cria/internal/tools"
)

// programFrame is the serve view with the cursor on qwen, whose file names a
// program at the path returned. Nothing is there until a test puts it.
func programFrame(t *testing.T, fake *fakeServers) (model, *testHost, string) {
	t.Helper()
	program := filepath.Join(t.TempDir(), "llama-server")
	frame, world, _ := testFrameOn(t, newTestHost(fake))
	world.tree, world.cache = testTree(), cachedQwen()
	world.tree.Entries[2].Program = program
	return load(t, frame).reselect(1), world, program
}

// built puts a program at a path that prints a build cria may use.
func built(t *testing.T, path string) {
	t.Helper()
	builtPrinting(t, path, "version: 9000 (8c7957ca3)")
}

// builtPrinting puts a program at a path that prints one line whatever it is asked.
func builtPrinting(t *testing.T, path, line string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho '"+line+"'\n"), 0o755); err != nil {
		t.Fatalf("cannot write %s: %v", path, err)
	}
}

// An entry whose program is not there stays listed, with the path and the reason
// where its command line would be, and nothing is claimed about the entries
// beside it (docs/specs/TOOLS.md, A program an entry names). The path is looked at
// on every read of the tree, so a build that lands shows on the next one.
func TestDetailShowsWhyAnEntrysProgramCannotRun(t *testing.T) {
	frame, world, program := programFrame(t, &fakeServers{})
	qwen, gemma := world.tree.Entries[2], world.tree.Entries[0]

	rows := list(frame, 10)
	if !slices.ContainsFunc(rows, func(row string) bool {
		return strings.Contains(row, " "+qwen.ID+" ") && strings.Contains(row, qwen.Repo)
	}) {
		t.Errorf("the list draws %q, want a row for %s", rows, qwen.ID)
	}
	shown, refused := frame.composedCommand(qwen, nil)
	if !refused || !strings.Contains(shown, program+" is missing") || !strings.Contains(shown, "no such file") {
		t.Errorf("the pane shows %q, want the path and that no file is there", shown)
	}
	detail := plain(strings.Join(frame.detailLines(600, 30), "\n"))
	if !strings.Contains(detail, shown) {
		t.Errorf("the detail pane does not carry %q:\n%s", shown, detail)
	}
	if _, refused := frame.composedCommand(gemma, nil); refused {
		t.Error("the entry beside it reads as unstartable too")
	}

	built(t, program)
	if _, refused := frame.composedCommand(qwen, nil); !refused {
		t.Error("the pane looked at the file while drawing, want the last read's finding")
	}
	frame = load(t, frame)
	if shown, refused := frame.composedCommand(qwen, nil); refused || !strings.HasPrefix(shown, program+" -hf ") {
		t.Errorf("with the program built the pane shows %q, want its command line", shown)
	}
}

// A path no read of the tree has looked at is said to be that: neither a command
// line, which would claim the file runs, nor a reason it does not.
func TestDetailSaysWhenNobodyHasLookedAtAProgram(t *testing.T) {
	frame, world := serveFrame(t)
	entry := world.tree.Entries[2]
	entry.Program = filepath.Join(t.TempDir(), "llama-server")
	built(t, entry.Program)

	shown, refused := frame.composedCommand(entry, nil)

	if !refused || !strings.Contains(shown, "has not looked at "+entry.Program) {
		t.Errorf("the pane shows %q, want it to say nobody has looked at the program", shown)
	}
	if strings.Contains(shown, "-hf") || strings.Contains(shown, "missing") {
		t.Errorf("the pane shows %q, want no verdict on a file nobody has looked at", shown)
	}
}

// With the host's own tool missing, the pane shows the line a start would spawn
// for the entry that names its program, and the refusal for the one that does
// not.
func TestDetailComposesANamedProgramWithoutTheHostsTool(t *testing.T) {
	frame, world, _ := testFrameOn(t, newTestHost(&fakeServers{}))
	world.tree, world.cache = testTree(), cachedQwen()
	program := filepath.Join(t.TempDir(), "llama-server")
	built(t, program)
	world.tree.Entries[2].Program = program
	world.report.LlamaServer = missingLlamaServer()
	frame = load(t, frame).reselect(1)
	qwen, gemma := world.tree.Entries[2], world.tree.Entries[0]

	launch, err := config.Resolve(qwen, nil)
	if err != nil {
		t.Fatalf("resolving the entry: %v", err)
	}
	want, err := serve.ComposedCommand(qwen, launch, world.report, tools.Runnable)
	if err != nil {
		t.Fatalf("composing the entry's command: %v", err)
	}
	if shown, refused := frame.composedCommand(qwen, nil); refused || shown != strings.Join(want, " ") || want[0] != program {
		t.Errorf("the pane shows %q, want what a start spawns: %q", shown, want)
	}
	if shown, refused := frame.composedCommand(gemma, nil); !refused || !strings.Contains(shown, "llama-server is missing") {
		t.Errorf("the entry with no program of its own shows %q, want the host's tool missing", shown)
	}
}

// A restart stops nothing it could not start again: the program the entry names,
// or the host's own, is checked before the running server is touched.
func TestRestartRefusesBeforeTheStopWhenTheProgramMayNotBeUsed(t *testing.T) {
	live := serve.StatusListing{Servers: []serve.Status{liveStatus(serve.PhaseRunning)}}

	for name, test := range map[string]struct {
		frame func(*testing.T, *fakeServers) model
		want  string
	}{
		"the entry's own is gone": {func(t *testing.T, fake *fakeServers) model {
			frame, _, _ := programFrame(t, fake)
			return frame
		}, "no such file"},
		"the entry's own is too old": {func(t *testing.T, fake *fakeServers) model {
			frame, _, program := programFrame(t, fake)
			builtPrinting(t, program, "version: 7000 (0f1e2d3c4)")
			return frame
		}, "upgrade llama.cpp to build 8498"},
		"the entry's own has no build cria can read": {func(t *testing.T, fake *fakeServers) model {
			frame, _, program := programFrame(t, fake)
			builtPrinting(t, program, "a server")
			return frame
		}, "reported no build number"},
		"the host's is missing": {func(t *testing.T, fake *fakeServers) model {
			frame, world, _ := startFrame(t, fake)
			world.report.LlamaServer = missingLlamaServer()
			return frame
		}, "llama-server is missing"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeServers{listing: live}
			frame := test.frame(t, fake).observed(snapshotMsg{listing: live})

			frame, cmd := press(t, frame, typed('r'))
			frame = answer(t, frame, cmd)

			if len(fake.stopped) != 0 || len(fake.started) != 0 {
				t.Errorf("the refused restart stopped %v and started %v, want the server left running", fake.stopped, fake.started)
			}
			if !frame.alert.bad || !strings.Contains(frame.alert.text, test.want) {
				t.Errorf("the frame says %q, want it to carry %q", frame.alert.text, test.want)
			}
			if verb := frame.pending.verb("qwen"); verb != "" {
				t.Errorf("the box still says qwen is %q after the refusal", verb)
			}
		})
	}
}

// A restart that goes through asks the host's tools once for both of its legs,
// and not at all for an entry that names its own program.
func TestARestartChecksTheHostsToolsAtMostOnce(t *testing.T) {
	live := serve.StatusListing{Servers: []serve.Status{liveStatus(serve.PhaseRunning)}}
	restarted := func(t *testing.T, frame model, world *testHost, fake *fakeServers) int {
		t.Helper()
		checked := world.checks
		frame, cmd := press(t, frame.observed(snapshotMsg{listing: live}), typed('r'))
		frame = answer(t, frame, cmd)
		if !slices.Equal(fake.stopped, []string{"qwen"}) || !slices.Equal(fake.started, []string{"qwen"}) {
			t.Errorf("the restart stopped %v and started %v (%q), want qwen once each", fake.stopped, fake.started, frame.alert.text)
		}
		return world.checks - checked
	}

	fake := &fakeServers{listing: live}
	frame, world, _ := startFrame(t, fake)
	if asked := restarted(t, frame, world, fake); asked != 1 {
		t.Errorf("the restart checked the host's tools %d times, want once", asked)
	}

	fake = &fakeServers{listing: live}
	frame, world, program := programFrame(t, fake)
	built(t, program)
	if asked := restarted(t, frame, world, fake); asked != 0 {
		t.Errorf("the restart of an entry with its own program checked the host's tools %d times, want none", asked)
	}
}

// Every option's program has been looked at by the time it is picked: the pane
// refuses the combination whose file is gone from the first frame that shows it,
// and composes the others.
func TestDetailJudgesTheProgramOfThePickedOption(t *testing.T) {
	frame, world, _ := testFrameOn(t, newTestHost(&fakeServers{}))
	world.tree, world.cache = testTree(), cachedQwen()
	dir := t.TempDir()
	usable, gone := filepath.Join(dir, "usable"), filepath.Join(dir, "gone")
	built(t, usable)
	entry := &world.tree.Entries[2]
	entry.Choices = []config.Choice{{Name: "build", Options: []config.ChoiceOption{
		{Name: "host"}, {Name: "usable", Program: usable}, {Name: "gone", Program: gone},
	}}}
	frame = load(t, frame).reselect(1)

	for option, test := range map[string]struct {
		program string
		refused bool
		shown   string
	}{
		"host":   {"", false, "/opt/homebrew/bin/llama-server -hf "},
		"usable": {usable, false, usable + " -hf "},
		"gone":   {gone, true, gone + " is missing"},
	} {
		frame.stored = picks.Picks{"qwen": {"build": option}}
		shown, refused := frame.composedCommand(*entry, frame.picks(*entry))
		if refused != test.refused || !strings.HasPrefix(shown, test.shown) {
			t.Errorf("under %s the pane shows %q (refused: %v), want %q", option, shown, refused, test.shown)
		}
		detail := strings.Join(frame.detailLines(600, 30), "\n")
		row := labelStyle.Render(fit("program", detailLabelWidth)) + pickedFactStyle.Render(test.program)
		if test.program != "" && !strings.Contains(detail, row) {
			t.Errorf("under %s the pane does not show the option's program as picked:\n%s", option, plain(detail))
		}
	}
}
