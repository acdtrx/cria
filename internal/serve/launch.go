package serve

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/tools"
)

// StartRefusal is a start refused over what this host already runs: the entry
// itself, or whatever holds the port it launches on. It carries the holder
// rather than a sentence alone, because what a face offers to do about one is
// its own (docs/specs/SERVE.md, Start).
type StartRefusal struct {
	Port    int     // the port the start asked for
	Running *Server // the entry's own live server; nil when the port is the reason
	Use     PortUse // who holds the port; free when Running or Unseen is the reason
	Unseen  *Unseen // what a script's start learnt of a port no holder can be named for; nil otherwise
}

// Unseen is a port that went on answering through a whole start of a script: held by
// something cria can neither name nor end, or taken over by the script's own server with
// no gap cria could see. The script is ended by then, unless
// EndErr says otherwise.
type Unseen struct {
	Within time.Duration // how long the port was given to go quiet
	Script Record        // the script's own record, which its end removed
	Killed bool          // whether ending it took a SIGKILL (MayRemain)
	EndErr error         // why cria cannot say it ended; nil when it did
}

// LeftByStart reports whether a failed start killed the script it had spawned, so that
// what the script started may still be running.
func LeftByStart(err error) bool {
	var refused *StartRefusal
	return errors.As(err, &refused) && refused.Unseen != nil && MayRemain(refused.Unseen.Script, refused.Unseen.Killed)
}

// Unwrap is the failure under a refusal whose script could not be ended.
func (r *StartRefusal) Unwrap() error {
	if r.Unseen == nil {
		return nil
	}
	return r.Unseen.EndErr
}

func (r *StartRefusal) Error() string {
	switch {
	case r.Running != nil:
		return fmt.Sprintf("%s is already running as pid %d on port %d; stop it first", startName(r.Running.Record), r.Running.PID, r.Running.Port)
	case r.Use.Managed != nil:
		held := r.Use.Managed
		return fmt.Sprintf("port %d is already serving %s (pid %d); stop %s first", r.Port, held.EntryID, held.PID, held.EntryID)
	case r.Use.Router != nil:
		return RouterHolds(r.Port, r.Use.Router.Record)
	case r.Unseen != nil:
		held := fmt.Sprintf("port %d is held by something cria cannot see, or the script served again without leaving it quiet for the second its contract asks: it answered before the start and had not gone quiet %s later",
			r.Port, r.Unseen.Within)
		if r.Unseen.EndErr != nil {
			return fmt.Sprintf("%s, and the script could not be ended (log: %s): %v",
				held, r.Unseen.Script.LogPath, WithKilledNote(r.Unseen.EndErr, r.Unseen.Script, r.Unseen.Killed))
		}
		reason := fmt.Sprintf("%s, so the script was ended (log: %s)", held, r.Unseen.Script.LogPath)
		if note := KilledNote(r.Unseen.Script, r.Unseen.Killed); note != "" {
			reason += "; " + note
		}
		return reason
	}
	holders := make([]string, 0, len(r.Use.Holders))
	for _, holder := range r.Use.Holders {
		holders = append(holders, fmt.Sprintf("pid %d, %s, working directory %s",
			holder.PID, orUnreadable(holder.Command, "command"), orUnreadable(holder.WorkingDir, "directory")))
	}
	return fmt.Sprintf("port %d is held by a process cria did not start: %s", r.Port, strings.Join(holders, "; "))
}

// RouterHolds is what every face says of a port this host's router serves on: it
// is stopped as itself, and no entry's stop reaches it.
func RouterHolds(port int, router Record) string {
	return fmt.Sprintf("port %d is already serving this host's router (pid %d); `cria router stop` first", port, router.PID)
}

// startName is what a refusal calls a server by: its entry, or the router, which
// is no entry's.
func startName(record Record) string {
	if record.Backend == config.BackendRouter {
		return "the router"
	}
	return record.EntryID
}

func orUnreadable(value, what string) string {
	if value == "" {
		return "(" + what + " unreadable)"
	}
	return value
}

