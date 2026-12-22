package serve

import (
	"errors"
	"reflect"
	"testing"

	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/tools"
)

// asked is a lifecycle that answers a start's questions as a test scripts them,
// and writes down which were asked.
type asked struct {
	questions []string
	running   *Server
	use       PortUse
}

func (a *asked) Running(string) (Server, bool, error) {
	a.questions = append(a.questions, "running")
	if a.running == nil {
		return Server{}, false, nil
	}
	return *a.running, true, nil
}

func (a *asked) PortUse(int) (PortUse, error) {
	a.questions = append(a.questions, "port")
	return a.use, nil
}

func (a *asked) Start(entry config.Entry, _ config.Selection, _ tools.Report) (Record, error) {
	a.questions = append(a.questions, "start")
	return Record{EntryID: entry.ID}, nil
}

// Every refusal is met in the order docs/specs/SERVE.md settles, each before the
// questions behind it are asked, and each is a type a face can tell apart.
func TestStartEntryRefusesInOrder(t *testing.T) {
	own := &Server{Record: Record{EntryID: "qwen", PID: 4242, Port: 9999}, Live: true}
	other := &Server{Record: Record{EntryID: "gemma", PID: 4343, Port: 8080}, Live: true}
	usable := usableReport()
	errUnmet := errors.New("not cached")

	for _, test := range []struct {
		name      string
		selection config.Selection
		running   *Server
		report    tools.Report
		unmet     error
		use       PortUse
		asked     []string
		refused   func(error) bool
	}{
		{
			name: "a pick that names nothing", selection: config.Selection{"quant": "q9"},
			running: own, use: PortUse{Managed: other},
			refused: func(err error) bool { return errors.As(err, new(*config.PickError)) },
		},
		{
			name: "already running", running: own, use: PortUse{Managed: other},
			asked:   []string{"running"},
			refused: func(err error) bool { return refusalIn(err).Running != nil },
		},
		{
			name: "no tool", report: tools.Report{LlamaServer: tools.Tool{Status: tools.StatusMissing}}, use: PortUse{Managed: other},
			asked:   []string{"running", "tools"},
			refused: func(err error) bool { return errors.As(err, new(*engine.ToolError)) },
		},
		{
			name: "an unmet condition", report: usable, unmet: errUnmet, use: PortUse{Managed: other},
			asked:   []string{"running", "tools", "condition"},
			refused: func(err error) bool { return errors.Is(err, errUnmet) },
		},
		{
			name: "a held port", report: usable, use: PortUse{Managed: other},
			asked:   []string{"running", "tools", "condition", "port"},
			refused: func(err error) bool { return refusalIn(err).Use.Managed == other },
		},
		{
			name: "its own port, held by itself", report: usable, use: PortUse{Managed: own},
			asked:   []string{"running", "tools", "condition", "port"},
			refused: func(err error) bool { return refusalIn(err).Running == own },
		},
		{
			name: "nothing in the way", report: usable,
			asked:   []string{"running", "tools", "condition", "port", "start"},
			refused: func(err error) bool { return err == nil },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			servers := &asked{running: test.running, use: test.use}
			check := func() tools.Report {
				servers.questions = append(servers.questions, "tools")
				return test.report
			}

			_, err := StartEntry(servers, llamaEntry(), test.selection, check, func(launch config.Launch) error {
				servers.questions = append(servers.questions, "condition")
				if launch.Repo != llamaEntry().Repo {
					t.Errorf("the condition was asked about %+v, want what the entry resolves to", launch)
				}
				return test.unmet
			})

			if !test.refused(err) {
				t.Errorf("the start answered %#v (%v)", err, err)
			}
			if !reflect.DeepEqual(servers.questions, test.asked) {
				t.Errorf("the start asked %q, want %q", servers.questions, test.asked)
			}
		})
	}
}

// refusalIn is the start refusal an error carries, or an empty one.
func refusalIn(err error) *StartRefusal {
	refused := &StartRefusal{}
	errors.As(err, &refused)
	return refused
}
