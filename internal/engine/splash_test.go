package engine

import (
	"slices"
	"testing"

	"cria/internal/config"
)

// One splash backend serves both kinds of repo Splash takes: a GGUF repo named
// with its variant after a colon, and an MLX repo, which is its own
// quantization and is named bare — under --model, after the serve subcommand
// (docs/specs/CONFIG.md).
func TestASplashLaunchServesTheRepoQualifiedByItsVariant(t *testing.T) {
	engine := splash{}

	gguf := config.Launch{Repo: "unsloth/Qwen3.8-27B-GGUF", Quant: "UD-Q4_K_XL"}
	if got, want := engine.ModelArgs(gguf), []string{"serve", "--model", "unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_XL"}; !slices.Equal(got, want) {
		t.Errorf("a GGUF launch names its model as %v, want %v", got, want)
	}
	mlx := config.Launch{Repo: "mlx-community/Qwen3.8-27B-4bit"}
	if got, want := engine.ModelArgs(mlx), []string{"serve", "--model", "mlx-community/Qwen3.8-27B-4bit"}; !slices.Equal(got, want) {
		t.Errorf("a launch without a quant names its model as %v, want %v", got, want)
	}
	if !engine.TakesQuant() {
		t.Error("the splash engine refuses a quant, though a GGUF repo's variant is one")
	}

	// A request names the model exactly as --model was written: Splash answers
	// 404 to the bare repo of a GGUF variant.
	if got := engine.RequestModel(gguf); got != "unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_XL" {
		t.Errorf("a request names the GGUF model %q, want repo:quant", got)
	}
	if got := engine.RequestModel(mlx); got != "mlx-community/Qwen3.8-27B-4bit" {
		t.Errorf("a request names the MLX model %q, want the repo", got)
	}
}

// What cria asks a Splash server: /ready, which follows the engine where
// /health follows only the listener; nothing to warm, since it accepts
// connections only once loaded; no per-slot signal; and a command line it
// replaces, so its record is matched on that rule (docs/specs/SERVE.md).
func TestASplashServerIsReadyWhenItsEngineIs(t *testing.T) {
	engine := splash{}
	if engine.ID() != config.BackendSplash {
		t.Errorf("the engine claims backend %q, want %q", engine.ID(), config.BackendSplash)
	}
	if engine.Program() != "splash" {
		t.Errorf("the engine runs %q, want splash", engine.Program())
	}
	if got := engine.HealthPath(); got != "/ready" {
		t.Errorf("cria probes %q, want Splash's /ready", got)
	}
	if engine.LoadsLazily() {
		t.Error("a green splash server is reported as still owing its load, though Splash answers only once loaded")
	}
	if path, published := engine.SlotsPath(); published {
		t.Errorf("the engine claims a slot signal at %q, and cria reads none of Splash's", path)
	}
	if !engine.ReplacesCommandLine() {
		t.Error("the engine says its server keeps its command line, though Splash's pid runs three")
	}
}

// Only splash replaces its command line: the rule that loosens the argument
// match is no other engine's (docs/specs/SERVE.md, Liveness).
func TestOnlySplashReplacesItsCommandLine(t *testing.T) {
	for _, engine := range All() {
		if replaces := engine.ReplacesCommandLine(); replaces != (engine.ID() == config.BackendSplash) {
			t.Errorf("engine %q reports ReplacesCommandLine=%v", engine.ID(), replaces)
		}
	}
}
