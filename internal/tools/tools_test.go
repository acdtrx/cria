package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"cria/internal/config"
)

// fakeBin writes a runnable stand-in for a managed tool into dir and returns its
// path. The body matters only for the one test that runs a tool for real.
func fakeBin(t *testing.T, dir string, name Name, body string) string {
	t.Helper()
	path := filepath.Join(dir, string(name))
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("cannot write %s: %v", path, err)
	}
	return path
}

// pathWith points PATH at a temp directory holding exactly the named tools, so a
// lookup finds those and nothing the developer's own machine happens to have.
func pathWith(t *testing.T, names ...Name) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range names {
		fakeBin(t, dir, name, "#!/bin/sh\nexit 0\n")
	}
	t.Setenv("PATH", dir)
	return dir
}

// versionOutput is the banner a llama.cpp of the given build prints, in the shape
// current builds use.
func versionOutput(build int) string {
	return fmt.Sprintf("version: 0.1.0-dev (build %d, commit ece963f41)\nbuilt with AppleClang 21.0.0.21000101 for Darwin arm64\n", build)
}

// routerHelp is the one line of `llama-server --help` cria reads: the flag that
// turns the program into a router. A build without it predates router mode.
var routerHelp = fmt.Sprintf("  %s PATH    path to INI file containing model presets\n", RouterFlag)

// modernVersion stands in for a llama.cpp new enough to share the hub cache and
// to run as a router, for the tests that are about resolution rather than about
// the build judgement. It answers each flag with that flag's own output, the way
// the program does.
func modernVersion(_, flag string) (string, error) {
	if flag == helpFlag {
		return routerHelp, nil
	}
	return versionOutput(hubCacheBuild), nil
}

func TestCheckResolvesEveryToolFromPath(t *testing.T) {
	dir := pathWith(t, LlamaServer, MLXLMServer, VLLM, Splash, HF)

	report := check(config.Settings{}, modernVersion)

	for _, tool := range report.All() {
		if !tool.Usable() {
			t.Errorf("%s is %s (%s), want found", tool.Name, tool.Status, tool.Disables)
		}
		if want := filepath.Join(dir, string(tool.Name)); tool.Path != want {
			t.Errorf("%s resolved to %q, want %q", tool.Name, tool.Path, want)
		}
		if tool.Override {
			t.Errorf("%s is marked as a config override, but it was found on PATH", tool.Name)
		}
		if tool.Disables != "" || tool.Fix != "" {
			t.Errorf("%s is found yet reports disables=%q fix=%q, want both empty", tool.Name, tool.Disables, tool.Fix)
		}
	}
	if report.LlamaServer.Build != hubCacheBuild {
		t.Errorf("llama-server build is %d, want %d", report.LlamaServer.Build, hubCacheBuild)
	}
}

// The report lists the tools in the order docs/specs/TOOLS.md presents them.
func TestReportAllIsInSpecOrder(t *testing.T) {
	pathWith(t)
	var names []string
	for _, tool := range check(config.Settings{}, modernVersion).All() {
		names = append(names, string(tool.Name))
	}
	if got, want := strings.Join(names, ","), "llama-server,mlx_lm.server,vllm,splash,hf"; got != want {
		t.Errorf("All() lists %s, want %s", got, want)
	}
}

