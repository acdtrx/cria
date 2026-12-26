package tools

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// hubCacheBuild is the first llama.cpp build whose `-hf` downloads land in the
// standard Hugging Face hub cache instead of a private ~/.cache/llama.cpp:
// PR ggml-org/llama.cpp#20775, "common : add standard Hugging Face cache
// support", released unchanged as build b8498 (2026-03-24). Below it the bytes a
// server fetches are invisible to cria's cache view, download progress and cache
// surgery, which breaks the single-source-of-truth principle — so an older build
// disables llama serving outright rather than warning (docs/specs/TOOLS.md).
const hubCacheBuild = 8498

// probeTimeout bounds each question put to a llama-server, the host's own or one
// an entry names: a binary that hangs on --version must hang neither cria's
// startup check nor a start.
// Generous on purpose — the first exec after a brew upgrade revalidates
// signatures over ~15 MB of dylibs, and a machine busy serving a model pages
// them in slowly; both were seen pushing an otherwise-40ms run over an earlier
// 3s budget, whose kill was then misread as an unverifiable build.
const probeTimeout = 10 * time.Second

// launchVersionTimeout bounds the version run ahead of a start. It is longer than
// the check's because vllm imports torch before it answers, which takes seconds
// on a warm machine and longer on a cold one; launchVersionLimit is as much of
// the answer as a record keeps (docs/specs/TOOLS.md).
const (
	launchVersionTimeout = 30 * time.Second
	launchVersionLimit   = 1024
)

// The flags this package asks a program about itself with. Both are the
// program's own documented output, read for one fact each: which build this is,
// and whether it takes the flag that turns it into a router.
const (
	versionFlag = "--version"
	helpFlag    = "--help"

	// RouterFlag is how llama-server is told to be a router: the ini preset
	// listing the models it may serve. A build whose `--help` does not name it
	// predates router mode, and would answer a start with an unknown-flag error
	// instead of a server (docs/specs/TOOLS.md). internal/engine composes the
	// flag from here, so the capability cria checks for is the flag cria passes.
	RouterFlag = "--models-preset"
)

// The two positions llama.cpp has printed its build number in. See parseBuild.
const (
	versionPrefix = "version:"
	buildLabel    = "build"
)

// probeRunner runs one of a program's own information flags and returns
// everything it printed. It is this package's one seam: the rest of the check
// reads the filesystem, which a test can build for real.
type probeRunner func(path, flag string) (string, error)

// runProbe is the real runner.
func runProbe(path, flag string) (string, error) { return runFlag(path, flag, probeTimeout) }

// runFlag runs one program with one flag, for no longer than within. llama.cpp
// writes its version banner to stderr, so both streams are captured, and the
// output comes back alongside any failure — a build number the caller can read is
// worth having even from a program that exited badly.
func runFlag(path, flag string, within time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()

	cmd := exec.CommandContext(ctx, path, flag)
	// Without WaitDelay a child that leaked its output pipe to a grandchild keeps
	// the read alive past the kill, and the timeout would not bound this call.
	cmd.WaitDelay = time.Second
	// A group of its own, so a terminal's Ctrl-C to cria's does not reach it: a
	// run cut off that way reads as a program with no version, or an unfit one.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	output, err := cmd.CombinedOutput()
	if err != nil && ctx.Err() != nil {
		// The kill was cria's own timeout: say that, not "signal: killed" — the
		// reader is deciding whether the binary is broken or the machine busy.
		err = fmt.Errorf("took longer than %s: %w", within, err)
	}
	return string(output), err
}

// LaunchVersion is what the program at path prints for --version, as a launch
// records it: trimmed, cut at a fixed length and otherwise as printed. Nothing in
// it is read. It is empty for a program that takes no such flag, exits badly or
// does not answer in time — a note about a start never stands in its way
// (docs/specs/TOOLS.md, The version a launch records).
func LaunchVersion(path string) string { return launchVersion(path, launchVersionTimeout) }

func launchVersion(path string, within time.Duration) string {
	output, err := runFlag(path, versionFlag, within)
	if err != nil {
		// What a failed run printed is a usage error or half an answer, and
		// recording either as a version would be a plausible lie.
		return ""
	}
	printed := strings.TrimSpace(strings.ToValidUTF8(output, ""))
	if len(printed) <= launchVersionLimit {
		return printed
	}
	cut := launchVersionLimit
	for !utf8.RuneStart(printed[cut]) {
		cut--
	}
	return strings.TrimSpace(printed[:cut])
}

// takesRouterFlag reads a `llama-server --help` for the flag that turns it into
// a router. The program's own help is the evidence, rather than a build number
// cria would have to keep a threshold for: the question is whether this binary
// takes the flag, and the binary is the one that answers it.
func takesRouterFlag(help string) bool { return strings.Contains(help, RouterFlag) }

// parseBuild reads the llama.cpp build number out of `llama-server --version`.
// llama.cpp prints it on the version line, in one of the two shapes it has used:
//
//	version: 8498 (8c7957ca3)
//	version: 0.1.0-dev (build 10450, commit ece963f41)
//
// Only those two positions are read. Scanning the rest of the banner for
// something that looks like a build number would be silent-and-plausible; a shape
// cria does not know is reported absent instead (CODING-RULES §4), and the caller
// treats that as too old.
func parseBuild(output string) (int, bool) {
	for _, line := range strings.Split(output, "\n") {
		rest, isVersion := strings.CutPrefix(strings.TrimSpace(line), versionPrefix)
		if !isVersion {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return 0, false
		}
		// The older shape puts the build number straight after the label.
		if build, err := strconv.Atoi(unbracket(fields[0])); err == nil {
			return build, true
		}
		// The current shape puts a version string there and labels the build.
		for i := 0; i+1 < len(fields); i++ {
			if unbracket(fields[i]) != buildLabel {
				continue
			}
			if build, err := strconv.Atoi(unbracket(fields[i+1])); err == nil {
				return build, true
			}
		}
		return 0, false
	}
	return 0, false
}

// unbracket strips the punctuation llama.cpp wraps its version fields in, so
// "(build" and "10450," read as the tokens they are.
func unbracket(field string) string { return strings.Trim(field, "(),") }
