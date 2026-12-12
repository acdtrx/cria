// Package tools resolves the external programs cria drives — llama-server,
// mlx_lm.server, vllm, splash and hf — and reports what each one's state disables
// (docs/specs/TOOLS.md). cria installs nothing: the host provides the tools, so a
// missing or unfit one degrades a feature instead of failing cria.
//
// The report is data. Naming a tool, where it resolved, what its state costs and
// the one action that clears it belongs here; deciding how to show any of that
// belongs to the TUI and the CLI.
package tools

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"

	"cria/internal/config"
)

// Name identifies a managed tool by the program cria would exec, which is also
// the name looked up on PATH.
type Name string

const (
	LlamaServer Name = "llama-server"
	MLXLMServer Name = "mlx_lm.server"
	VLLM        Name = "vllm"
	Splash      Name = "splash"
	HF          Name = "hf"
)

// Status is what the check concluded about one tool. Only StatusFound means cria
// may use it: an outdated or unverifiable llama-server is refused as firmly as an
// absent one, because launching by Hub reference against a private download cache
// would put model bytes where cria cannot see them (docs/specs/TOOLS.md).
type Status int

const (
	StatusFound      Status = iota // resolved, and fit for what cria asks of it
	StatusMissing                  // neither the config override nor PATH names a program cria can run
	StatusOutdated                 // llama-server only: present, but older than hubCacheBuild
	StatusUnverified               // llama-server only: present, but its build went unread — refused like an old one, though the cause is cria's ignorance rather than the build
)

// String names the status the way a report renders it.
func (s Status) String() string {
	switch s {
	case StatusFound:
		return "found"
	case StatusMissing:
		return "missing"
	case StatusOutdated:
		return "outdated"
	case StatusUnverified:
		return "unverified"
	default:
		return fmt.Sprintf("Status(%d)", int(s))
	}
}

// Tool is one managed tool's finding.
type Tool struct {
	Name     Name
	Status   Status
	Path     string // the program cria would exec; empty when the tool was not found
	Override bool   // the path came from the config.toml [tools] table, not from PATH
	Build    int    // llama-server only: the llama.cpp build number read from --version; 0 when unread
	Router   bool   // llama-server only: this build takes the router flags, read from its own --help
	Disables string // what this status takes away; empty while the status is StatusFound
	Fix      string // the action that clears it; empty while the status is StatusFound
}

// Usable reports whether cria may run this tool. Consumers ask this rather than
// enumerating statuses, so a new failure mode cannot silently read as usable.
func (t Tool) Usable() bool { return t.Status == StatusFound }

// Report is the whole tool check. The set is fixed at the programs
// docs/specs/TOOLS.md names, so each is its own field: there is no lookup that
// can miss.
type Report struct {
	LlamaServer Tool
	MLXLMServer Tool
	VLLM        Tool
	Splash      Tool
	HF          Tool
}

// All lists the findings in the order docs/specs/TOOLS.md presents them, for
// consumers that render the whole report.
//
// The router is not among them: it is llama-server in another mode, so it is one
// program to install and one row to read, and its own verdict is derived from
// that row rather than listed beside it (RouterMode).
func (r Report) All() []Tool {
	return []Tool{r.LlamaServer, r.MLXLMServer, r.VLLM, r.Splash, r.HF}
}

// RouterMode is the llama-server finding read for the router's requirement: the
// same binary, asked whether this build takes the router flags cria composes
// (docs/specs/TOOLS.md).
//
// A llama-server cria cannot use at all fails here for its own reason, already
// phrased — it is the same program and the same fix. A build cria can use but
// that predates router mode is refused here alone, so a too-old binary answers
// with what it lacks instead of failing at the spawn with an unknown flag.
func (r Report) RouterMode() Tool {
	tool := r.LlamaServer
	if !tool.Usable() || tool.Router {
		return tool
	}
	tool.Status = StatusOutdated
	tool.Disables = unstartable("the router", fmt.Sprintf(
		"`llama-server --help` names no %s, so this build cannot serve models as a router", RouterFlag))
	tool.Fix = fmt.Sprintf("upgrade llama.cpp to a build whose `llama-server --help` names %s", RouterFlag)
	return tool
}

// Check resolves every managed tool and judges it. It never fails: a tool cria
// cannot find or cannot verify is a finding, not an error.
func Check(settings config.Settings) Report {
	return check(settings, runProbe)
}

// check is Check with its one exec injected, so tests can drive the llama-server
// judgement from canned --version and --help output instead of a real llama.cpp.
func check(settings config.Settings, probe probeRunner) Report {
	return Report{
		LlamaServer: checkLlamaServer(settings.Tools.LlamaServer, probe),
		MLXLMServer: checkMLXLMServer(settings.Tools.MLXLMServer),
		VLLM:        checkVLLM(settings.Tools.VLLM),
		Splash:      checkSplash(settings.Tools.Splash),
		HF:          checkHF(settings.Tools.HF),
	}
}