// Absence disables features and is reported; it never fails the check. Each
// finding has to say what is lost and what the user would do about it.
func TestCheckReportsMissingTools(t *testing.T) {
	pathWith(t)

	report := check(config.Settings{}, modernVersion)

	for _, tool := range report.All() {
		if tool.Status != StatusMissing {
			t.Errorf("%s is %s, want missing", tool.Name, tool.Status)
		}
		if tool.Path != "" {
			t.Errorf("%s resolved to %q, want no path", tool.Name, tool.Path)
		}
		if tool.Disables == "" {
			t.Errorf("%s is missing but names nothing it disables", tool.Name)
		}
		if tool.Fix == "" {
			t.Errorf("%s is missing but names no fix", tool.Name)
		}
	}

	// The two server tools leave their entries listed and unstartable; hf costs no
	// cria feature at all, only credentials for gated repos.
	if !strings.Contains(report.LlamaServer.Disables, "llama entries") {
		t.Errorf("llama-server disables %q, want it to name llama entries", report.LlamaServer.Disables)
	}
	if !strings.Contains(report.MLXLMServer.Disables, "mlx entries") {
		t.Errorf("mlx_lm.server disables %q, want it to name mlx entries", report.MLXLMServer.Disables)
	}
	if !strings.Contains(report.VLLM.Disables, "vllm entries") {
		t.Errorf("vllm disables %q, want it to name vllm entries", report.VLLM.Disables)
	}
	if !strings.Contains(report.Splash.Disables, "splash entries") {
		t.Errorf("splash disables %q, want it to name splash entries", report.Splash.Disables)
	}
	if !strings.Contains(report.HF.Disables, "gated repos") {
		t.Errorf("hf disables %q, want it to name gated repos", report.HF.Disables)
	}

	// Every fix points at the [tools] key that would settle it without touching PATH.
	for tool, key := range map[Tool]string{
		report.LlamaServer: "tools.llama_server",
		report.MLXLMServer: "tools.mlx_lm_server",
		report.VLLM:        "tools.vllm",
		report.Splash:      "tools.splash",
		report.HF:          "tools.hf",
	} {
		if !strings.Contains(tool.Fix, key) {
			t.Errorf("%s fix is %q, want it to name %s", tool.Name, tool.Fix, key)
		}
	}
}

// Router mode is a second requirement on the one llama-server: the report reads
// it off the program's own --help, and a build that does not name the flag is
// refused before a spawn could fail on it (docs/specs/TOOLS.md).
func TestTheRouterVerdictReadsTheBinarysOwnHelp(t *testing.T) {
	tests := []struct {
		name        string
		help        string
		wantUsable  bool
		wantMention []string
	}{
		{
			name:       "a build that names the flag serves as a router",
			help:       routerHelp,
			wantUsable: true,
		},
		{
			name:        "a build that does not is refused, naming what it lacks",
			help:        "  --host HOST    ip address to listen on\n",
			wantMention: []string{RouterFlag, "the router", "upgrade llama.cpp"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pathWith(t, LlamaServer)
			probe := func(_, flag string) (string, error) {
				if flag == helpFlag {
					return test.help, nil
				}
				return versionOutput(10450), nil
			}

			report := check(config.Settings{}, probe)
			if !report.LlamaServer.Usable() {
				t.Fatalf("llama-server is %s (%s), want found; router mode is a second question about a fit binary",
					report.LlamaServer.Status, report.LlamaServer.Disables)
			}

			router := report.RouterMode()
			if router.Name != LlamaServer {
				t.Errorf("the router's finding is about %q, want the one program it runs", router.Name)
			}
			if router.Usable() != test.wantUsable {
				t.Fatalf("the router's finding is %s (%s), want usable=%v", router.Status, router.Disables, test.wantUsable)
			}
			if test.wantUsable {
				if router.Disables != "" || router.Fix != "" {
					t.Errorf("a usable router reports disables=%q fix=%q, want both empty", router.Disables, router.Fix)
				}
				return
			}
			for _, want := range test.wantMention {
				if !strings.Contains(router.Disables+" "+router.Fix, want) {
					t.Errorf("the refusal reads %q / %q, want it to name %q", router.Disables, router.Fix, want)
				}
			}
			// The llama engine is untouched: this binary serves entries fine.
			if !report.LlamaServer.Usable() {
				t.Errorf("a build without router mode also disabled llama entries: %s", report.LlamaServer.Disables)
			}
		})
	}
}

// A llama-server cria cannot use at all is the router's answer too, in the words
// the tool check already found for it: it is the same program and the same fix,
// and the router has nothing to add to "it is not installed".
func TestAnUnusableLlamaServerIsTheRoutersAnswerToo(t *testing.T) {
	pathWith(t)

	report := check(config.Settings{}, modernVersion)
	router := report.RouterMode()

	if router != report.LlamaServer {
		t.Errorf("the router's finding is %+v, want the llama-server finding itself: %+v", router, report.LlamaServer)
	}
	if !strings.Contains(router.Disables, "the router") {
		t.Errorf("a missing llama-server disables %q, want it to name the router it also takes away", router.Disables)
	}
}

