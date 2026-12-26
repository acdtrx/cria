package engine

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"cria/internal/config"
)

// Ten seconds end every server that is a process on this host; a script's teardown
// may reach other machines (docs/specs/SERVE.md, Stop).
func TestEveryEngineAnswersItsStopGrace(t *testing.T) {
	for _, engine := range All() {
		want := 10 * time.Second
		if engine.ID() == config.BackendScript {
			want = time.Minute
		}
		if got := engine.StopGrace(); got != want {
			t.Errorf("engine %q is given %s to stop, want %s", engine.ID(), got, want)
		}
	}
}

func TestOnlyAScriptIsNotItsOwnServer(t *testing.T) {
	for _, engine := range All() {
		if itself := engine.SpawnedIsServer(); itself == (engine.ID() == config.BackendScript) {
			t.Errorf("engine %q reports SpawnedIsServer=%v", engine.ID(), itself)
		}
	}
}

// The contract `cria docs` prints is held to by whoever writes a script, so the
// budgets it states are the ones cria applies.
func TestTheContractStatesTheBudgetsCriaApplies(t *testing.T) {
	page := strings.Join(strings.Fields(config.Docs()), " ")
	for _, want := range []string{
		fmt.Sprintf("has %d seconds; after them cria kills", int(script{}.StopGrace().Seconds())),
		fmt.Sprintf("cria waits those %d seconds", int(script{}.StopGrace().Seconds())),
		fmt.Sprintf("a cached model has %d minutes", int(script{}.StartWithin().Minutes())),
		"A 2xx from " + script{}.HealthPath(),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the contract does not say %q", want)
		}
	}
}
