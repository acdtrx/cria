package serve

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/picks"
	"cria/internal/procs"
	"cria/internal/tools"
)

// fitVersion is what a llama.cpp cria may use prints for --version, and oldVersion
// what one below the hub-cache build does.
const (
	fitVersion = "version: 9000 (8c7957ca3)"
	oldVersion = "version: 7000 (0f1e2d3c4)"
)

// naming is an entry served by a program of its own, which prints what a test
// gives it when it is asked anything.
func naming(t *testing.T, entry config.Entry, printed string) config.Entry {
	t.Helper()
	entry.Program = filepath.Join(t.TempDir(), "server")
	program(t, entry.Program, "echo '"+printed+"'")
	return entry
}

// noCheck is a tool check that must not run: an entry that names its program is
// not asked about the host's.
func noCheck(t *testing.T) func() tools.Report {
	return func() tools.Report {
		t.Error("cria checked the host's tools for an entry that names its own program")
		return tools.Report{}
	}
}

// A named program replaces the first word of the command line and nothing else,
// under every backend, and that line is what a start spawns and records
// (docs/specs/CONFIG.md, The program an entry names).
func TestANamedProgramIsTheFirstWordAndNothingElseChanges(t *testing.T) {
	for _, backend := range config.Backends() {
		t.Run(string(backend), func(t *testing.T) {
			plain := llamaEntry()
			plain.Backend = backend
			if backend == config.BackendMLX || backend == config.BackendVLLM {
				plain.Quant = ""
			}
			own := composedFor(t, plain, nil)
			entry := naming(t, plain, fitVersion)

			named := composedFor(t, entry, nil)

			if named[0] != entry.Program || !slices.Equal(named[1:], own[1:]) {
				t.Errorf("the entry composes\n  %v\nwant %s and then the backend's own line\n  %v", named, entry.Program, own)
			}
			host := &fakeHost{}
			record, spawner := startOne(t, newManager(t, host), host, entry, 4242)
			if !slices.Equal(spawner.last().Command, named) || !slices.Equal(record.Command, named) {
				t.Errorf("the start ran\n  %v\nand recorded\n  %v\nwant\n  %v", spawner.last().Command, record.Command, named)
			}
		})
	}
}

// An entry is startable or not by its own program: with the host's llama-server
// missing, the one that names a usable program starts, its record carrying what
// that program printed, and the one beside it is refused as before.
func TestAnEntryNamingAProgramStartsWithoutTheHostsTool(t *testing.T) {
	missing := func() tools.Report {
		return tools.Report{LlamaServer: tools.Tool{Name: tools.LlamaServer, Status: tools.StatusMissing}}
	}
	entry := naming(t, llamaEntry(), fitVersion)
	host := &fakeHost{alive: map[int]procs.Identity{4242: identityOf(entry.Program)}}
	manager := newManager(t, host)
	manager.version = tools.LaunchVersion
	spawner := &fakeSpawner{pid: 4242}
	manager.spawn = spawner.launch

	beside := llamaEntry()
	beside.ID, beside.Port = "gemma", 8081
	var refused *engine.ToolError
	if _, err := StartEntry(manager, beside, nil, missing, nil); !errors.As(err, &refused) || refused.Tool.Name != tools.LlamaServer {
		t.Errorf("the entry with no program of its own answered %v, want the host's llama-server missing", err)
	}

	record, err := StartEntry(manager, entry, nil, noCheck(t), nil)
	if err != nil {
		t.Fatalf("the entry that names its program was refused: %v", err)
	}
	if len(spawner.launches) != 1 || record.Command[0] != entry.Program {
		t.Errorf("the start spawned %d servers and recorded %v, want one of %s", len(spawner.launches), record.Command, entry.Program)
	}
	if record.BackendVersion != fitVersion {
		t.Errorf("the record holds the version %q, want what the entry's program printed", record.BackendVersion)
	}
}