// The override exists to bypass PATH, so it wins even when PATH would have found
// something.
func TestCheckPrefersTheConfigOverride(t *testing.T) {
	pathWith(t, LlamaServer, MLXLMServer, VLLM, Splash, HF)
	elsewhere := t.TempDir()
	settings := config.Settings{Tools: config.Tools{
		LlamaServer: fakeBin(t, elsewhere, LlamaServer, "#!/bin/sh\nexit 0\n"),
		MLXLMServer: fakeBin(t, elsewhere, MLXLMServer, "#!/bin/sh\nexit 0\n"),
		VLLM:        fakeBin(t, elsewhere, VLLM, "#!/bin/sh\nexit 0\n"),
		Splash:      fakeBin(t, elsewhere, Splash, "#!/bin/sh\nexit 0\n"),
		HF:          fakeBin(t, elsewhere, HF, "#!/bin/sh\nexit 0\n"),
	}}

	for _, tool := range check(settings, modernVersion).All() {
		if !tool.Usable() {
			t.Errorf("%s is %s, want found", tool.Name, tool.Status)
		}
		if want := filepath.Join(elsewhere, string(tool.Name)); tool.Path != want {
			t.Errorf("%s resolved to %q, want the override %q", tool.Name, tool.Path, want)
		}
		if !tool.Override {
			t.Errorf("%s resolved from the override but is not marked as one", tool.Name)
		}
	}
}

// An override that names nothing runnable is a configuration mistake, not a
// reason to search PATH: falling back would make a typo look like a working
// setup. The tool is on PATH throughout, so a fallback would be visible.
func TestCheckRefusesAnUnusableOverride(t *testing.T) {
	tests := []struct {
		name       string
		override   func(t *testing.T, dir string) string
		wantReason string
	}{
		{
			name:       "dangling path",
			override:   func(_ *testing.T, dir string) string { return filepath.Join(dir, "not-installed") },
			wantReason: "no such file",
		},
		{
			name: "a directory",
			override: func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "a-directory")
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatalf("cannot create %s: %v", path, err)
				}
				return path
			},
			wantReason: "it is a directory",
		},
		{
			name: "a file without the executable bit",
			override: func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "not-executable")
				if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o644); err != nil {
					t.Fatalf("cannot write %s: %v", path, err)
				}
				return path
			},
			wantReason: "it is not executable",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pathWith(t, LlamaServer, MLXLMServer, VLLM, Splash, HF)
			override := test.override(t, t.TempDir())
			settings := config.Settings{Tools: config.Tools{LlamaServer: override}}

			report := check(settings, modernVersion)
			llama := report.LlamaServer

			if llama.Status != StatusMissing {
				t.Fatalf("llama-server is %s (path %q), want missing", llama.Status, llama.Path)
			}
			if llama.Path != "" {
				t.Errorf("llama-server resolved to %q, want no path", llama.Path)
			}
			if !strings.Contains(llama.Fix, override) || !strings.Contains(llama.Fix, test.wantReason) {
				t.Errorf("llama-server fix is %q, want it to name %q and %q", llama.Fix, override, test.wantReason)
			}
			// The bad override disables its own tool only.
			if !report.MLXLMServer.Usable() || !report.VLLM.Usable() || !report.Splash.Usable() || !report.HF.Usable() {
				t.Errorf("a bad llama_server override also disabled %s / %s / %s / %s",
					report.MLXLMServer.Status, report.VLLM.Status, report.Splash.Status, report.HF.Status)
			}
		})
	}
}

