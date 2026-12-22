package cli

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"cria/internal/remote"
)

// launchdApp is `cria remote launchd` on a Mac with the test's own home and
// environment.
func launchdApp(t *testing.T, env map[string]string) (int, string, string) {
	t.Helper()
	t.Setenv("HOME", "/Users/u")
	for _, name := range agentEnvironment {
		t.Setenv(name, env[name])
	}
	app, out, errOut := newTestApp(testTree(), &fakeServers{})
	app.stateRoot = func() (string, error) { return "/Users/u/.local/state/cria", nil }
	code := app.run([]string{"remote", "launchd"}, "9.9.9-test")
	return code, out.String(), errOut.String()
}

// plistOf reads one whole plist document into the values it spells. Anything but
// one <plist> holding one value, in the elements an agent needs, fails the test.
func plistOf(t *testing.T, text string) any {
	t.Helper()
	decoder := xml.NewDecoder(strings.NewReader(text))
	// next is the next element's start, or nil where its parent ends.
	next := func() *xml.StartElement {
		t.Helper()
		for {
			token, err := decoder.Token()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				t.Fatalf("the plist does not parse: %v\n%s", err, text)
			}
			switch token := token.(type) {
			case xml.StartElement:
				return &token
			case xml.EndElement:
				return nil
			case xml.CharData:
				if stray := strings.TrimSpace(string(token)); stray != "" {
					t.Fatalf("the plist holds the stray text %q", stray)
				}
			}
		}
	}
	textOf := func(element *xml.StartElement) string {
		t.Helper()
		var held string
		if err := decoder.DecodeElement(&held, element); err != nil {
			t.Fatalf("reading <%s>: %v", element.Name.Local, err)
		}
		return held
	}
	var value func(element *xml.StartElement) any
	value = func(element *xml.StartElement) any {
		t.Helper()
		switch element.Name.Local {
		case "string":
			return textOf(element)
		case "integer":
			number, err := strconv.Atoi(textOf(element))
			if err != nil {
				t.Fatalf("an integer that is not one: %v", err)
			}
			return number
		case "true":
			textOf(element)
			return true
		case "array":
			list := []any{}
			for inner := next(); inner != nil; inner = next() {
				list = append(list, value(inner))
			}
			return list
		case "dict":
			dict := map[string]any{}
			for key := next(); key != nil; key = next() {
				if key.Name.Local != "key" {
					t.Fatalf("a dict holds <%s> where a key belongs", key.Name.Local)
				}
				name := textOf(key)
				if _, twice := dict[name]; twice {
					t.Fatalf("the key %s is there twice", name)
				}
				held := next()
				if held == nil {
					t.Fatalf("the key %s has no value", name)
				}
				dict[name] = value(held)
			}
			return dict
		}
		t.Fatalf("the plist holds a <%s>", element.Name.Local)
		return nil
	}

	root := next()
	if root == nil || root.Name.Local != "plist" {
		t.Fatalf("the document is not a plist:\n%s", text)
	}
	held := next()
	if held == nil {
		t.Fatal("the plist is empty")
	}
	document := value(held)
	if next() != nil || next() != nil {
		t.Fatal("the plist holds more than one value")
	}
	return document
}

// The agent, key for key: this binary with `remote`, the shell's PATH and the
// cache variables it has set, kept running, and as long to finish as the listener
// takes for itself (docs/specs/REMOTE.md, Keeping it running).
func TestRemoteLaunchdPrintsTheAgent(t *testing.T) {
	const path = `/opt/homebrew/bin:/Users/u/R&D <tools> "x":/usr/bin`
	for name, set := range map[string]map[string]string{
		"a PATH alone":              {"PATH": path},
		"a cache moved by itself":   {"PATH": path, "HF_HUB_CACHE": "/Volumes/m/hub"},
		"a moved Hugging Face home": {"PATH": path, "HF_HOME": "/Volumes/m"},
		"a moved cache folder":      {"PATH": path, "XDG_CACHE_HOME": "/Volumes/m/cache"},
		"every one of them":         {"PATH": path, "HF_HOME": "/a", "HF_HUB_CACHE": "/b", "XDG_CACHE_HOME": "/c"},
	} {
		t.Run(name, func(t *testing.T) {
			code, plist, help := launchdApp(t, set)
			if code != exitOK {
				t.Fatalf("exited %d, want %d; stderr: %s", code, exitOK, help)
			}
			if !strings.HasPrefix(plist, "<?xml") || !strings.HasSuffix(plist, "</plist>\n") {
				t.Errorf("stdout is not one whole plist:\n%s", plist)
			}
			environment := map[string]any{}
			for variable, value := range set {
				environment[variable] = value
			}
			want := map[string]any{
				"Label":                "local.cria-remote",
				"ProgramArguments":     []any{"/Users/u/.local/bin/cria", "remote"},
				"EnvironmentVariables": environment,
				"WorkingDirectory":     "/Users/u",
				"StandardOutPath":      "/Users/u/.local/state/cria/remote/remote.log",
				"StandardErrorPath":    "/Users/u/.local/state/cria/remote/remote.log",
				"RunAtLoad":            true,
				"KeepAlive":            true,
				"ExitTimeOut":          int(remote.FinishWithin.Seconds()),
				"ProcessType":          "Interactive",
			}
			if got := plistOf(t, plist); !reflect.DeepEqual(got, want) {
				t.Errorf("the agent is\n  %v\nwant\n  %v", got, want)
			}
		})
	}
}

