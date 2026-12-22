package tools

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// llama.cpp has printed its version banner two ways, and both are still in the
// wild: the bare-number shape covers every build from before the threshold up to
// late 2026, the labelled shape covers current builds. Anything else must fail to
// parse rather than yield a number scavenged from the banner (CODING-RULES §4).
func TestParseBuild(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   int
		wantOK bool
	}{
		{
			name:   "current shape, labelled build",
			output: "version: 0.1.0-dev (build 10450, commit ece963f41)\nbuilt with AppleClang 21.0.0.21000101 for Darwin arm64\n",
			want:   10450,
			wantOK: true,
		},
		{
			name:   "older shape, bare build number",
			output: "version: 8498 (8c7957ca3)\nbuilt with Apple clang version 17.0.0 for arm64-apple-darwin24.6.0\n",
			want:   8498,
			wantOK: true,
		},
		{
			name:   "older shape, pre-threshold build",
			output: "version: 8497 (2b6c8e1d1)\nbuilt with Apple clang version 17.0.0 for arm64-apple-darwin24.6.0\n",
			want:   8497,
			wantOK: true,
		},
		{
			name:   "carriage returns survive",
			output: "version: 9001 (deadbeef)\r\nbuilt with gcc for x86_64\r\n",
			want:   9001,
			wantOK: true,
		},
		{
			name:   "banner noise before the version line",
			output: "warning: no GPU backend found\nversion: 10450 (ece963f41)\n",
			want:   10450,
			wantOK: true,
		},
		{
			name:   "garbage",
			output: "zsh: command not found: llama-server\n",
			wantOK: false,
		},
		{
			name:   "empty",
			output: "",
			wantOK: false,
		},
		{
			name:   "version line without a build number anywhere",
			output: "version: unknown\nbuilt with clang for arm64\n",
			wantOK: false,
		},
		{
			// A shape cria does not know: the build is genuinely absent, and no
			// number is invented from the commit hash or the compiler version.
			name:   "labelled shape with the build label missing",
			output: "version: 0.1.0-dev (commit ece963f41)\nbuilt with AppleClang 21.0.0.21000101 for Darwin arm64\n",
			wantOK: false,
		},
		{
			name:   "no version line at all",
			output: "built with AppleClang 21.0.0.21000101 for Darwin arm64\n",
			wantOK: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			build, ok := parseBuild(test.output)
			if ok != test.wantOK {
				t.Fatalf("parseBuild(%q) ok is %v, want %v", test.output, ok, test.wantOK)
			}
			if ok && build != test.want {
				t.Errorf("parseBuild(%q) is %d, want %d", test.output, build, test.want)
			}
		})
	}
}

// A launch keeps what the program printed, whichever stream it printed it on,
// and reads nothing in it (docs/specs/TOOLS.md, The version a launch records).
func TestLaunchVersionKeepsWhatTheProgramPrinted(t *testing.T) {
	for name, test := range map[string]struct{ script, want string }{
		"on stdout":                      {script: "echo 'splash 1.8.0'", want: "splash 1.8.0"},
		"on stderr, several lines":       {script: "printf 'version: 9000 (abc)\\nbuilt with clang\\n\\n' >&2", want: "version: 9000 (abc)\nbuilt with clang"},
		"nothing at all":                 {script: "exit 0", want: ""},
		"a flag the program refuses":     {script: "echo 'error: unknown argument --version'; exit 2", want: ""},
		"what it was asked with":         {script: "echo \"$@\"", want: "--version"},
		"longer than a record will hold": {script: "printf 'x%.0s' $(seq 1 1023); printf 'é and more'", want: strings.Repeat("x", 1023)},
	} {
		t.Run(name, func(t *testing.T) {
			if got := LaunchVersion(script(t, test.script)); got != test.want {
				t.Errorf("the version is %q, want %q", got, test.want)
			}
		})
	}
}

// A program that never answers costs the start its bound and nothing else, and
// what it had printed by then is not taken for a version.
func TestLaunchVersionGivesUpOnAProgramThatHangs(t *testing.T) {
	path := script(t, "echo starting; exec sleep 30")

	began := time.Now()
	if got := launchVersion(path, 200*time.Millisecond); got != "" {
		t.Errorf("a program that never answered has the version %q, want none", got)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("giving up took %s, want about the bound", took)
	}
}

func TestLaunchVersionOfAMissingProgramIsEmpty(t *testing.T) {
	if got := LaunchVersion(filepath.Join(t.TempDir(), "gone")); got != "" {
		t.Errorf("a program that is not there has the version %q, want none", got)
	}
}

// script is a program on disk that runs one shell body.
func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("writing the program: %v", err)
	}
	return path
}

// A terminal's Ctrl-C goes to cria's whole process group, and must not cut off
// the program cria is asking.
func TestAProgramIsAskedInAGroupOfItsOwn(t *testing.T) {
	path := script(t, "exec ps -o pgid= -p $$")

	if group := launchVersion(path, 10*time.Second); group == "" || group == strconv.Itoa(syscall.Getpgrp()) {
		t.Errorf("the program ran in the group %q, want one that is not cria's own (%d)", group, syscall.Getpgrp())
	}
}