// The cache check: a llama.cpp older than the build that shares the hub cache
// disables llama serving outright, and a version cria cannot read counts as too
// old (docs/specs/TOOLS.md).
func TestCheckJudgesTheLlamaServerBuild(t *testing.T) {
	execFailed := errors.New("signal: killed")

	tests := []struct {
		name       string
		output     string
		err        error
		wantStatus Status
		wantBuild  int
		wantCause  string
		wantFix    []string
	}{
		{
			name:       "a current build",
			output:     versionOutput(10450),
			wantStatus: StatusFound,
			wantBuild:  10450,
		},
		{
			name:       "exactly the threshold build",
			output:     fmt.Sprintf("version: %d (8c7957ca3)\n", hubCacheBuild),
			wantStatus: StatusFound,
			wantBuild:  hubCacheBuild,
		},
		{
			name:       "one build below the threshold",
			output:     fmt.Sprintf("version: %d (2b6c8e1d1)\n", hubCacheBuild-1),
			wantStatus: StatusOutdated,
			wantBuild:  hubCacheBuild - 1,
			wantCause:  "~/.cache/llama.cpp",
			wantFix:    []string{"upgrade llama.cpp", strconv.Itoa(hubCacheBuild)},
		},
		{
			name:       "an ancient build",
			output:     "version: 4000 (0f1e2d3c4)\n",
			wantStatus: StatusOutdated,
			wantBuild:  4000,
			wantCause:  "~/.cache/llama.cpp",
			wantFix:    []string{"upgrade llama.cpp", strconv.Itoa(hubCacheBuild)},
		},
		{
			// The tool answered in a shape cria does not read: the build is on
			// screen, so the fix sends the reader to look at it.
			name:       "output cria cannot read",
			output:     "llama-server: unrecognized option '--version'\n",
			wantStatus: StatusUnverified,
			wantCause:  "reported no build number",
			wantFix:    []string{"run `llama-server --version` yourself", strconv.Itoa(hubCacheBuild)},
		},
		{
			name:       "no output at all",
			wantStatus: StatusUnverified,
			wantCause:  "reported no build number",
			wantFix:    []string{"run `llama-server --version` yourself"},
		},
		{
			// The probe never ran, so nothing was learned about the build: the fix
			// is another attempt, not an upgrade of a llama.cpp that may be current.
			name:       "the version command itself failed",
			err:        execFailed,
			wantStatus: StatusUnverified,
			wantCause:  execFailed.Error(),
			wantFix:    []string{"the probe could not run", "run cria again"},
		},
		{
			// A program that answered and still exited badly has answered.
			name:       "a readable version despite a failed exit",
			output:     versionOutput(10450),
			err:        execFailed,
			wantStatus: StatusFound,
			wantBuild:  10450,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pathWith(t, LlamaServer)
			version := func(_, flag string) (string, error) {
				if flag == helpFlag {
					return routerHelp, nil
				}
				return test.output, test.err
			}

			llama := check(config.Settings{}, version).LlamaServer

			if llama.Status != test.wantStatus {
				t.Fatalf("llama-server is %s, want %s", llama.Status, test.wantStatus)
			}
			if llama.Build != test.wantBuild {
				t.Errorf("llama-server build is %d, want %d", llama.Build, test.wantBuild)
			}
			if llama.Path == "" {
				t.Error("llama-server was found, so the report must still carry its path")
			}
			if test.wantStatus == StatusFound {
				if llama.Disables != "" || llama.Fix != "" {
					t.Errorf("a fit llama-server reports disables=%q fix=%q, want both empty", llama.Disables, llama.Fix)
				}
				return
			}
			if !strings.Contains(llama.Disables, "llama entries") || !strings.Contains(llama.Disables, test.wantCause) {
				t.Errorf("llama-server disables %q, want it to name llama entries and %q", llama.Disables, test.wantCause)
			}
			// Each verdict carries the answer that matches what cria actually
			// learned: upgrade a build it read and judged, look at a banner it
			// could not read, run again after a probe that never ran.
			for _, want := range test.wantFix {
				if !strings.Contains(llama.Fix, want) {
					t.Errorf("llama-server fix is %q, want it to contain %q", llama.Fix, want)
				}
			}
			if test.wantStatus != StatusOutdated && strings.Contains(llama.Fix, "upgrade llama.cpp to build") {
				t.Errorf("llama-server fix is %q, but no build was read to call old", llama.Fix)
			}
		})
	}
}

