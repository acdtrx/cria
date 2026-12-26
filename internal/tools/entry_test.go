package tools

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"cria/internal/config"
)

const entryFile = "/home/u/.config/cria/models/qwen.toml"

// neverRun fails the test when a program is run to answer what a stat answers.
func neverRun(t *testing.T) probeRunner {
	return func(path, flag string) (string, error) {
		t.Errorf("cria ran `%s %s`, want the file looked at and nothing run", path, flag)
		return "", nil
	}
}

// A path cria cannot run is a missing tool of that entry's: the finding names the
// path, why, and the file to correct.
func TestAnEntrysProgramThatCannotBeRunIsMissing(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatalf("cannot write %s: %v", plain, err)
	}

	for name, test := range map[string]struct{ program, reason string }{
		"no file":        {filepath.Join(dir, "gone"), "no such file"},
		"a directory":    {dir, "it is a directory"},
		"not executable": {plain, "it is not executable"},
	} {
		t.Run(name, func(t *testing.T) {
			tool := checkEntryProgram(LlamaServer, test.program, entryFile, neverRun(t))

			if tool.Status != StatusMissing || tool.Path != "" {
				t.Fatalf("the program is %s at %q, want it missing", tool.Status, tool.Path)
			}
			if string(tool.Name) != test.program || !strings.Contains(tool.Disables, test.reason) || !strings.Contains(tool.Disables, "this entry") {
				t.Errorf("the finding is %q disabling %q, want the path, this entry and %q", tool.Name, tool.Disables, test.reason)
			}
			if !strings.Contains(tool.Fix, entryFile) || !strings.Contains(tool.Fix, "`program`") {
				t.Errorf("the fix is %q, want the key and the file it is in", tool.Fix)
			}
		})
	}
}

// Only a program standing in for llama-server is asked for its build: presence is
// the whole contract of the other three, as it is for the host's own.
func TestOnlyALlamaEntrysProgramIsAskedItsBuild(t *testing.T) {
	program := fakeBin(t, t.TempDir(), "server", "#!/bin/sh\nexit 0\n")
	for _, serves := range []Name{MLXLMServer, VLLM, Splash} {
		if tool := checkEntryProgram(serves, program, entryFile, neverRun(t)); !tool.Usable() || tool.Path != program {
			t.Errorf("a program in place of %s is %s at %q, want it found where the entry named it", serves, tool.Status, tool.Path)
		}
	}
}

// A llama entry's program is held to the host's own three verdicts, in the same
// sentences: the program is what they name, and this entry what they cost.
func TestALlamaEntrysProgramIsJudgedByItsBuild(t *testing.T) {
	execFailed := errors.New("signal: killed")
	program := fakeBin(t, t.TempDir(), LlamaServer, "#!/bin/sh\nexit 0\n")

	for name, test := range map[string]struct {
		output     string
		err        error
		wantStatus Status
		wantCause  string
		wantFix    []string
	}{
		"a current build": {output: versionOutput(hubCacheBuild), wantStatus: StatusFound},
		"an old build": {output: versionOutput(hubCacheBuild - 1), wantStatus: StatusOutdated,
			wantCause: "~/.cache/llama.cpp", wantFix: []string{"upgrade llama.cpp to build " + strconv.Itoa(hubCacheBuild)}},
		"a banner cria cannot read": {output: "a server\n", wantStatus: StatusUnverified,
			wantCause: "`" + program + " --version` reported no build number", wantFix: []string{"run `" + program + " --version` yourself"}},
		"a probe that cannot run": {err: execFailed, wantStatus: StatusUnverified,
			wantCause: "`" + program + " --version` could not be run (signal: killed)", wantFix: []string{"start it again", "check the " + program + " binary"}},
	} {
		t.Run(name, func(t *testing.T) {
			tool := checkEntryProgram(LlamaServer, program, entryFile, func(string, string) (string, error) {
				return test.output, test.err
			})

			if tool.Status != test.wantStatus || string(tool.Name) != program {
				t.Fatalf("%s is %s, want %s to be %s", tool.Name, tool.Status, program, test.wantStatus)
			}
			if test.wantStatus == StatusFound {
				if tool.Path != program || tool.Disables != "" || tool.Fix != "" {
					t.Errorf("a fit program is %+v, want its path and nothing disabled", tool)
				}
				return
			}
			if !strings.Contains(tool.Disables, "starting this entry") || !strings.Contains(tool.Disables, test.wantCause) {
				t.Errorf("the program disables %q, want this entry and %q", tool.Disables, test.wantCause)
			}
			for _, want := range test.wantFix {
				if !strings.Contains(tool.Fix, want) {
					t.Errorf("the fix is %q, want it to contain %q", tool.Fix, want)
				}
			}
		})
	}
}

// An entry's program is one entry's: whatever it answers, the host's own
// llama-server keeps the verdict it had.
func TestAnEntrysProgramLeavesTheHostsVerdictAlone(t *testing.T) {
	dir := pathWith(t, LlamaServer)
	old := fakeBin(t, t.TempDir(), LlamaServer, "#!/bin/sh\nexit 0\n")
	version := func(path, flag string) (string, error) {
		if path == old {
			return versionOutput(hubCacheBuild - 1), nil
		}
		return modernVersion(path, flag)
	}

	before := check(config.Settings{}, version).LlamaServer
	if tool := checkEntryProgram(LlamaServer, old, entryFile, version); tool.Usable() {
		t.Fatalf("the entry's old build is %s, want it refused", tool.Status)
	}
	after := check(config.Settings{}, version).LlamaServer

	if !before.Usable() || after != before || after.Path != filepath.Join(dir, string(LlamaServer)) {
		t.Errorf("the host's llama-server reads %+v after the entry's was refused, want %+v", after, before)
	}
}