// Starter is the part of the lifecycle a start goes through.
type Starter interface {
	Running(entryID string) (Server, bool, error)
	PortUse(port int) (PortUse, error)
	Start(entry config.Entry, selection config.Selection, report tools.Report) (Record, error)
}

// StartEntry is the start every face makes, refusing in the order
// docs/specs/SERVE.md settles. Each step asks for more than the one before it,
// so a start that cannot be is answered by the cheapest question that shows it:
//
//   - the picks resolve, which is a pure read, and a pick naming nothing is
//     answered with the valid names rather than with a busy port;
//   - the entry is not running already, which costs a record and one look at the
//     process table, where everything behind it execs programs: this one must
//     answer at once and run nothing;
//   - the program that serves it is usable, ahead of the port, because a host
//     without llama-server has to hear about llama-server;
//   - the caller's own condition on the launch holds, where it has one, ahead of
//     the port so that nobody stops a server to make room for a start that could
//     not be;
//   - its port is free.
//
// A refusal is a *config.PickError, a *engine.ToolError or a *StartRefusal, or
// carries the *BrokenRecord that keeps cria from telling whether the entry runs.
// Start then asks its version and looks once more at what may have changed under
// that run, right before it spawns.
func StartEntry(servers Starter, entry config.Entry, selection config.Selection, check func() tools.Report, condition func(config.Launch) error) (Record, error) {
	launch, err := config.Resolve(entry, selection)
	if err != nil {
		return Record{}, err
	}
	if held, running, err := servers.Running(entry.ID); err != nil {
		return Record{}, err
	} else if running {
		return Record{}, &StartRefusal{Port: entry.Port, Running: &held}
	}

	report := hostTools(launch, check)
	if err := CheckTool(entry, launch, report); err != nil {
		return Record{}, err
	}

	if condition != nil {
		if err := condition(launch); err != nil {
			return Record{}, err
		}
	}
	if err := refuseIfHeld(servers, entry.ID, entry.Port); err != nil {
		return Record{}, err
	}
	return servers.Start(entry, selection, report)
}

// hostTools runs the tool check for a launch the host's own program serves. One
// that names a program is judged by that program alone (docs/specs/TOOLS.md), so
// it gets an empty report and the check's execs are not paid for.
func hostTools(launch config.Launch, check func() tools.Report) tools.Report {
	if launch.Program != "" {
		return tools.Report{}
	}
	return check()
}

// CheckTool is a start's tool step, and answers with a *engine.ToolError when the
// program that would serve the launch is not one cria may use. A program the entry
// names is looked at here and, for a llama entry, asked its build: that run is a
// start's to pay, so nothing that only reads the tree comes this way.
func CheckTool(entry config.Entry, launch config.Launch, report tools.Report) error {
	served, err := engine.For(entry.Backend)
	if err != nil {
		return err
	}
	if launch.Program == "" {
		_, err := engine.LaunchTool(served, report)
		return err
	}
	if tool := tools.CheckEntryProgram(served.Program(), launch.Program, entry.Path); !tool.Usable() {
		return &engine.ToolError{Tool: tool}
	}
	return nil
}

// Startable answers whether the program a launch to come needs is one cria may use,
// for a caller about to stop a server it means to start again: what could not come
// back must not be stopped (docs/specs/TOOLS.md, A program an entry names). It is a
// start's own tool step, the run of the entry's program included.
func Startable(entry config.Entry, selection config.Selection, check func() tools.Report) error {
	launch, err := config.Resolve(entry, selection)
	if err != nil {
		return err
	}
	return CheckTool(entry, launch, hostTools(launch, check))
}

// refuseIfHeld refuses a start whose port is somebody's. A port the entry itself
// is found serving on is the entry already running; the router, which is no
// entry, starts under no id.
func refuseIfHeld(servers interface {
	PortUse(port int) (PortUse, error)
}, id string, port int) error {
	use, err := servers.PortUse(port)
	switch {
	case err != nil:
		return err
	case use.Managed != nil && use.Managed.EntryID == id:
		return &StartRefusal{Port: port, Running: use.Managed}
	case !use.Free():
		return &StartRefusal{Port: port, Use: use}
	}
	return nil
}