// versionAnswer is one reply from `llama-server --version`: what it printed and
// whether the exec itself came back.
type versionAnswer struct {
	output string
	err    error
}

// The version probe is retried once, and only when the exec itself failed: a
// single lost exec — a binary revalidating its signatures, a machine busy
// serving a model — is not evidence about the build. An answer, readable or not,
// is the tool's own reply and is never asked for twice.
func TestTheVersionProbeIsRetriedOnceWhenItCannotRun(t *testing.T) {
	execFailed := errors.New("signal: killed")

	tests := []struct {
		name       string
		answers    []versionAnswer
		wantStatus Status
		wantBuild  int
		wantRuns   int
		wantFix    string
	}{
		{
			name:       "the first exec fails and the second answers",
			answers:    []versionAnswer{{err: execFailed}, {output: versionOutput(10450)}},
			wantStatus: StatusFound,
			wantBuild:  10450,
			wantRuns:   2,
		},
		{
			name:       "both execs fail",
			answers:    []versionAnswer{{err: execFailed}, {err: execFailed}},
			wantStatus: StatusUnverified,
			wantRuns:   2,
			wantFix:    "the probe could not run",
		},
		{
			name:       "a parsed answer is never asked for twice",
			answers:    []versionAnswer{{output: versionOutput(10450)}},
			wantStatus: StatusFound,
			wantBuild:  10450,
			wantRuns:   1,
		},
		{
			name:       "an old build is a parsed answer too",
			answers:    []versionAnswer{{output: fmt.Sprintf("version: %d (2b6c8e1d1)\n", hubCacheBuild-1)}},
			wantStatus: StatusOutdated,
			wantBuild:  hubCacheBuild - 1,
			wantRuns:   1,
			wantFix:    "upgrade llama.cpp",
		},
		{
			name:       "output cria cannot read is still an answer",
			answers:    []versionAnswer{{output: "llama-server: unrecognized option '--version'\n"}},
			wantStatus: StatusUnverified,
			wantRuns:   1,
			wantFix:    "run `llama-server --version` yourself",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pathWith(t, LlamaServer)
			runs := 0
			version := func(_, flag string) (string, error) {
				// The retry rule is the version probe's alone; the help probe that
				// follows a fit build is one run of its own and never counted here.
				if flag == helpFlag {
					return routerHelp, nil
				}
				answer := test.answers[min(runs, len(test.answers)-1)]
				runs++
				return answer.output, answer.err
			}

			llama := check(config.Settings{}, version).LlamaServer

			if runs != test.wantRuns {
				t.Errorf("cria ran `llama-server --version` %d times, want %d", runs, test.wantRuns)
			}
			if llama.Status != test.wantStatus {
				t.Fatalf("llama-server is %s (%s), want %s", llama.Status, llama.Disables, test.wantStatus)
			}
			if llama.Build != test.wantBuild {
				t.Errorf("llama-server build is %d, want %d", llama.Build, test.wantBuild)
			}
			if test.wantFix != "" && !strings.Contains(llama.Fix, test.wantFix) {
				t.Errorf("llama-server fix is %q, want it to contain %q", llama.Fix, test.wantFix)
			}
		})
	}
}

// The exported entry point runs the real version command. llama.cpp prints its
// banner on stderr, so a runner that only read stdout would report every install
// as unverified.
func TestCheckReadsAVersionPrintedOnStderr(t *testing.T) {
	dir := t.TempDir()
	fakeBin(t, dir, LlamaServer, "#!/bin/sh\necho 'version: 9999 (abcdef123)' >&2\necho 'built with cc for test' >&2\n")
	t.Setenv("PATH", dir)

	llama := Check(config.Settings{}).LlamaServer

	if !llama.Usable() {
		t.Fatalf("llama-server is %s (%s), want found", llama.Status, llama.Disables)
	}
	if llama.Build != 9999 {
		t.Errorf("llama-server build is %d, want 9999", llama.Build)
	}
}

