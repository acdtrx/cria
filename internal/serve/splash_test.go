package serve

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"cria/internal/config"
	"cria/internal/picks"
	"cria/internal/procs"
	"cria/internal/tools"
)

// splashEntry is a resolved splash entry serving a GGUF variant, the way
// config.Load hands one over.
func splashEntry() config.Entry {
	return config.Entry{
		ID:         "qwen-splash",
		Path:       "/home/u/.config/cria/models/qwen-splash.toml",
		Backend:    config.BackendSplash,
		Repo:       "unsloth/Qwen3.8-27B-GGUF",
		Quant:      "UD-Q4_K_XL",
		Host:       "0.0.0.0",
		Port:       18434,
		Name:       "Qwen3.8 27B (Splash)",
		Args:       []string{"--idle-release", "30s"},
		EngineArgs: []string{"--allowed-host", "mymac.local"},
		LogsKept:   3,
	}
}

// The three command lines one Splash pid runs in its first half second, in the
// shapes `ps` printed them on the dev Mac (Splash 1.8.0, probed 2026-12-12),
// around the arguments cria launched it with. The script and the launcher pass
// those arguments on verbatim; the server's are rewritten by the launcher, and
// it names the engine binary it runs as a path.
func splashScriptLine(launched []string) string {
	return "/bin/sh " + strings.Join(launched, " ")
}

func splashLauncherLine(launched []string) string {
	return "/opt/homebrew/opt/splash/libexec/python/bin/python3 -s -u /opt/homebrew/opt/splash/libexec/install/launcher.py " +
		strings.Join(launched[1:], " ")
}

const splashServerLine = "/opt/homebrew/Cellar/splash/1.8.0/libexec/python/bin/python3 -u -P -m server.server " +
	"/Users/u/Library/Application Support/Splash/models/.selections/5f1c --model unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_XL " +
	"--binary /opt/homebrew/Cellar/splash/1.8.0/libexec/engine/splash --port 18434 " +
	"--serve-record /Users/u/Library/Application Support/Splash/runtime/serve-18434.json --host=0.0.0.0 --idle-release=30.0"

// A splash launch is `splash serve --model repo[:quant]`, then the bind and the
// port cria composes for every engine, then the merged args — the engine file's
// first, the entry's over them (docs/specs/CONFIG.md).
func TestASplashLaunchComposesServeWithItsHubReference(t *testing.T) {
	report := usableReport()

	withQuant, err := ComposedCommand(splashEntry(), config.Launch{
		Repo: "unsloth/Qwen3.8-27B-GGUF", Quant: "UD-Q4_K_XL",
		Args: []string{"--allowed-host", "mymac.local", "--idle-release", "30s"},
	}, report, tools.Runnable)
	if err != nil {
		t.Fatalf("composing a splash launch: %v", err)
	}
	want := []string{
		"/opt/homebrew/bin/splash",
		"serve", "--model", "unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_XL",
		"--host", "0.0.0.0",
		"--port", "18434",
		"--allowed-host", "mymac.local",
		"--idle-release", "30s",
	}
	if !slices.Equal(withQuant, want) {
		t.Errorf("the launch is\n%v\nwant\n%v", withQuant, want)
	}

	// The whole path through Resolve: the engine file's args beneath the entry's.
	if got := composedFor(t, splashEntry(), nil); !slices.Equal(got, want) {
		t.Errorf("the resolved launch is\n%v\nwant\n%v", got, want)
	}

	mlxRepo := splashEntry()
	mlxRepo.Repo, mlxRepo.Quant, mlxRepo.Args, mlxRepo.EngineArgs = "mlx-community/Qwen3.8-27B-4bit", "", nil, nil
	bare := composedFor(t, mlxRepo, nil)
	wantBare := []string{
		"/opt/homebrew/bin/splash",
		"serve", "--model", "mlx-community/Qwen3.8-27B-4bit",
		"--host", "0.0.0.0",
		"--port", "18434",
	}
	if !slices.Equal(bare, wantBare) {
		t.Errorf("a launch without a quant is\n%v\nwant\n%v", bare, wantBare)
	}
}

