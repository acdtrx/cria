package serve

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cria/internal/config"
	"cria/internal/procs"
	"cria/internal/tools"
)

// program writes an executable that runs one shell body, for the starts that ask
// a program its version.
func program(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("writing the program %s: %v", path, err)
	}
}

// Every start asks the program it is about to spawn what it is, whichever
// backend serves the entry, and the record keeps the answer: a program upgraded
// under the running server changes nothing in it (docs/specs/TOOLS.md, The
// version a launch records).
func TestAStartRecordsTheVersionOfTheProgramItLaunches(t *testing.T) {
	for _, backend := range config.Backends() {
		t.Run(string(backend), func(t *testing.T) {
			dir := t.TempDir()
			path, trail := filepath.Join(dir, "server"), filepath.Join(dir, "trail")
			program(t, path, `echo "asked $*" >> `+trail+`; echo "  `+string(backend)+` 1.8.0  "`)
			found := tools.Tool{Status: tools.StatusFound, Path: path, Build: 9000}

			host := &fakeHost{}
			manager := newManager(t, host)
			manager.version = tools.LaunchVersion
			manager.spawn = func(launch) (int, error) {
				asked, err := os.ReadFile(trail)
				if err != nil || string(asked) != "asked --version\n" {
					t.Errorf("at the spawn the program had been run as %q (%v), want --version, once", asked, err)
				}
				return 4242, nil
			}
			entry := llamaEntry()
			entry.Backend, entry.Quant = backend, ""
			if backend == config.BackendScript {
				entry.Program = path // the one program it has
			}
			if _, err := manager.Start(entry, nil, tools.Report{LlamaServer: found, MLXLMServer: found, VLLM: found, Splash: found}); err != nil {
				t.Fatalf("starting: %v", err)
			}

			program(t, path, "echo upgraded")
			record, held, err := manager.loadRecord(entry.ID)
			if err != nil || !held {
				t.Fatalf("reading the record back: held=%v, %v", held, err)
			}
			if want := string(backend) + " 1.8.0"; record.BackendVersion != want {
				t.Errorf("the record holds the version %q, want %q", record.BackendVersion, want)
			}
		})
	}
}

func TestTheRoutersStartRecordsItsVersion(t *testing.T) {
	host := &fakeHost{}
	manager := newManager(t, host)
	manager.version = func(program string) string { return "version of " + program }

	record, _ := startRouter(t, manager, host, routerConfig(), 4242)

	if want := "version of " + record.Command[0]; record.BackendVersion != want {
		t.Errorf("the router's record holds the version %q, want %q", record.BackendVersion, want)
	}
}

// A program with no version to give is served all the same, and its record is
// one cria reads back: empty is what an older cria's record says too.
func TestAProgramWithNoVersionStillStarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server")
	program(t, path, "echo 'unknown argument'; exit 1")
	host := &fakeHost{}
	manager := newManager(t, host)
	manager.version = tools.LaunchVersion
	spawner := &fakeSpawner{pid: 4242}
	manager.spawn = spawner.launch

	entry := llamaEntry()
	report := tools.Report{LlamaServer: tools.Tool{Name: tools.LlamaServer, Status: tools.StatusFound, Path: path, Build: 9000}}
	if _, err := manager.Start(entry, nil, report); err != nil {
		t.Fatalf("starting: %v", err)
	}

	if len(spawner.launches) != 1 {
		t.Fatalf("the entry was spawned %d times, want once", len(spawner.launches))
	}
	record, held, err := manager.loadRecord(entry.ID)
	if err != nil || !held {
		t.Fatalf("reading the record back: held=%v, %v", held, err)
	}
	if record.BackendVersion != "" {
		t.Errorf("the record holds the version %q, want none", record.BackendVersion)
	}
	if strings.Contains(readFile(t, manager.recordPath(entry.ID)), "backend_version") {
		t.Error("a record with no version spells the key all the same")
	}
}

