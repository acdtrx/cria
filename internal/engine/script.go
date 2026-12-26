package engine

import (
	"time"

	"cria/internal/config"
	"cria/internal/tools"
)

// script serves entries with a script their author wrote, named by the entry's
// program (docs/specs/SERVE.md, Script-served entries): for a server cria has no
// engine for, or one that is no process on this host. The script is what cria
// spawns, watches and signals, and it makes whatever it starts live and die with
// it. What it owes in return is the contract `cria docs` prints.
type script struct{}

// scriptHealthPath is the one endpoint any OpenAI-compatible server has.
const scriptHealthPath = "/v1/models"

func (script) ID() config.Backend { return config.BackendScript }

// Program is none: no program of the host's serves such an entry, and the one it
// names is its own (EntryTool).
func (script) Program() tools.Name { return "" }

func (script) Tool(tools.Report) (tools.Tool, bool) { return tools.Tool{}, false }

func (script) ModelArgs(launch config.Launch) []string {
	return []string{"--model", launch.Repo}
}

// RequestModel is the repo, which the contract has the script's server answer to.
func (script) RequestModel(launch config.Launch) string { return launch.Repo }

func (script) TakesQuant() bool { return false }

// Liveness is the start time's alone: a script may end in an exec of anything.
func (script) Liveness() LivenessRule { return MatchStart }

func (script) SpawnedIsServer() bool { return false }

func (script) HealthPath() string { return scriptHealthPath }

// LoadsLazily is false: green is taken as loaded, since cria cannot know better of
// a server it has no engine for.
func (script) LoadsLazily() bool { return false }

func (script) SlotsPath() (string, bool) { return "", false }

// StartWithin is thirty minutes. Four-node starts took up to six and a half; the
// margin is for a model's first load on cold compile caches, which once outlasted
// vLLM's own ten-minute engine timeout.
func (script) StartWithin() time.Duration { return 30 * time.Minute }

// StopGrace is a minute: a teardown may reach other machines, and a script killed
// halfway through it leaves servers no signal of cria's can reach.
func (script) StopGrace() time.Duration { return time.Minute }