// The agent runs in the home, so a cache named relative to the folder this was
// printed in is written whole.
func TestRemoteLaunchdResolvesARelativeCache(t *testing.T) {
	t.Chdir(t.TempDir())
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	_, plist, help := launchdApp(t, map[string]string{"PATH": "bin:/usr/bin", "HF_HOME": "hf", "HF_HUB_CACHE": "../hub", "XDG_CACHE_HOME": "./cache"})

	want := map[string]any{
		"PATH": "bin:/usr/bin", "HF_HOME": filepath.Join(here, "hf"),
		"HF_HUB_CACHE": filepath.Join(filepath.Dir(here), "hub"), "XDG_CACHE_HOME": filepath.Join(here, "cache"),
	}
	if got := plistOf(t, plist).(map[string]any)["EnvironmentVariables"]; !reflect.DeepEqual(got, want) {
		t.Errorf("the agent carries\n  %v\nwant\n  %v\nstderr: %s", got, want, help)
	}
}

// Every step is the user's to run, and is on stderr; the file keeps its own
// removal for whoever finds it, and nothing about installing it.
func TestRemoteLaunchdSaysTheStepsOnStderr(t *testing.T) {
	_, plist, help := launchdApp(t, map[string]string{"PATH": "/usr/bin"})

	for _, step := range []string{
		`mkdir -p ~/Library/LaunchAgents "/Users/u/.local/state/cria/remote"`,
		"cria remote launchd > ~/Library/LaunchAgents/local.cria-remote.plist",
		"launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/local.cria-remote.plist",
		"launchctl print gui/$(id -u)/local.cria-remote",
		"\n  /Users/u/.local/state/cria/remote/remote.log\n",
		"HF_TOKEN is not in it", "hf auth login",
		"PATH, HF_HOME, HF_HUB_CACHE and\nXDG_CACHE_HOME",
		"starts at login and not at boot", "automatic login",
		"After cria update", "launchctl kill SIGTERM gui/$(id -u)/local.cria-remote",
		"launchctl bootout gui/$(id -u)/local.cria-remote",
		"rm ~/Library/LaunchAgents/local.cria-remote.plist",
	} {
		if !strings.Contains(help, step) {
			t.Errorf("the steps never say %q:\n%s", step, help)
		}
	}
	for _, step := range []string{"launchctl bootout gui/$(id -u)/local.cria-remote", "rm ~/Library/LaunchAgents/local.cria-remote.plist"} {
		if !strings.Contains(plist, step) {
			t.Errorf("the file does not carry its own removal, %q", step)
		}
	}
	if strings.Contains(plist, "bootstrap") {
		t.Error("an install step is in the file on stdout")
	}
	if strings.Contains(plist+help, "  sudo ") {
		t.Error("a user's own agent asks for sudo")
	}
}

// Off macOS there is no launchd: the refusal names the platform and prints no
// file.
func TestRemoteLaunchdRefusesOffMacOS(t *testing.T) {
	app, out, errOut := newTestApp(testTree(), &fakeServers{})
	app.launchd = func() error { return errors.New("launchd is macOS's; this host runs linux") }
	if code := app.run([]string{"remote", "launchd"}, "9.9.9-test"); code != exitFailure || out.Len() != 0 || !strings.Contains(errOut.String(), "this host runs linux") {
		t.Errorf("it exited %d, printing %q and %q, want 1 and the platform", code, out, errOut)
	}
}

// A value a plist cannot spell is refused rather than changed, naming the one at
// fault and quoting no other.
func TestRemoteLaunchdRefusesAValueAPlistCannotCarry(t *testing.T) {
	const kept = "/opt/kept/bin"
	for name, value := range map[string]string{"PATH": "/a\x1bb", "HF_HOME": "/a\rb", "HF_HUB_CACHE": "/a\xffb", "XDG_CACHE_HOME": "/a\uFFFEb"} {
		env := map[string]string{"PATH": kept}
		env[name] = value
		code, plist, help := launchdApp(t, env)
		if want := "remote launchd: " + name + " holds a character a plist cannot carry: " + strconv.Quote(value); code != exitFailure || plist != "" || !strings.Contains(help, want) {
			t.Errorf("%s=%q exited %d, printing %q and %q, want it refused with %s", name, value, code, plist, help, want)
		}
		if name != "PATH" && strings.Contains(help, kept) {
			t.Errorf("the refusal of %s quotes the PATH too: %q", name, help)
		}
	}

	app, out, errOut := newTestApp(testTree(), &fakeServers{})
	app.stateRoot = func() (string, error) { return "/Users/u/.local/state/cria", nil }
	app.executable = func() (string, error) { return "/a\x1bb/cria", nil }
	if code := app.run([]string{"remote", "launchd"}, "9.9.9-test"); code != exitFailure || out.Len() != 0 || !strings.Contains(errOut.String(), "this binary's path holds") {
		t.Errorf("a binary with an ESC in its path exited %d, printing %q and %q, want it refused", code, out, errOut)
	}
}
