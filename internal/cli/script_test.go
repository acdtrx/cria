package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/procs"
	"cria/internal/scripttest"
	"cria/internal/serve"
)

// scripted is an app over a real tree, real processes and a cache that holds the
// model, with one entry, "cluster", served by a script that runs body (scripttest.Write).
func scripted(t *testing.T, host procs.Host, where scripttest.Where, body string) (a *app, manager *serve.Manager, stderr fmt.Stringer) {
	t.Helper()
	program := scripttest.Write(t, where, body)
	home := t.TempDir()
	root := filepath.Join(home, "config")
	repo := filepath.Join(home, "hub", "models--org--Model")
	for path, content := range map[string]string{
		filepath.Join(repo, "refs", "main"):                          "abc",
		filepath.Join(repo, "snapshots", "abc", "config.json"):       "{}",
		filepath.Join(repo, "snapshots", "abc", "model.safetensors"): "weights",
	} {
		put(t, path, content)
	}
	t.Setenv("HF_HUB_CACHE", filepath.Join(home, "hub"))

	manager = serve.New(filepath.Join(home, "state"), host)
	a, _, errOut := newTestApp(nil, nil)
	a.tree = func() (*config.Tree, error) { return config.Load(root) }
	a.servers = func() (servers, error) { return manager, nil }
	a.poll = 10 * time.Millisecond
	a.startWindow = startWindowOf(20 * time.Second)
	declare(t, root, "cluster", program, scripttest.FreePort(t), `args = ["--nodes", "4"]`)
	t.Cleanup(func() {
		if listing, err := manager.List(); err == nil {
			for _, server := range listing.Servers {
				_, _ = manager.Stop(server.Record)
			}
		}
	})
	return a, manager, errOut
}

// declare writes a script entry into the tree at root. rest is the keys it has besides
// the ones every entry of these tests has.
func declare(t *testing.T, root, id, program string, port int, rest string) {
	t.Helper()
	put(t, filepath.Join(root, "models", id+".toml"), fmt.Sprintf(
		"backend = \"script\"\nprogram = %q\nrepo = \"org/Model\"\nhost = \"127.0.0.1\"\nport = %d\n%s\n", program, port, rest))
}

// put writes one file and the folders it is in.
func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// onlyEntry is a scripted app's one entry, and the root of the tree it is in.
func onlyEntry(t *testing.T, a *app) (config.Entry, string) {
	t.Helper()
	tree, err := a.tree()
	if err != nil || len(tree.Entries) != 1 {
		t.Fatalf("the tree holds %+v (%v), want one entry", tree, err)
	}
	return tree.Entries[0], tree.Root
}

// theRecord is the one record a scripted app's start left.
func theRecord(t *testing.T, manager *serve.Manager) serve.Record {
	t.Helper()
	listing, err := manager.List()
	if err != nil || len(listing.Servers) != 1 {
		t.Fatalf("the state holds %+v (%v), want one server", listing, err)
	}
	return listing.Servers[0].Record
}

// A script entry is started, waited on and stopped like any other, whoever holds the
// port its server answers on.
func TestAScriptEntryStartsServesAndStops(t *testing.T) {
	for _, where := range []scripttest.Where{scripttest.InGroup, scripttest.Apart} {
		t.Run(string(where), func(t *testing.T) {
			app, manager, errOut := scripted(t, procs.System{}, where, "trap 'kill $server; exit' TERM\nserve\nwait")

			if code := app.start([]string{"cluster", "--wait"}); code != exitOK {
				t.Fatalf("exit code %d, want %d (stderr: %s)", code, exitOK, errOut)
			}
			record := theRecord(t, manager)
			if record.Backend != config.BackendScript || record.BackendVersion != scripttest.Version {
				t.Errorf("the record says %q, version %q", record.Backend, record.BackendVersion)
			}
			if where == scripttest.Apart {
				if ours, pids, err := manager.ListensOn(record); err != nil || ours {
					t.Errorf("the listeners %v (%v) are the script's own, want another process on the port", pids, err)
				}
			}

			if code := app.stop([]string{"cluster"}); code != exitOK || strings.Contains(errOut.String(), "may still be running") {
				t.Errorf("the stop exited %d, stderr: %s", code, errOut)
			}
			if listing, err := manager.List(); err != nil || len(listing.Servers) != 0 {
				t.Errorf("the stop left %+v (%v)", listing, err)
			}
		})
	}
}