// vllm's check is presence alone: `vllm --version` imports torch and takes
// seconds, and the check runs on the TUI's startup path, so cria never executes
// the program to judge it.
func TestVLLMIsFoundWithoutBeingRun(t *testing.T) {
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	fakeBin(t, dir, VLLM, "#!/bin/sh\ntouch '"+ran+"'\nexit 1\n")
	t.Setenv("PATH", dir)

	vllm := Check(config.Settings{}).VLLM

	if !vllm.Usable() {
		t.Fatalf("vllm is %s (%s), want found", vllm.Status, vllm.Disables)
	}
	if want := filepath.Join(dir, string(VLLM)); vllm.Path != want {
		t.Errorf("vllm resolved to %q, want %q", vllm.Path, want)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the tool check executed vllm; presence is its whole contract")
	}
}

// splash's check is presence alone, like vllm's: nothing cria asks of Splash is
// tied to a version, so the program is never executed to judge it
// (docs/specs/TOOLS.md).
func TestSplashIsFoundWithoutBeingRun(t *testing.T) {
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	fakeBin(t, dir, Splash, "#!/bin/sh\ntouch '"+ran+"'\nexit 1\n")
	t.Setenv("PATH", dir)

	splash := Check(config.Settings{}).Splash

	if !splash.Usable() {
		t.Fatalf("splash is %s (%s), want found", splash.Status, splash.Disables)
	}
	if want := filepath.Join(dir, string(Splash)); splash.Path != want {
		t.Errorf("splash resolved to %q, want %q", splash.Path, want)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the tool check executed splash; presence is its whole contract")
	}
}

// A missing splash leaves splash entries listed and unstartable, and its fix
// says how to get it and links the recipe for it (docs/specs/TOOLS.md).
func TestAMissingSplashSaysWhatItDisablesAndLinksItsRecipe(t *testing.T) {
	pathWith(t)

	splash := Check(config.Settings{}).Splash

	if splash.Status != StatusMissing {
		t.Fatalf("splash is %s, want missing", splash.Status)
	}
	if !strings.Contains(splash.Disables, "splash entries") || !strings.Contains(splash.Disables, "unstartable") {
		t.Errorf("splash disables %q, want splash entries named unstartable", splash.Disables)
	}
	for _, want := range []string{"Apple silicon", "tools.splash", backendsGuide + "#splash"} {
		if !strings.Contains(splash.Fix, want) {
			t.Errorf("splash's fix is %q, want it to carry %q", splash.Fix, want)
		}
	}
}

// Every missing tool's fix links its recipe in docs/BACKENDS.md, and every
// anchor it links is a heading there: the guide's headings are the contract the
// fix lines point at, so renaming one without the other fails here.
func TestMissingToolFixesLinkARecipeInTheBackendsGuide(t *testing.T) {
	pathWith(t)
	guide, err := os.ReadFile(filepath.Join("..", "..", "docs", "BACKENDS.md"))
	if err != nil {
		t.Fatalf("cannot read the backends guide: %v", err)
	}
	anchors := map[string]bool{}
	for _, line := range strings.Split(string(guide), "\n") {
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			anchors[githubAnchor(heading)] = true
		}
	}

	for _, tool := range check(config.Settings{}, modernVersion).All() {
		_, anchor, linked := strings.Cut(tool.Fix, backendsGuide+"#")
		if !linked {
			t.Errorf("%s is missing and its fix %q links no recipe in %s", tool.Name, tool.Fix, backendsGuide)
			continue
		}
		if !anchors[anchor] {
			t.Errorf("%s's fix links #%s, which no heading in docs/BACKENDS.md produces", tool.Name, anchor)
		}
	}
}

// githubAnchor is the id GitHub gives a Markdown heading: lowercased, every
// character but letters, digits, spaces, hyphens and underscores dropped, and
// spaces turned into hyphens.
func githubAnchor(heading string) string {
	var anchor strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(heading)) {
		switch {
		case r == ' ':
			anchor.WriteRune('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			anchor.WriteRune(r)
		}
	}
	return anchor.String()
}
