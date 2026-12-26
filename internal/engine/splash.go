package engine

import (
	"time"

	"cria/internal/config"
	"cria/internal/tools"
)

// splash serves entries with Splash's own Metal server on Apple silicon,
// `splash serve`: one process per entry, launched by Hub reference into the
// Hugging Face cache (docs/cria.md, principle 2). One backend serves both kinds
// of repo Splash takes — a GGUF repo, whose variant the quant names as on
// llama, and an MLX repo, which is its own quantization and takes none
// (docs/specs/CONFIG.md).
//
// The server is two processes in one group, a frontend and the engine it
// starts, which is why a stop signals the group (docs/specs/SERVE.md).
type splash struct{}

// splashHealthPath is Splash's readiness endpoint. Its /health is green as soon
// as the HTTP listener is up; /ready follows the engine, 503 while it drains
// for a stop or relaunches one that failed (docs/specs/SERVE.md).
const splashHealthPath = "/ready"

func (splash) ID() config.Backend { return config.BackendSplash }

func (splash) Program() tools.Name { return tools.Splash }

func (splash) Tool(report tools.Report) (tools.Tool, bool) { return report.Splash, true }

// ModelArgs names the model under --model after the serve subcommand, qualified
// by the GGUF variant when there is one — the spelling `splash serve` takes.
func (splash) ModelArgs(launch config.Launch) []string {
	return []string{"serve", "--model", hubReference(launch)}
}

// RequestModel is the reference exactly as --model was written: Splash lists
// its model under that name and answers 404 to the bare repo of a GGUF variant.
func (splash) RequestModel(launch config.Launch) string { return hubReference(launch) }

func (splash) TakesQuant() bool { return true }

// Liveness is the program's: the pid cria spawns runs the `splash` script, then
// its launcher, then the server under arguments the launcher rewrote — the last
// exec minutes later when the model is still to be fetched.
func (splash) Liveness() LivenessRule { return MatchProgram }

func (splash) SpawnedIsServer() bool { return true }

func (splash) StopGrace() time.Duration { return processGrace }

func (splash) HealthPath() string { return splashHealthPath }

// LoadsLazily is false: Splash accepts connections only once its weights are
// loaded. Its idle release frees them again while /ready stays green, and the
// next request restores them — a released server is running, and nothing cria
// sends would change that.
func (splash) LoadsLazily() bool { return false }

// SlotsPath publishes nothing cria reads: Splash's /status counts active
// requests in a shape of its own, not read today (docs/BACKLOG.md).
func (splash) SlotsPath() (string, bool) { return "", false }

// StartWithin is fifteen minutes. A cached 27B Q4 was ready in under ten
// seconds, but a first start also fetches the model's draft repo, which cache
// presence does not count, and calibrates once per machine — both under this
// window rather than the download budget.
func (splash) StartWithin() time.Duration { return 15 * time.Minute }