// checkLlamaServer resolves llama-server and, when it is there, decides whether
// its llama.cpp is recent enough to share the Hugging Face hub cache — the
// condition llama serving depends on (docs/specs/TOOLS.md) — and reads which
// modes this build can serve in.
func checkLlamaServer(override string, version probeRunner) Tool {
	found := resolve(LlamaServer, override)
	tool := Tool{Name: LlamaServer, Path: found.path, Override: found.override != ""}
	if !found.ok() {
		tool.Status = StatusMissing
		tool.Disables = unstartable(llamaServing, "")
		tool.Fix = found.fix("llama_server", "install llama.cpp so llama-server is on PATH", "llama-server")
		return tool
	}

	// A program that printed its version and still exited badly has answered the
	// question, so the exec error only matters when nothing could be parsed.
	output, err := version(found.path, versionFlag)
	build, parsed := parseBuild(output)
	// One immediate retry, and only for a probe that could not run at all: a
	// binary revalidating its signatures or a machine busy serving a model has
	// been seen losing this exec, and a single failed probe is not evidence about
	// the build. An answer — parsed, or printed in a shape cria does not read — is
	// the tool's own reply and is never asked for twice.
	if !parsed && err != nil {
		output, err = version(found.path, versionFlag)
		build, parsed = parseBuild(output)
	}
	switch {
	case !parsed && err != nil:
		// The probe failed, twice: cria knows nothing about this build, which is
		// not the same as knowing it is old. The fix is to run it again, not to
		// upgrade a llama.cpp that may well be current.
		tool.Status = StatusUnverified
		tool.Disables = unstartable(llamaServing, fmt.Sprintf("`llama-server --version` could not be run (%v), twice in a row, so cria could not read this build's version", err))
		tool.Fix = retryFix
		return tool
	case !parsed:
		tool.Status = StatusUnverified
		tool.Disables = unstartable(llamaServing, "`llama-server --version` reported no build number, so cria cannot confirm this build downloads into the Hugging Face hub cache")
		tool.Fix = unreadableVersionFix
		return tool
	case build < hubCacheBuild:
		tool.Status = StatusOutdated
		tool.Build = build
		tool.Disables = unstartable(llamaServing, fmt.Sprintf("build %d downloads models into a private ~/.cache/llama.cpp instead of the Hugging Face hub cache", build))
		tool.Fix = upgradeFix
		return tool
	}
	tool.Build = build

	// Which modes this build serves in is asked only of a binary cria may
	// actually use: one whose verdict is already a refusal is refused for the
	// router too, and asking it a second question would answer nothing new while
	// costing every invocation another exec.
	help, _ := version(found.path, helpFlag)
	tool.Router = takesRouterFlag(help)
	return tool
}

// checkMLXLMServer resolves mlx_lm.server. Presence is the whole contract — no
// mlx-lm behavior cria depends on is tied to a version — and absence is normal on
// any host that is not Apple silicon.
func checkMLXLMServer(override string) Tool {
	found := resolve(MLXLMServer, override)
	tool := Tool{Name: MLXLMServer, Path: found.path, Override: found.override != ""}
	if !found.ok() {
		tool.Status = StatusMissing
		tool.Disables = unstartable("mlx entries", "")
		tool.Fix = found.fix("mlx_lm_server", "install mlx-lm so mlx_lm.server is on PATH (Apple silicon only)", "mlx_lmserver")
	}
	return tool
}

// checkVLLM resolves vllm. Presence is the whole contract, as for mlx_lm.server:
// nothing cria asks of vLLM is tied to a version. And it is never executed here —
// `vllm --version` imports torch and takes seconds, and this check runs on the
// TUI's startup path. Absence is normal on any host without an NVIDIA GPU.
func checkVLLM(override string) Tool {
	found := resolve(VLLM, override)
	tool := Tool{Name: VLLM, Path: found.path, Override: found.override != ""}
	if !found.ok() {
		tool.Status = StatusMissing
		tool.Disables = unstartable("vllm entries", "")
		tool.Fix = found.fix("vllm", "install vLLM so vllm is on PATH (NVIDIA GPU hosts)", "vllm")
	}
	return tool
}

// checkSplash resolves splash. Presence is the whole contract, as for vllm:
// nothing cria asks of Splash is tied to a version, and it releases every few
// days, so a version gate would be chasing it — which is also why it is never
// executed here. Absence is normal on any host that is not Apple silicon.
func checkSplash(override string) Tool {
	found := resolve(Splash, override)
	tool := Tool{Name: Splash, Path: found.path, Override: found.override != ""}
	if !found.ok() {
		tool.Status = StatusMissing
		tool.Disables = unstartable("splash entries", "")
		tool.Fix = found.fix("splash", "install Splash so splash is on PATH (Apple silicon only)", "splash")
	}
	return tool
}