// A splash record is live while its pid runs any of the server's command lines
// at the recorded start time, and exited otherwise — matched on the exact start
// time and the two shapes those lines take, never on `splash` merely appearing
// in a directory name (docs/specs/SERVE.md, Liveness).
func TestASplashRecordIsLiveUnderEachOfItsCommandLines(t *testing.T) {
	launched := composedFor(t, splashEntry(), nil)
	started := "Sat Dec 12 20:10:04 2026"
	record := Record{
		EntryID: "qwen-splash", Backend: config.BackendSplash, PID: 4242,
		Identity: procs.Identity{Command: strings.Join(launched, " "), StartedAt: started},
		Command:  launched,
	}
	later := "Sat Dec 12 20:31:40 2026"

	cases := []struct {
		name string
		now  procs.Identity
		want bool
	}{
		{name: "the script's line", now: procs.Identity{Command: splashScriptLine(launched), StartedAt: started}, want: true},
		{name: "the launcher's line", now: procs.Identity{Command: splashLauncherLine(launched), StartedAt: started}, want: true},
		{name: "the server's line, its arguments rewritten", now: procs.Identity{Command: splashServerLine, StartedAt: started}, want: true},

		{name: "the script's line, started at another moment", now: procs.Identity{Command: splashScriptLine(launched), StartedAt: later}},
		{name: "the launcher's line, started at another moment", now: procs.Identity{Command: splashLauncherLine(launched), StartedAt: later}},
		{name: "the server's line, started at another moment", now: procs.Identity{Command: splashServerLine, StartedAt: later}},

		{
			name: "splash only in a directory name",
			now:  procs.Identity{Command: "/opt/homebrew/opt/splash/libexec/python/bin/python3 -m http.server 18434", StartedAt: started},
		},
		{
			name: "splash as a bare word rather than a path",
			now:  procs.Identity{Command: "/usr/bin/grep splash", StartedAt: started},
		},
		{
			name: "the launched arguments, but not at the end",
			now:  procs.Identity{Command: splashLauncherLine(launched) + " --debug", StartedAt: started},
		},
		{name: "an exited child the operating system has not reaped yet", now: procs.Identity{Command: "<defunct>", StartedAt: started}},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			manager := newManager(t, &fakeHost{alive: map[int]procs.Identity{4242: test.now}})
			live, err := manager.Live(record)
			if err != nil {
				t.Fatalf("judging liveness: %v", err)
			}
			if live != test.want {
				t.Errorf("live=%v under %q, want %v", live, test.now.Command, test.want)
			}
		})
	}

	// A record whose capture found nothing matches nothing, whatever the pid runs.
	unidentified := record
	unidentified.Identity = procs.Identity{}
	manager := newManager(t, &fakeHost{alive: map[int]procs.Identity{4242: {Command: splashServerLine, StartedAt: started}}})
	if live, err := manager.Live(unidentified); err != nil || live {
		t.Errorf("a record with no identity reads live=%v (err %v), want exited", live, err)
	}
}

// The capture at a spawn asks the liveness question for splash. Of its three
// command lines only the script's names the path cria launched, for some 60 ms;
// a first look that already finds the launcher or the server must take that
// identity, or the record would read a healthy server as exited forever
// (docs/specs/SERVE.md, Process model).
func TestTheSplashCaptureTakesTheLauncherOrTheServer(t *testing.T) {
	launched := composedFor(t, splashEntry(), nil)
	for name, command := range map[string]string{
		"the launcher's line": splashLauncherLine(launched),
		"the server's line":   splashServerLine,
	} {
		t.Run(name, func(t *testing.T) {
			first := identityOf(command)
			host := &fakeHost{alive: map[int]procs.Identity{4242: first}}
			manager := newManager(t, host)
			spawner := &fakeSpawner{pid: 4242}
			manager.spawn = spawner.launch

			record, err := manager.Start(splashEntry(), nil, usableReport())
			if err != nil {
				t.Fatalf("starting: %v", err)
			}
			if record.Identity != first {
				t.Fatalf("the record carries %+v, want the identity the first look found %+v", record.Identity, first)
			}
			if looks := host.identifies[4242]; looks != 1 {
				t.Errorf("the capture took %d looks, want the first one", looks)
			}

			// The pid goes on to run the server; the record still names it.
			host.alive[4242] = identityOf(splashServerLine)
			live, err := manager.Live(record)
			if err != nil {
				t.Fatalf("judging liveness: %v", err)
			}
			if !live {
				t.Error("the started splash server reads as exited")
			}
		})
	}
}

