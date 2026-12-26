package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

const (
	unitHome   = "/home/u"
	unitBinary = unitHome + "/.local/bin/cria"
	unitOutput = unitHome + "/.local/state/cria/remote/remote.log"
)

// systemdApp is `cria remote systemd` on a Linux host with the given home, binary
// and environment.
func systemdApp(t *testing.T, home, binary string, env map[string]string) (int, string, string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("HF_TOKEN", shellToken)
	for _, name := range []string{"PATH", "HF_HOME", "HF_HUB_CACHE", "XDG_CACHE_HOME"} {
		t.Setenv(name, env[name])
	}
	app, out, errOut := newTestApp(testTree(), &fakeServers{})
	app.platform = "linux"
	app.stateRoot = func() (string, error) { return home + "/.local/state/cria", nil }
	app.executable = func() (string, error) { return binary, nil }
	code := app.run([]string{"remote", "systemd"}, "9.9.9-test")
	if strings.Contains(out.String()+errOut.String(), shellToken) {
		t.Error("the shell's HF_TOKEN was printed")
	}
	return code, out.String(), errOut.String()
}

// The unit, line for line, comments aside: this binary with `remote`, the shell's
// PATH and the cache variables it has set, restarted whenever it exits, ended
// alone, and given as long to finish as the listener takes for itself
// (docs/specs/REMOTE.md, Keeping it running).
func TestRemoteSystemdPrintsTheUnit(t *testing.T) {
	const path = "/home/u/.local/bin:/usr/bin"
	for name, test := range map[string]struct {
		env   map[string]string
		lines []string
	}{
		"a PATH alone": {
			map[string]string{"PATH": path},
			[]string{`Environment="PATH=` + path + `"`},
		},
		"a cache moved by itself": {
			map[string]string{"PATH": path, "HF_HUB_CACHE": "/mnt/m/hub"},
			[]string{`Environment="PATH=` + path + `"`, `Environment="HF_HUB_CACHE=/mnt/m/hub"`},
		},
		"every one of them": {
			map[string]string{"PATH": path, "HF_HOME": "/a", "HF_HUB_CACHE": "/b", "XDG_CACHE_HOME": "/c"},
			[]string{`Environment="PATH=` + path + `"`, `Environment="HF_HOME=/a"`, `Environment="HF_HUB_CACHE=/b"`, `Environment="XDG_CACHE_HOME=/c"`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			code, unit, help := systemdApp(t, unitHome, unitBinary, test.env)
			if code != exitOK {
				t.Fatalf("exited %d, want %d; stderr: %s", code, exitOK, help)
			}
			var got []string
			for line := range strings.Lines(unit) {
				if line = strings.TrimSuffix(line, "\n"); line != "" && !strings.HasPrefix(line, "#") {
					got = append(got, line)
				}
			}
			want := []string{
				"[Unit]",
				"Description=cria's listener for a coordinator on the LAN",
				"[Service]",
				`ExecStart="` + unitBinary + `" remote`,
				"WorkingDirectory=" + unitHome,
			}
			want = append(want, test.lines...)
			want = append(want,
				"StandardOutput=append:"+unitOutput,
				"StandardError=append:"+unitOutput,
				"Restart=always",
				"RestartSec=5",
				"KillMode=process",
				"OOMPolicy=continue",
				"TimeoutStopSec=240", // four minutes, in seconds
				"[Install]",
				"WantedBy=default.target",
			)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the unit is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// readUnit reads a unit as systemd's own parser does (config_parse and parse_line
// in its conf-parser.c): a line that ends in an unpaired backslash is joined to
// the next, and a value is trimmed.
func readUnit(t *testing.T, unit string) map[string][]string {
	t.Helper()
	held := map[string][]string{}
	joined := ""
	for line := range strings.Lines(unit) {
		if start := strings.TrimLeft(line, " \t"); strings.HasPrefix(start, "#") || strings.HasPrefix(start, ";") {
			continue
		}
		joined += strings.TrimSuffix(line, "\n")
		if trailing := len(joined) - len(strings.TrimRight(joined, `\`)); trailing%2 == 1 {
			joined = joined[:len(joined)-1] + " "
			continue
		}
		if key, value, found := strings.Cut(joined, "="); found {
			key = strings.TrimSpace(key)
			held[key] = append(held[key], strings.TrimSpace(value))
		}
		joined = ""
	}
	return held
}

// unitWords splits a value into words as extract_first_word does, for the escapes
// a unit of cria's holds. Any other escape fails the test.
func unitWords(t *testing.T, value string) []string {
	t.Helper()
	var words []string
	var word strings.Builder
	started, quote := false, rune(0)
	runes := []rune(value)
	for i := 0; i < len(runes); i++ {
		switch r := runes[i]; {
		case r == '\\':
			i++
			if i == len(runes) || !strings.ContainsRune(`\"'`, runes[i]) {
				t.Fatalf("the value holds an escape that is none of \\\\, \\\" and \\': %s", value)
			}
			word.WriteRune(runes[i])
			started = true
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(r)
		case r == '"' || r == '\'':
			quote, started = r, true
		case r == ' ':
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteRune(r)
			started = true
		}
	}
	if quote != 0 {
		t.Fatalf("a quote is never closed: %s", value)
	}
	if started {
		words = append(words, word.String())
	}
	return words
}

// undoubled reads the percent signs systemd wants written twice. One written once
// would start a specifier, and fails the test.
func undoubled(t *testing.T, value string) string {
	t.Helper()
	parts := strings.Split(value, "%%")
	for _, part := range parts {
		if strings.Contains(part, "%") {
			t.Fatalf("systemd would expand the %% in %q", value)
		}
	}
	return strings.Join(parts, "%")
}

// unitArgv is the command line an ExecStart runs. One systemd would refuse for its
// program's name, or expand, fails the test.
func unitArgv(t *testing.T, value string) []string {
	t.Helper()
	argv := unitWords(t, value)
	for i := range argv {
		argv[i] = undoubled(t, argv[i])
	}
	if !filepath.IsAbs(argv[0]) || strings.ContainsAny(strings.Join(argv, ""), `"'\$`) {
		t.Fatalf("systemd does not run %q as it is", argv)
	}
	return argv
}

// Whatever a path holds, systemd reads the same string back, and the command line
// it runs is this binary with `remote`: the line is run here. The binary is in a
// folder of the same name wherever systemd runs a program from one.
func TestRemoteSystemdWritesWhatSystemdReadsBack(t *testing.T) {
	for name, folder := range map[string]string{
		"plain":                    "plain",
		"a space":                  "a b",
		"two spaces":               "a  b",
		"a double quote":           `a"b`,
		"a single quote":           "a'b",
		"a backslash":              `a\b`,
		"what looks like \\n":      `a\nb`,
		"a percent sign":           "100%h",
		"two percent signs":        "a%%b",
		"a dollar sign":            "a$HOME${HOME}$$b",
		"an equals sign":           "a=b",
		"a semicolon and a hash":   "a ; # b",
		"another alphabet":         "è 模型",
		"every one of them":        `a "b" 'c' \d %h $e`,
		"a backslash at the end":   `a\`,
		"two of them at the end":   `a\\`,
		"a space at the end":       "a ",
		"a percent sign at an end": "a%",
	} {
		t.Run(name, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), folder)
			binary := filepath.Join(t.TempDir(), folder, "cria")
			if strings.ContainsAny(folder, `"'\$`) {
				binary = filepath.Join(t.TempDir(), "cria")
			}
			if err := os.MkdirAll(filepath.Dir(binary), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' \"$0\" \"$@\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			path := folder + ":" + home + ":/usr/bin"

			code, unit, help := systemdApp(t, home, binary, map[string]string{"PATH": path, "HF_HOME": home})
			if code != exitOK {
				t.Fatalf("exited %d, want %d; stderr: %s", code, exitOK, help)
			}
			read := readUnit(t, unit)
			for _, key := range []string{"ExecStart", "WorkingDirectory", "StandardOutput", "StandardError"} {
				if len(read[key]) != 1 {
					t.Fatalf("systemd reads %s as %q, want one value:\n%s", key, read[key], unit)
				}
			}

			argv := unitArgv(t, read["ExecStart"][0])
			ran, err := exec.Command(argv[0], argv[1:]...).Output()
			if err != nil {
				t.Fatalf("running %q: %v", argv, err)
			}
			if want := binary + "\nremote\n"; string(ran) != want {
				t.Errorf("%q ran %q, want %q", argv, ran, want)
			}

			// systemd simplifies a path, which drops a slash at its end.
			if got := filepath.Clean(undoubled(t, read["WorkingDirectory"][0])); got != home {
				t.Errorf("the working directory is read as %q, want %q", got, home)
			}
			for _, key := range []string{"StandardOutput", "StandardError"} {
				want := "append:" + filepath.Join(home, ".local/state/cria/remote/remote.log")
				if got := undoubled(t, read[key][0]); got != want {
					t.Errorf("%s is read as %q, want %q", key, got, want)
				}
			}
			var environment []string
			for _, value := range read["Environment"] {
				for _, word := range unitWords(t, value) {
					environment = append(environment, undoubled(t, word))
				}
			}
			if want := []string{"PATH=" + path, "HF_HOME=" + home}; !reflect.DeepEqual(environment, want) {
				t.Errorf("the environment is read as %q, want %q", environment, want)
			}
		})
	}
}

// The spelling itself, by systemd.syntax(7) and systemd.unit(5): the reading above
// is this suite's own, and would not notice a rule both sides have wrong.
func TestRemoteSystemdSpellsValuesBySystemdsRules(t *testing.T) {
	for _, test := range []struct{ got, want string }{
		{unitWord("/a b/100%/cria"), `"/a b/100%%/cria"`},
		{unitWord(`PATH=/a b:/"c":\d:%h:$e`), `"PATH=/a b:/\"c\":\\d:%%h:$e"`},
		{unitPath(`/a b/"c"\d/%h$e`), `/a b/"c"\d/%%h$e`},
		{unitPath(`/a\`), `/a\/`},
		{unitPath("/a "), "/a /"},
	} {
		if test.got != test.want {
			t.Errorf("it is written %s, want %s", test.got, test.want)
		}
	}
}

// systemd loads no unit whose working directory holds a "..", so the home is
// written without one.
func TestRemoteSystemdWritesANormalizedHome(t *testing.T) {
	code, unit, help := systemdApp(t, "/home/other/../u/", unitBinary, map[string]string{"PATH": "/usr/bin"})
	if code != exitOK {
		t.Fatalf("exited %d, want %d; stderr: %s", code, exitOK, help)
	}
	read := readUnit(t, unit)
	for key, want := range map[string]string{"WorkingDirectory": unitHome, "StandardOutput": "append:" + unitOutput, "StandardError": "append:" + unitOutput} {
		if !reflect.DeepEqual(read[key], []string{want}) {
			t.Errorf("%s is %q, want %q", key, read[key], want)
		}
	}
}

// The unit runs in the home, so a cache named relative to the folder this was
// printed in is written whole.
func TestRemoteSystemdResolvesARelativeCache(t *testing.T) {
	t.Chdir(t.TempDir())
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	_, unit, help := systemdApp(t, unitHome, unitBinary, map[string]string{"PATH": "bin:/usr/bin", "HF_HOME": "hf"})
	want := []string{`"PATH=bin:/usr/bin"`, `"HF_HOME=` + filepath.Join(here, "hf") + `"`}
	if got := readUnit(t, unit)["Environment"]; !reflect.DeepEqual(got, want) {
		t.Errorf("the unit carries %q, want %q; stderr: %s", got, want, help)
	}
}

// Every step is the user's to run, and is on stderr; the file keeps its own
// removal for whoever finds it, and nothing about installing it.
func TestRemoteSystemdSaysTheStepsOnStderr(t *testing.T) {
	_, unit, help := systemdApp(t, unitHome, unitBinary, map[string]string{"PATH": "/usr/bin"})

	for _, step := range []string{
		"\n  mkdir -p ~/.config/systemd/user '" + filepath.Dir(unitOutput) + "'\n",
		"\n  '" + unitBinary + "' remote systemd > ~/.config/systemd/user/cria-remote.service\n",
		"\n  systemctl --user daemon-reload\n  systemctl --user enable --now cria-remote\n",
		"\n  loginctl enable-linger \"$USER\"\n", "start at boot", "nobody logged in", "if this is refused, run it with sudo",
		"\n  systemctl --user status cria-remote\n",
		"\n  " + unitOutput + "\n",
		"After cria update", "\n  systemctl --user restart cria-remote\n",
		"those of HF_HOME, HF_HUB_CACHE\nand XDG_CACHE_HOME that are set", "save a new one over it",
		"HF_TOKEN is not in it", "hf auth login",
		"\n  loginctl disable-linger \"$USER\"\n",
	} {
		if !strings.Contains(help, step) {
			t.Errorf("the steps never say %q:\n%s", step, help)
		}
	}
	for _, step := range []string{"systemctl --user disable --now cria-remote\n", "rm ~/.config/systemd/user/cria-remote.service\n"} {
		if !strings.Contains(help, "\n  "+step) {
			t.Errorf("the steps never say %q:\n%s", step, help)
		}
		if !strings.Contains(unit, "\n#   "+step) {
			t.Errorf("the file does not carry its own removal, %q", step)
		}
	}
	if strings.Contains(unit, "enable --now") || strings.Contains(unit, "linger") {
		t.Error("an install step is in the file on stdout")
	}
	if strings.Contains(unit+help, "  sudo ") {
		t.Error("a user's own unit asks for sudo")
	}
}

// The folder in the first step is one word of a shell command, whatever it holds.
func TestRemoteSystemdQuotesTheFolderToMake(t *testing.T) {
	const home = `/home/a "b" 'c' $d`
	_, _, help := systemdApp(t, home, unitBinary, map[string]string{"PATH": "/usr/bin"})
	_, step, found := strings.Cut(help, "mkdir -p ~/.config/systemd/user ")
	if !found {
		t.Fatalf("the steps make no folder:\n%s", help)
	}
	word, _, _ := strings.Cut(step, "\n")
	read, err := exec.Command("/bin/sh", "-c", "printf %s "+word).Output()
	if err != nil {
		t.Fatalf("a shell cannot read %s: %v", word, err)
	}
	if want := home + "/.local/state/cria/remote"; string(read) != want {
		t.Errorf("a shell reads the folder as %q, want %q", read, want)
	}
}

// Off Linux there is no systemd to print for: the refusal names the platform, and
// on macOS what does the same there, and prints no file.
func TestRemoteSystemdRefusesOffLinux(t *testing.T) {
	for platform, want := range map[string]string{
		"darwin":  "cria remote systemd: systemd is Linux's; this host runs darwin, where `cria remote launchd` prints the agent that does the same\n",
		"freebsd": "cria remote systemd: systemd is Linux's; this host runs freebsd\n",
	} {
		app, out, errOut := newTestApp(testTree(), &fakeServers{})
		app.platform = platform
		if code := app.run([]string{"remote", "systemd"}, "9.9.9-test"); code != exitFailure || out.Len() != 0 || errOut.String() != want {
			t.Errorf("on %s it exited %d, printing %q and %q, want 1 and %q", platform, code, out, errOut, want)
		}
	}
}

// A value with a character cria writes into no unit is refused rather than changed,
// naming the one at fault and quoting no other.
func TestRemoteSystemdRefusesAValueAUnitCannotCarry(t *testing.T) {
	const kept = "/opt/kept/bin"
	for name, value := range map[string]string{"PATH": "/a\x1bb", "HF_HOME": "/a\nb", "HF_HUB_CACHE": "/a\xffb", "XDG_CACHE_HOME": "/a\uFFFEb"} {
		env := map[string]string{"PATH": kept}
		env[name] = value
		code, unit, help := systemdApp(t, unitHome, unitBinary, env)
		if want := "remote systemd: " + name + " holds a character cria does not write into a systemd unit: " + strconv.Quote(value); code != exitFailure || unit != "" || !strings.Contains(help, want) {
			t.Errorf("%s=%q exited %d, printing %q and %q, want it refused with %s", name, value, code, unit, help, want)
		}
		if name != "PATH" && strings.Contains(help, kept) {
			t.Errorf("the refusal of %s quotes the PATH too: %q", name, help)
		}
	}
	if code, unit, help := systemdApp(t, unitHome, "/a\x7fb/cria", nil); code != exitFailure || unit != "" || !strings.Contains(help, "this binary's path holds") {
		t.Errorf("a binary with a DEL in its path exited %d, printing %q and %q, want it refused", code, unit, help)
	}
}

// systemd runs no program from a path with a quote, a backslash or a dollar sign,
// so the refusal names the path and prints no file.
func TestRemoteSystemdRefusesABinarySystemdCannotRun(t *testing.T) {
	for _, binary := range []string{`/opt/a"b/cria`, "/opt/a'b/cria", `/opt/a\b/cria`, "/opt/a$b/cria"} {
		want := "cria remote systemd: this binary's path holds a quote, a backslash or a dollar sign, under which systemd runs no program: " + binary + "; move cria to a folder without one\n"
		if code, unit, help := systemdApp(t, unitHome, binary, map[string]string{"PATH": "/usr/bin"}); code != exitFailure || unit != "" || help != want {
			t.Errorf("%s exited %d, printing %q and %q, want 1 and %q", binary, code, unit, help, want)
		}
	}
}

// The real wiring, through Dispatch in a process of its own under a temporary
// home: on Linux the unit runs the file this process was started from, its symlink
// resolved, and anywhere else the platform is refused by name.
func TestRemoteSystemdOverTheRealHost(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if binary, err = filepath.EvalSymlinks(binary); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	link := filepath.Join(home, "linked-cria")
	if err := os.Symlink(binary, link); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(link)
	command.Env = append(os.Environ(), dispatchRole+"=remote systemd", "HOME="+home)
	var unit, help strings.Builder
	command.Stdout, command.Stderr = &unit, &help

	err = command.Run()

	if runtime.GOOS != "linux" {
		if command.ProcessState.ExitCode() != exitFailure || unit.Len() != 0 || !strings.Contains(help.String(), runtime.GOOS) {
			t.Errorf("it ended with %v, printing %q and %q, want 1 and the platform", err, &unit, &help)
		}
		return
	}
	if err != nil {
		t.Fatalf("it ended with %v; stderr: %s", err, &help)
	}
	read := readUnit(t, unit.String())
	if want := []string{unitWord(binary) + " remote"}; !reflect.DeepEqual(read["ExecStart"], want) {
		t.Errorf("the unit runs %q, want %q", read["ExecStart"], want)
	}
	if want := []string{"append:" + unitPath(filepath.Join(home, ".local", "state", "cria", "remote", "remote.log"))}; !reflect.DeepEqual(read["StandardOutput"], want) {
		t.Errorf("the unit writes to %q, want %q", read["StandardOutput"], want)
	}
}