// What a start asks of a named program, it asks before the spawn: that it can be
// run, and for a llama entry that its build shares the hub cache. Each refusal
// names the program, and one standing in for another backend's is asked no build.
func TestAStartRefusesAProgramItMayNotUse(t *testing.T) {
	gone := llamaEntry()
	gone.Program = "/nowhere/llama-server"

	for name, test := range map[string]struct {
		entry  config.Entry
		status tools.Status
		want   []string
	}{
		"it is not there":            {gone, tools.StatusMissing, []string{"no such file", "correct `program` in " + gone.Path}},
		"its build is too old":       {naming(t, llamaEntry(), oldVersion), tools.StatusOutdated, []string{"build 7000", "upgrade llama.cpp to build 8498"}},
		"its build cannot be read":   {naming(t, llamaEntry(), "a server"), tools.StatusUnverified, []string{"reported no build number"}},
		"it stands in for mlx alone": {naming(t, mlxEntry(), "a server"), tools.StatusFound, nil},
	} {
		t.Run(name, func(t *testing.T) {
			host := &fakeHost{alive: map[int]procs.Identity{4242: identityOf(test.entry.Program)}}
			manager := newManager(t, host)
			spawner := &fakeSpawner{pid: 4242}
			manager.spawn = spawner.launch

			_, err := StartEntry(manager, test.entry, nil, noCheck(t), nil)

			if test.status == tools.StatusFound {
				if err != nil || len(spawner.launches) != 1 {
					t.Errorf("the start answered %v and spawned %d servers, want it started", err, len(spawner.launches))
				}
				return
			}
			var refused *engine.ToolError
			if !errors.As(err, &refused) || refused.Tool.Status != test.status {
				t.Fatalf("the start answered %v, want the program %s", err, test.status)
			}
			for _, want := range append(test.want, test.entry.Program) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal reads %q, want it to carry %q", err, want)
				}
			}
			if len(spawner.launches) != 0 {
				t.Errorf("the refused start spawned %d servers", len(spawner.launches))
			}
		})
	}
}

// Before a stop, the next launch's program is held to the start's own check, its
// build included: anything less would stop a server and then refuse to start it.
func TestStartableHoldsTheProgramToTheStartsOwnCheck(t *testing.T) {
	if err := Startable(naming(t, llamaEntry(), fitVersion), nil, noCheck(t)); err != nil {
		t.Errorf("an entry whose program is fit reads as unstartable: %v", err)
	}

	gone := llamaEntry()
	gone.Program = filepath.Join(t.TempDir(), "gone")
	for status, entry := range map[tools.Status]config.Entry{
		tools.StatusMissing:    gone,
		tools.StatusOutdated:   naming(t, llamaEntry(), oldVersion),
		tools.StatusUnverified: naming(t, llamaEntry(), "a server"),
	} {
		var refused *engine.ToolError
		if err := Startable(entry, nil, noCheck(t)); !errors.As(err, &refused) || refused.Tool.Status != status {
			t.Errorf("an entry whose program is %s answered %v, want it refused over that", status, err)
		}
	}

	if err := Startable(llamaEntry(), nil, func() tools.Report {
		return tools.Report{LlamaServer: tools.Tool{Name: tools.LlamaServer, Status: tools.StatusMissing}}
	}); !errors.As(err, new(*engine.ToolError)) {
		t.Errorf("an entry with the host's program missing answered %v, want it refused", err)
	}
}

// Putting a displaced server back is a start like another: its program is asked
// first, and the failure still says what could not be put back.
func TestARestoreAsksTheEntrysProgramFirst(t *testing.T) {
	entry := naming(t, llamaEntry(), oldVersion)
	manager := newManager(t, &fakeHost{})
	spawner := &fakeSpawner{pid: 4343}
	manager.spawn = spawner.launch

	_, err := manager.Restore(treeOf(entry), Record{EntryID: entry.ID, Backend: entry.Backend, Port: 8080}, usableReport())

	if !errors.As(err, new(*engine.ToolError)) || !strings.Contains(err.Error(), "cannot put qwen back on port 8080") {
		t.Errorf("the restore answered %v, want it refused over the program", err)
	}
	if len(spawner.launches) != 0 {
		t.Errorf("the refused restore spawned %d servers", len(spawner.launches))
	}
}

// The router is one llama-server and serves every model with itself, so an
// included entry that names a program is skipped saying so, and the models beside
// it compose as they would without it.
func TestTheRouterSkipsAnEntryThatNamesItsProgram(t *testing.T) {
	manager := newManager(t, &fakeHost{})
	beside := llamaEntry()
	routerStore(t, manager, including(beside.ID))
	alone, err := manager.RouterModels(routerTree(routerConfig(), beside))
	if err != nil {
		t.Fatalf("reading what the router serves: %v", err)
	}

	own := llamaEntry()
	own.ID, own.Repo, own.Program = "qwen-pr", "org/New-Model-GGUF", "/src/llama.cpp-pr/build/bin/llama-server"
	routerStore(t, manager, including(beside.ID, own.ID))
	models, err := manager.RouterModels(routerTree(routerConfig(), beside, own))
	if err != nil {
		t.Fatalf("reading what the router serves: %v", err)
	}

	if len(models.Skipped) != 1 || models.Skipped[0].ID != own.ID || !strings.Contains(models.Skipped[0].Reason, "a program of its own ("+own.Program+")") {
		t.Errorf("the router skipped %+v, want %s alone, over its program", models.Skipped, own.ID)
	}
	if models.Preset != alone.Preset || !slices.Equal(servedIDs(models), servedIDs(alone)) {
		t.Errorf("the preset is\n%s\nwant the one without the skipped entry\n%s", models.Preset, alone.Preset)
	}
}