// A splash pid that is gone before the capture finds it records no identity,
// and the record reads as exited with its log as the crash report.
func TestTheSplashCaptureRecordsNothingForAGonePID(t *testing.T) {
	host := &fakeHost{}
	manager := newManager(t, host)
	spawner := &fakeSpawner{pid: 4242, output: "error: unknown model\n"}
	manager.spawn = spawner.launch

	record, err := manager.Start(splashEntry(), nil, usableReport())
	if err != nil {
		t.Fatalf("starting: %v", err)
	}
	if record.Identity != (procs.Identity{}) {
		t.Errorf("the record carries the identity %+v of a pid that was gone", record.Identity)
	}
	if live, err := manager.Live(record); err != nil || live {
		t.Errorf("the record reads live=%v (err %v), want exited", live, err)
	}
}

// Splash lists its model exactly as --model was written and answers 404 to the
// bare repo of a GGUF variant, so the proof names the model repo:quant
// (docs/specs/SERVE.md).
func TestTheProofNamesASplashModelAsItWasLaunched(t *testing.T) {
	var sent completionRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Errorf("the proof sent something the endpoint cannot read: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"text":"."}]}`)
	}))
	defer server.Close()

	manager := newManager(t, &fakeHost{})
	manager.complete = newHTTPCompletion()

	if err := manager.Prove(recordAt(t, splashEntry(), server.URL)); err != nil {
		t.Fatalf("proving a server that answered: %v", err)
	}
	if want := "unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_XL"; sent.Model != want {
		t.Errorf("the proof asked for model %q, want %q", sent.Model, want)
	}
}

// The bench names its model the same way, on the warmup and on every measured
// run; a llama record with a quant is still asked for its repo.
func TestTheBenchNamesItsModelAsTheEngineKnowsIt(t *testing.T) {
	for _, test := range []struct {
		entry config.Entry
		want  string
	}{
		{entry: splashEntry(), want: "unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_XL"},
		{entry: llamaEntry(), want: "unsloth/Qwen3-30B-A3B-GGUF"},
	} {
		t.Run(string(test.entry.Backend), func(t *testing.T) {
			listener := newBenchListener(t, benchScript{tokens: 2, prompt: 20})
			defer listener.Close()
			manager, record := benchManager(t, listener, test.entry)

			manager.Bench(record, oneSize(128, 2), nil)
			if len(listener.sent) != 3 {
				t.Fatalf("the sweep sent %d requests, want the warmup and two runs", len(listener.sent))
			}
			for i, sent := range listener.sent {
				if sent.Model != test.want {
					t.Errorf("request %d asked for model %q, want %q", i, sent.Model, test.want)
				}
			}
		})
	}
}

// The router is llama-server in router mode, so a splash entry included in it
// is skipped, naming the program that does serve it — and costs no other model
// its section (docs/specs/SERVE.md, The models under the router).
func TestAnIncludedSplashEntryIsSkippedByTheRouter(t *testing.T) {
	manager := newManager(t, &fakeHost{})
	good := llamaEntry()
	held := picks.Router{}
	held.Include(good.ID, nil)
	held.Include(splashEntry().ID, nil)
	routerStore(t, manager, held)

	models, err := manager.RouterModels(routerTree(routerConfig(), good, splashEntry()))
	if err != nil {
		t.Fatalf("reading what the router serves: %v", err)
	}
	if got := strings.Join(servedIDs(models), ", "); got != good.ID {
		t.Errorf("the router serves %q, want the llama entry alone", got)
	}
	if len(models.Skipped) != 1 || models.Skipped[0].ID != "qwen-splash" {
		t.Fatalf("the router skipped %+v, want the splash entry", models.Skipped)
	}
	if reason := models.Skipped[0].Reason; !strings.Contains(reason, "splash") || !strings.Contains(reason, "llama-server") {
		t.Errorf("the splash entry was skipped with %q, want a reason naming splash and the router's llama-server", reason)
	}
}