// The launch's moment is the server's own, taken after the program was asked its
// version: an uptime that counted the asking would be longer than the server has
// lived.
func TestTheLaunchTimeIsTakenAfterTheVersionRun(t *testing.T) {
	host := &fakeHost{}
	manager := newManager(t, host)
	var answered time.Time
	manager.version = func(string) string {
		time.Sleep(10 * time.Millisecond)
		answered = time.Now()
		return ""
	}

	record, _ := startOne(t, manager, host, llamaEntry(), 4242)

	if record.LaunchedAt.Before(answered) {
		t.Errorf("the record says launched at %s, before the program had answered at %s", record.LaunchedAt, answered)
	}
}

// Asking a program its version can take seconds, and another cria may start the
// entry meanwhile. The second start is refused: its record would replace the
// first one's, and leave that server running with nothing naming it.
func TestAStartThatWasOvertakenWhileAskingTheVersionIsRefused(t *testing.T) {
	host := &fakeHost{alive: map[int]procs.Identity{}}
	manager := newManager(t, host)
	entry := llamaEntry()
	other := &fakeSpawner{pid: 4343}
	overtaken := false
	manager.version = func(string) string {
		if overtaken {
			return ""
		}
		overtaken = true
		manager.spawn = other.launch
		host.alive[4343] = identityOf(strings.Join(composedFor(t, entry, nil), " "))
		if _, err := manager.Start(entry, nil, usableReport()); err != nil {
			t.Fatalf("the start that overtook this one: %v", err)
		}
		return ""
	}

	_, err := manager.Start(entry, nil, usableReport())

	if err == nil || !strings.Contains(err.Error(), "already running as pid 4343") {
		t.Errorf("the overtaken start answered %v, want that the entry already runs", err)
	}
	if len(other.launches) != 1 {
		t.Errorf("the entry was spawned %d times, want once", len(other.launches))
	}
}

// The port may be taken while the program is asked its version. The start is
// refused naming who has it, and neither the entry nor the router spawns onto it.
func TestAPortTakenWhileAskingTheVersionIsRefusedByName(t *testing.T) {
	for name, start := range map[string]func(*Manager) error{
		"an entry": func(m *Manager) error {
			_, err := m.Start(llamaEntry(), nil, usableReport())
			return err
		},
		"the router": func(m *Manager) error {
			router := routerConfig()
			router.Port = llamaEntry().Port
			_, _, err := m.StartRouter(routerTree(router), routerReport())
			return err
		},
	} {
		t.Run(name+", by another entry", func(t *testing.T) {
			host := &fakeHost{alive: map[int]procs.Identity{}}
			manager := newManager(t, host)
			other := llamaEntry()
			other.ID = "gemma"
			manager.version = func(string) string {
				manager.version = func(string) string { return "" }
				startOne(t, manager, host, other, 4343)
				return ""
			}
			err := start(manager)

			var refused *StartRefusal
			if !errors.As(err, &refused) || refused.Use.Managed == nil || refused.Use.Managed.EntryID != "gemma" ||
				!strings.Contains(err.Error(), "already serving gemma (pid 4343)") {
				t.Errorf("the start answered %v, want it refused over gemma", err)
			}
		})
		t.Run(name+", by a stranger", func(t *testing.T) {
			host := &fakeHost{alive: map[int]procs.Identity{}, dirs: map[int]string{9001: "/Users/u/models"}}
			manager := newManager(t, host)
			manager.version = func(string) string {
				host.alive[9001] = procs.Identity{Command: "python -m http.server"}
				host.listening = map[int][]int{llamaEntry().Port: {9001}}
				return ""
			}
			spawner := &fakeSpawner{pid: 4242}
			manager.spawn = spawner.launch

			err := start(manager)

			var refused *StartRefusal
			if !errors.As(err, &refused) || len(refused.Use.Holders) != 1 {
				t.Fatalf("the start answered %v, want it refused over the stranger", err)
			}
			for _, want := range []string{"pid 9001", "python -m http.server", "/Users/u/models"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal reads %q, want %q in it", err, want)
				}
			}
			if len(spawner.launches) != 0 {
				t.Errorf("the start spawned %d servers, want none", len(spawner.launches))
			}
		})
	}
}