// Over a port an earlier run's server still answers on, held by nobody cria can name,
// the wait reports the server this start brought up and never the old one.
func TestAWaitedStartOverAnOldServerReportsTheNewOne(t *testing.T) {
	app, manager, errOut := scripted(t, scripttest.Unlisted{}, scripttest.Apart, `trap 'kill $server; exit' TERM
sleep 0.3
kill $(cat "$0.old")
sleep 0.5
serve
wait`)
	entry, _ := onlyEntry(t, app)
	old := scripttest.OldServer(t, entry)

	if code := app.start([]string{"cluster", "--wait"}); code != exitOK {
		t.Fatalf("exit code %d, want %d (stderr: %s)", code, exitOK, errOut)
	}

	record := theRecord(t, manager)
	if answered := scripttest.AnsweredBy(record.Port); answered == "" || answered == old {
		t.Errorf("the start is green from %q, want the new server and not the old one (%s)", answered, old)
	}
}

// A script whose server never answers is starting for the whole of the script's own
// window, which is not the one a llama-server is held to.
func TestAScriptThatNeverAnswersIsGivenItsOwnWindow(t *testing.T) {
	app, manager, errOut := scripted(t, procs.System{}, scripttest.InGroup, "linger")
	const others, own = 50 * time.Millisecond, 700 * time.Millisecond
	app.startWindow = func(served engine.Engine) time.Duration {
		if served.ID() == config.BackendScript {
			return own
		}
		return others
	}

	began := time.Now()
	code := app.start([]string{"cluster", "--wait"})

	if took := time.Since(began); code != exitFailure || took < own {
		t.Errorf("the wait exited %d after %s, want a failure once %s are over", code, took, own)
	}
	if !strings.Contains(errOut.String(), "still starting after") {
		t.Errorf("cria printed %q, want the phase it gave up in", errOut)
	}
	if status, err := manager.Snapshot(theRecord(t, manager)); err != nil || status.Phase != serve.PhaseStarting {
		t.Errorf("the entry reads %s (%v), want starting", status.Phase, err)
	}
}

// serves is a script whose server ends with it.
const serves = "trap 'kill $server; exit' TERM\nserve\nwait"

// The whole swap between two script entries: the holder is stopped though nobody can say
// whether it is busy, the target answers a completion naming its repo, and the holder
// comes back under the picks its record had.
func TestValidateSwapsScriptEntries(t *testing.T) {
	app, manager, errOut := scripted(t, procs.System{}, scripttest.Apart, serves)
	target, root := onlyEntry(t, app)
	declare(t, root, "holder", target.Program, target.Port, `[[choice]]
name = "size"
[[choice.option]]
name = "small"
args = ["--nodes", "1"]
[[choice.option]]
name = "big"
args = ["--nodes", "8"]`)
	if code := app.start([]string{"holder", "size=big", "--wait"}); code != exitOK {
		t.Fatalf("starting the holder exited %d (stderr: %s)", code, errOut)
	}
	before := theRecord(t, manager)

	if code := app.validate([]string{"cluster"}); code != exitOK {
		t.Fatalf("the validation exited %d (stderr: %s)", code, errOut)
	}

	if said := errOut.String(); !strings.Contains(said, "a script entry publishes no per-slot signal") || strings.Contains(said, "may still be running") {
		t.Errorf("cria said %q, want the busy question unanswered and nothing killed", said)
	}
	after := theRecord(t, manager)
	if after.EntryID != "holder" || after.PID == before.PID || after.Selection["size"] != "big" || !slices.Equal(after.Command, before.Command) {
		t.Errorf("the port is held by %+v, want the holder started again as it was: %+v", after, before)
	}
	scripttest.Eventually(t, "the holder serves again", func() bool { return scripttest.AnsweredBy(target.Port) != "" })
}