// checkHF resolves hf. Its job is `hf auth login`, and cria reads the token that
// writes; cria runs it for one thing, deleting files whose bytes live in hf's
// shared blob store (docs/specs/TOOLS.md). So its absence is advisory: gated
// repos have no credentials to download with, and such a delete leaves those
// bytes behind.
func checkHF(override string) Tool {
	found := resolve(HF, override)
	tool := Tool{Name: HF, Path: found.path, Override: found.override != ""}
	if !found.ok() {
		tool.Status = StatusMissing
		tool.Disables = "freeing hf's shared blob store: a delete unlinks the repository's own entries and leaves the stored bytes for `hf cache prune`; and without `hf auth login` there is no token, so gated repos fail to download"
		tool.Fix = found.fix("hf", "install the Hugging Face CLI so hf is on PATH, then run `hf auth login`", "hf")
	}
	return tool
}

// The three answers to a llama-server cria will not use, one per verdict. Only
// a build cria actually read and found too old is told to upgrade: advising an
// upgrade after a probe that never ran sends the reader after a version that may
// already be current.
var (
	// upgradeFix answers a build cria read and judged too old.
	upgradeFix = fmt.Sprintf("upgrade llama.cpp to build %d or newer", hubCacheBuild)

	// retryFix answers a probe that could not run: nothing was learned about the
	// build, and the next invocation may well learn it.
	retryFix = "the probe could not run; run cria again, and check the llama-server binary itself if it keeps failing"

	// unreadableVersionFix answers a banner in a shape cria does not read: the
	// build is on screen, so the reader can judge it where cria could not.
	unreadableVersionFix = fmt.Sprintf("run `llama-server --version` yourself: upgrade llama.cpp if it names a build below %d, and report the banner if it names none", hubCacheBuild)
)

// llamaServing is what an unusable llama-server costs: the engine that runs one
// server per entry and the router that runs one for the host are the same
// program, so a binary cria cannot use disables both at once.
const llamaServing = "llama entries and the router"

// unstartable phrases what an unusable tool loses, the way the degradation
// principle puts it: what it serves stays listed, it just cannot start
// (docs/specs/TOOLS.md). because names the cause when the tool is present but
// unfit.
func unstartable(what, because string) string {
	line := "starting " + what + "; they stay listed, marked unstartable"
	if because == "" {
		return line
	}
	return line + " (" + because + ")"
}

// resolution is one tool's lookup: where cria would exec it from, and why an
// override was refused.
type resolution struct {
	path     string // the resolved program; empty when the tool was not found
	override string // the config.toml path that was tried; empty when PATH was searched
	err      error  // why the override was refused; nil otherwise
}

// ok reports whether the lookup found a program to run.
func (r resolution) ok() bool { return r.path != "" }

// fix names the one action that would make this lookup succeed. A refused
// override is a configuration mistake with its own answer; anything else is the
// host missing a program, answered with the install and a link to that tool's
// recipe in the backend guide (docs/specs/TOOLS.md). settingsKey is the key under
// [tools] that overrides this tool, install is the sentence that describes
// getting it onto PATH, and anchor is the recipe's heading anchor in the guide.
func (r resolution) fix(settingsKey, install, anchor string) string {
	if r.err != nil {
		return fmt.Sprintf("config.toml sets tools.%s to %s, which cria cannot run (%v); correct it, or drop the key to search PATH",
			settingsKey, r.override, r.err)
	}
	return install + ", or set tools." + settingsKey + " in config.toml — see " + backendsGuide + "#" + anchor
}

// backendsGuide is the install guide a missing tool's fix points at: one recipe
// per tool, each under a heading whose GitHub anchor the fix names.
const backendsGuide = "https://github.com/acdtrx/cria/blob/main/docs/BACKENDS.md"

// resolve finds one tool: the config.toml [tools] override when the tree sets
// one, a PATH lookup otherwise (docs/specs/TOOLS.md). An override that names
// nothing runnable fails outright rather than falling back to PATH — a typo that
// silently resolved elsewhere would look like a working configuration.
func resolve(name Name, override string) resolution {
	if override != "" {
		if err := executable(override); err != nil {
			return resolution{override: override, err: err}
		}
		return resolution{path: override, override: override}
	}
	path, err := exec.LookPath(string(name))
	if err != nil {
		return resolution{}
	}
	return resolution{path: path}
}

// executable reports why path is not a program cria could run, so a bad override
// is caught by the tool check rather than at the moment of a refused start.
func executable(path string) error {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("no such file")
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return errors.New("it is a directory")
	}
	if info.Mode().Perm()&0o111 == 0 {
		return errors.New("it is not executable")
	}
	return nil
}