// including is a router store holding these entries under their own defaults.
func including(ids ...string) picks.Router {
	held := picks.Router{}
	for _, id := range ids {
		held.Include(id, nil)
	}
	return held
}

// buildsEntry is an entry with a choice between the host's own build and one its
// option names.
func buildsEntry(program string) config.Entry {
	entry := llamaEntry()
	entry.Choices = []config.Choice{{Name: "build", Options: []config.ChoiceOption{{Name: "host"}, {Name: "pr", Program: program}}}}
	return entry
}

// The picked option decides which program a start spawns, and nothing else in the
// line changes with it.
func TestThePickedOptionsProgramIsWhatAStartSpawns(t *testing.T) {
	entry := buildsEntry(naming(t, llamaEntry(), fitVersion).Program)
	own := composedFor(t, entry, config.Selection{"build": "host"})

	host := &fakeHost{}
	record, spawner := startPicked(t, newManager(t, host), host, entry, config.Selection{"build": "pr"}, 4242)
	want := append([]string{entry.Choices[0].Options[1].Program}, own[1:]...)
	if !slices.Equal(spawner.last().Command, want) || !slices.Equal(record.Command, want) {
		t.Errorf("the start ran\n  %v\nand recorded\n  %v\nwant\n  %v", spawner.last().Command, record.Command, want)
	}

	host = &fakeHost{}
	if _, spawner = startOne(t, newManager(t, host), host, entry, 4242); !slices.Equal(spawner.last().Command, own) {
		t.Errorf("a start under the default ran\n  %v\nwant the host's own program\n  %v", spawner.last().Command, own)
	}
}

// A path cria cannot run costs the combination that picks it, and no other.
func TestAnOptionsMissingProgramRefusesItsCombinationAlone(t *testing.T) {
	entry := buildsEntry("/nowhere/llama-server")
	host := &fakeHost{alive: map[int]procs.Identity{4242: identityOf("/opt/homebrew/bin/llama-server")}}
	manager := newManager(t, host)
	spawner := &fakeSpawner{pid: 4242}
	manager.spawn = spawner.launch
	pr, own := config.Selection{"build": "pr"}, config.Selection{"build": "host"}

	var refused *engine.ToolError
	if _, err := StartEntry(manager, entry, pr, noCheck(t), nil); !errors.As(err, &refused) || refused.Tool.Status != tools.StatusMissing {
		t.Errorf("the start of the combination naming it answered %v, want the program missing", err)
	}
	if err := Startable(entry, pr, noCheck(t)); !errors.As(err, new(*engine.ToolError)) {
		t.Errorf("before a stop that combination answered %v, want it refused", err)
	}
	if len(spawner.launches) != 0 {
		t.Fatalf("the refused start spawned %d servers", len(spawner.launches))
	}

	if err := Startable(entry, own, usableReport); err != nil {
		t.Errorf("before a stop the other combination was refused: %v", err)
	}
	if _, err := StartEntry(manager, entry, own, usableReport, nil); err != nil || len(spawner.launches) != 1 {
		t.Errorf("the other combination answered %v and spawned %d servers, want it started", err, len(spawner.launches))
	}
}

// What the router skips is the combination it holds an entry under, so the same
// entry is served under the option that names no program.
func TestTheRouterSkipsOnlyTheCombinationThatNamesAProgram(t *testing.T) {
	manager := newManager(t, &fakeHost{})
	entry := buildsEntry("/src/llama.cpp-pr/build/bin/llama-server")
	for option, skipped := range map[string]bool{"host": false, "pr": true} {
		held := picks.Router{}
		held.Include(entry.ID, config.Selection{"build": option})
		routerStore(t, manager, held)

		models, err := manager.RouterModels(routerTree(routerConfig(), entry))
		if err != nil {
			t.Fatalf("reading what the router serves: %v", err)
		}
		if got := len(models.Skipped) == 1; got != skipped || (len(models.Served) == 1) == skipped {
			t.Errorf("held under %s the router serves %v and skips %+v", option, servedIDs(models), models.Skipped)
		}
		if got := models.Held.Picks(entry.ID)["build"]; got != option {
			t.Errorf("the reading carries the pick %q, want the %s it is held under", got, option)
		}
	}
}