// A target that ignores SIGTERM is killed after it was proved, and whether its server
// went with it is asked of the port: gone, the holder comes back under a warning; still
// there, nothing is put back onto its port.
func TestValidateOfAScriptThatHasToBeKilled(t *testing.T) {
	for _, test := range []struct {
		name     string
		where    scripttest.Where
		code     int
		restored bool
	}{
		{"its server dies with it", scripttest.InGroup, exitOK, true},
		{"its server outlives it", scripttest.Apart, exitUnrestored, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			app, manager, errOut := scripted(t, procs.System{}, test.where, "trap '' TERM\nserve\nlinger")
			manager.Grace = func(engine.Engine) time.Duration { return 2 * time.Second }
			target, root := onlyEntry(t, app)
			declare(t, root, "holder", scripttest.Write(t, scripttest.Apart, serves), target.Port, "")
			if code := app.start([]string{"holder", "--wait"}); code != exitOK {
				t.Fatalf("starting the holder exited %d (stderr: %s)", code, errOut)
			}

			if code := app.validate([]string{"cluster"}); code != test.code {
				t.Fatalf("the validation exited %d, want %d (stderr: %s)", code, test.code, errOut)
			}

			if !strings.Contains(errOut.String(), "cluster was killed") {
				t.Errorf("cria said %q, want a word on what the kill may have left", errOut)
			}
			listing, err := manager.List()
			if err != nil {
				t.Fatal(err)
			}
			if test.restored {
				if len(listing.Servers) != 1 || listing.Servers[0].EntryID != "holder" || !listing.Servers[0].Live {
					t.Errorf("the validation left %+v, want the holder running again", listing)
				}
				return
			}
			if len(listing.Servers) != 0 || scripttest.AnsweredBy(target.Port) == "" {
				t.Errorf("the validation left %+v, want nothing put back onto a port that answers", listing)
			}
			for _, want := range []string{fmt.Sprintf("port %d still answers", target.Port), "`cria start cluster`, whose script removes what the killed one left, then `cria stop cluster`, then `cria start holder`"} {
				if got := lastLine(errOut.String()); !strings.Contains(got, want) {
					t.Errorf("cria's last line is %q, want it to contain %q", got, want)
				}
			}
		})
	}
}

// A server that does not know the model by its repo has not proved the entry.
func TestValidateAsksAScriptsServerForTheRepo(t *testing.T) {
	app, manager, errOut := scripted(t, procs.System{}, scripttest.Apart, strings.Replace(serves, "serve\n", "args=\"$args --model another\"\nserve\n", 1))

	if code := app.validate([]string{"cluster"}); code != exitFailure {
		t.Fatalf("exit code %d, want %d (stderr: %s)", code, exitFailure, errOut)
	}
	if !strings.Contains(errOut.String(), `org/Model`) {
		t.Errorf("cria said %q, want the model the completion named", errOut)
	}
	if listing, err := manager.List(); err != nil || len(listing.Servers) != 0 {
		t.Errorf("the validation left %+v (%v)", listing, err)
	}
}

func TestBenchMeasuresAScriptEntrysServer(t *testing.T) {
	app, _, errOut := scripted(t, procs.System{}, scripttest.Apart, serves)
	if code := app.start([]string{"cluster", "--wait"}); code != exitOK {
		t.Fatalf("the start exited %d (stderr: %s)", code, errOut)
	}
	out := app.out.(*bytes.Buffer)
	out.Reset()

	if code := app.bench([]string{"--sizes", "96", "--runs", "1", "--json"}); code != exitOK {
		t.Fatalf("the bench exited %d (stderr: %s)", code, errOut)
	}
	var measured struct {
		Backend string `json:"backend"`
		Tasks   []struct {
			Error      string  `json:"error"`
			DecodeRate float64 `json:"decode_tokens_per_second"`
		} `json:"tasks"`
		Sizes []struct {
			Error string `json:"error"`
			Mean  struct {
				PrefillRate float64 `json:"prefill_tokens_per_second"`
				DecodeRate  float64 `json:"decode_tokens_per_second"`
			} `json:"mean"`
		} `json:"sizes"`
	}
	if err := json.Unmarshal(out.Bytes(), &measured); err != nil || measured.Backend != "script" || len(measured.Tasks) == 0 || len(measured.Sizes) != 1 {
		t.Fatalf("the bench printed %s (%v), want a script entry's tasks and one size", out, err)
	}
	for _, task := range measured.Tasks {
		if task.Error != "" || task.DecodeRate <= 0 {
			t.Errorf("a task came back as %+v, want it measured", task)
		}
	}
	if size := measured.Sizes[0]; size.Error != "" || size.Mean.PrefillRate <= 0 || size.Mean.DecodeRate <= 0 {
		t.Errorf("the size came back as %+v, want it measured", size)
	}
}
