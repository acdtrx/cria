package cli

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"cria/internal/config"
	"cria/internal/serve"
	"cria/internal/tools"
)

// validateSynopsis is the command line every validate refusal points back at
// (docs/specs/CLI.md).
const validateSynopsis = "cria validate <id> [choice=option ...] [" + ignoreBusyFlag + "]"

// The exit codes a validation answers with, on top of the two every subcommand
// shares (cli.go). They are four outcomes an agent branches on, and nothing
// finer: the entry serves (exitOK) · it does not, and the machine is as
// validate found it (exitFailure) · validate would not begin, and touched
// nothing (exitRefused) · the machine is NOT as validate found it
// (exitUnrestored), the one outcome a person has to act on.
//
// Refusing and failing to route a command line are the same code deliberately:
// both mean cria did nothing to the host, which is the only distinction a caller
// can act on.
const (
	exitRefused    = exitUsage
	exitUnrestored = 3
)

// validate runs `cria validate <id> [choice=option ...]`: the one blocking
// command that answers whether an entry serves, on a machine that is already
// serving something else.
//
// The protocol is stop the server holding the target's port keeping its record,
// start the target, prove it with a real completion, stop it, and put the
// displaced server back from the record cria held while it was gone. The caller
// — a coding agent that just wrote the entry, on the machine that runs its own
// model — only has to infer before and after: it gets an exit code and one
// reason line, and its own branch never burns.
//
// Everything down to the first stop is a refusal that leaves the host exactly as
// it was; from there on the displaced server is put back whatever happens
// (swap).
func (a *app) validate(args []string) int {
	rest, ignoreBusy, unknown := splitFlag(args, ignoreBusyFlag)
	if unknown != "" {
		return a.usage("validate: unknown flag %s; usage: %s", unknown, validateSynopsis)
	}
	ids, explicit, err := splitPicks(rest)
	if err != nil {
		return a.usage("validate: %v; usage: %s", err, validateSynopsis)
	}
	if len(ids) == 0 {
		return a.usage("validate: no entry named; usage: %s", validateSynopsis)
	}
	if len(ids) > 1 {
		return a.usage("validate: one entry at a time (got %s); usage: %s",
			strings.Join(ids, ", "), validateSynopsis)
	}
	id := ids[0]

	// The tree is read once, before anything is stopped, and held for the whole
	// protocol: putting the displaced server back resolves its record against the
	// tree (serve.Replay), and that resolution must not depend on a config file
	// still reading the same way minutes later.
	tree, err := a.tree()
	if err != nil {
		return a.failWith(exitRefused, "validate %s: %v", id, err)
	}
	entry, found := entryNamed(tree, id)
	if !found {
		return a.failWith(exitRefused, "validate %s: %s", id, unknownEntry(tree, id))
	}
	selection, err := a.launchPicks(entry, explicit)
	if err != nil {
		return a.failWith(exitRefused, "validate %s: %v", id, err)
	}
	// Resolution ahead of every gate, as a start does it (docs/specs/SERVE.md,
	// Start 1): a pick that names nothing must be answered with the valid names,
	// never with a stopped server behind it.
	launch, err := config.Resolve(entry, selection)
	if err != nil {
		return a.failWith(exitRefused, "validate %s: %v", id, err)
	}

	manager, err := a.servers()
	if err != nil {
		return a.failWith(exitRefused, "validate %s: %v", id, err)
	}
	report := a.tools(tree.Settings)
	if err := serve.CheckTool(entry, launch, report); err != nil {
		return a.failWith(exitRefused, "validate %s: %v", id, err)
	}

	displaced, err := manager.Displaced(entry)
	if err != nil {
		return a.failWith(exitRefused, "validate %s: %v", id, err)
	}
	if refusal := a.displacementRefusal(manager, tree, entry, report, displaced, ignoreBusy); refusal != "" {
		return a.failWith(exitRefused, "validate %s: %s", id, refusal)
	}
	return a.swap(manager, tree, entry, selection, report, displaced)
}

// displacementRefusal is why the port a validation needs cannot be taken over,
// or the empty string when it can. It is the last thing asked before the machine
// changes, and the warning it may print on the way is part of the same
// judgement: what cria could not check about the server it is about to stop.
//
// ignoreBusy is the operator's word that a generation cut off mid-answer is
// acceptable, and it lifts that one gate. The other refusals stand under it,
// because none is about anybody's patience: a process cria did not start has no
// record to put it back from, a target already serving elsewhere would be orphaned
// by its own second start, and a holder whose program cria may not use could not
// come back.
func (a *app) displacementRefusal(manager servers, tree *config.Tree, entry config.Entry, report tools.Report, displaced serve.Displacement, ignoreBusy bool) string {
	if len(displaced.Foreign) > 0 {
		return foreignRefusal(entry, displaced.Foreign)
	}
	if displaced.Router != nil {
		return serve.RouterHolds(displaced.Port, *displaced.Router)
	}

	// A target already running somewhere other than the port it declares now is
	// refused rather than displaced: starting it again would write over its own
	// record and leave the first process running with nothing naming it. A target
	// running on that port *is* the holder, and is displaced like any other
	// server — self-validation is the same protocol, not a special case.
	held, running, err := manager.Running(entry.ID)
	if err != nil {
		return err.Error()
	}
	if running && (displaced.Holder == nil || displaced.Holder.EntryID != entry.ID) {
		return fmt.Sprintf("%s is already running as pid %d on port %d, which is not the port it launches on now (%d); validating would leave that process with nothing naming it — `cria stop %s` first",
			held.EntryID, held.PID, held.Port, entry.Port, held.EntryID)
	}

	if displaced.Holder == nil {
		return ""
	}
	if err := unreturnable(tree, *displaced.Holder, report); err != nil {
		return fmt.Sprintf("%s holds port %d, and cria could not put it back afterwards: %v", displaced.Holder.EntryID, displaced.Port, err)
	}
	refusal, warning := a.busyGate(manager, *displaced.Holder, ignoreBusy)
	if warning != "" {
		a.note("%s", warning)
	}
	return refusal
}

// unreturnable is why cria may not use the program a holder's restore needs, or
// nil when it may. A record the tree can no longer replay is not judged here: the
// swap goes ahead over it, and its restore reports it.
func unreturnable(tree *config.Tree, holder serve.Record, report tools.Report) error {
	entry, selection, err := serve.Replay(tree, holder)
	if err != nil {
		return nil
	}
	return serve.Startable(entry, selection, func() tools.Report { return report })
}

// busyGate is what the port holder's own work says about stopping it right now:
// the refusal that keeps a generation from being cut off mid-answer, or the
// warning a swap goes ahead under when cria could not tell.
//
// A busy holder is refused rather than waited out. Queueing would burn the
// caller's own clock invisibly — the caller is a coding agent whose turn is
// running while cria blocks — so the honest answer is the refusal, and the
// action it names is a human's: let the answer finish, or stop the server.
// ignoreBusy is that human having answered already, so the verdict is still read
// and reported, and the swap goes ahead over it.
//
// Unverifiable is neither idle nor busy: it is the case where nothing on the
// machine can answer the question (an mlx server, a llama build without the slot
// endpoint), and the swap proceeds with the risk named rather than refusing —
// the machine that needs validate runs one server on one port, usually the
// caller's own, idle at the moment the tool call executes.
//
// The refusal does not name the override. The agent reading it is the one whose
// request would be cut off, and a bypass on the line it reads is a bypass it
// will take; the flag is documented where the person deciding reads
// (`cria --help`).
func (a *app) busyGate(manager servers, holder serve.Record, ignoreBusy bool) (refusal, warning string) {
	generation := manager.Generating(holder)
	switch generation.Busy {
	case serve.BusyGenerating:
		if ignoreBusy {
			return "", fmt.Sprintf("%s is answering a request on port %d right now; %s was given, so cria stops it mid-answer",
				holder.EntryID, holder.Port, ignoreBusyFlag)
		}
		return fmt.Sprintf("%s is answering a request on port %d right now, and stopping it would cut that answer off; ask the user to let it finish or to stop %s, then validate again",
			holder.EntryID, holder.Port, holder.EntryID), ""
	case serve.BusyUnverifiable:
		return "", fmt.Sprintf("cria cannot tell whether %s is generating right now (%s); validating stops it anyway, so a request in flight would die with it",
			holder.EntryID, generation.Detail)
	}
	return "", ""
}

// swap is the protocol from the first thing it changes: the holder is stopped
// with its record held, the target is put through start-serve-prove-stop, and
// the holder goes back where it was.
//
// Restore is unconditional: whatever the target's verdict, and whether or not
// the operator interrupted, the displaced server is put back before cria says
// anything about the entry it was asked about. The one thing that can stand in
// the way is a target that would not stop — its port is still taken, so putting
// the holder back would spawn a second server onto a port nothing can bind, and
// that is reported as the unrestored machine it is. A target that had to be killed is
// the same where what it started still answers on the port (serve.MayRemain).
func (a *app) swap(manager servers, tree *config.Tree, entry config.Entry, selection config.Selection, report tools.Report, displaced serve.Displacement) int {
	// The Ctrl-C watch covers the protocol and nothing else. A swap abandoned
	// halfway is the one state validate must not leave behind, so an interrupt
	// ends the stages rather than the process, the restore still runs, and the
	// exit says what the machine was left as. Outside this, Ctrl-C ends cria the
	// way it always does.
	interrupted, disarm := a.interrupts()
	defer disarm()

	var held serve.Record
	holding := false
	if holder := displaced.Holder; holder != nil {
		a.printf("stopping %s (holding its record)\n", holder.EntryID)
		// The record travels as a value: the stop removes the file it was read
		// from, and this copy is the only thing that can put the server back.
		stopped, killed, err := manager.Displace(*holder)
		a.noteKilled(*holder, killed)
		if err != nil {
			return a.failWith(exitUnrestored, "validate %s: cannot stop %s on port %d: %v; nothing was validated, and %s may already be down — `cria status` says whether it is still serving",
				entry.ID, holder.EntryID, holder.Port, err, holder.EntryID)
		}
		held, holding = stopped, true
	}

	record, failure := a.runTarget(manager, entry, selection, report, interrupted)

	mayRemain := serve.LeftByStart(failure)
	var unseen *serve.Unseen // why the target's own start was refused; nil when that is not why
	if refused := (*serve.StartRefusal)(nil); errors.As(failure, &refused) {
		unseen = refused.Unseen
	}
	if record != nil {
		a.printf("stopping %s\n", record.EntryID)
		killed, err := manager.Stop(*record)
		a.noteKilled(*record, killed)
		mayRemain = serve.MayRemain(*record, killed)
		if err != nil {
			left := untold(entry, mayRemain, holding, held)
			if _, running, unanswered := manager.Running(entry.ID); unanswered == nil && running {
				left = unrestorable(*record, holding, held)
			}
			return a.failWith(exitUnrestored, "validate %s: started it but cannot stop it again: %v; %s", entry.ID, err, left)
		}
	} else if left, running, err := manager.Running(entry.ID); err != nil {
		return a.failWith(exitUnrestored, "validate %s: %v; %v; %s", entry.ID, failure, err, untold(entry, mayRemain, holding, held))
	} else if running {
		// A start can fail with its process still there: a script no signal ended.
		remains := unrestorable(left.Record, holding, held)
		if unseen != nil {
			remains = unended(left.Record, holding, held)
		}
		return a.failWith(exitUnrestored, "validate %s: %v; %s", entry.ID, failure, remains)
	}
	if mayRemain && manager.StillAnswers(entry.Host, entry.Port) {
		if failure != nil {
			a.note("%s did not validate: %v", entry.ID, failure)
		}
		left := unclearable(entry, holding, held)
		if unseen != nil {
			left = unremoved(unseen.Script, holding, held)
		}
		return a.failWith(exitUnrestored, "validate %s: it was killed, and port %d still answers%s", entry.ID, entry.Port, left)
	}

	if holding {
		a.printf("restoring %s…\n", held.EntryID)
		restored, err := manager.Restore(tree, held, report)
		if err != nil {
			serving := "nothing is serving on"
			if manager.StillAnswers(held.Host, held.Port) {
				serving = "something still answers on"
			}
			way := fmt.Sprintf("`cria start %s` once that is fixed", held.EntryID)
			if _, running, unanswered := manager.Running(held.EntryID); unanswered != nil || running {
				// What its start could not end refuses the next one.
				way = fmt.Sprintf("`cria stop %s`, then `cria start %s`", held.EntryID, held.EntryID)
			}
			return a.failWith(exitUnrestored, "validate %s: %v; %s port %d now — %s", entry.ID, err, serving, held.Port, way)
		}
		a.printf("restored %s as pid %d on %s\n", restored.EntryID, restored.PID, address(restored))
	}

	if failure != nil {
		return a.failWith(exitFailure, "validate %s: %v", entry.ID, failure)
	}
	a.printf("validated %s: it served on port %d and answered a completion\n", entry.ID, displaced.Port)
	return exitOK
}

// runTarget puts the target through the whole of what validation means: start
// it, wait until it serves, and ask it for one real completion — the answer no
// health signal stands in for (serve.Prove).
//
// It answers the record it started, so the caller can stop what it left running,
// and why the target is not validated. A nil record means the start itself never
// happened and there is nothing to stop; a nil error means the entry serves.
func (a *app) runTarget(manager servers, entry config.Entry, selection config.Selection, report tools.Report, interrupted func() bool) (*serve.Record, error) {
	if interrupted() {
		return nil, errors.New("interrupted before it was started")
	}

	a.printf("starting %s…\n", entry.ID)
	record, err := manager.Start(entry, selection, report)
	if err != nil {
		return nil, err
	}
	if _, _, err := a.awaitGreen(manager, record, interrupted); err != nil {
		return &record, err
	}
	if interrupted() {
		return &record, errors.New("interrupted before it was proved")
	}

	a.printf("proving %s…\n", record.EntryID)
	if err := manager.Prove(record); err != nil {
		return &record, err
	}
	return &record, nil
}

// unrestorable says what a target that would not stop leaves behind: the port it
// is still holding, the server that therefore cannot go back onto it, and the
// two commands a person runs to end up where validate promised.
func unrestorable(target serve.Record, holding bool, held serve.Record) string {
	if !holding {
		return fmt.Sprintf("%s is still serving on port %d; `cria stop %s` ends it", target.EntryID, target.Port, target.EntryID)
	}
	return fmt.Sprintf("%s still holds port %d and %s was not put back; `cria stop %s`, then `cria start %s`",
		target.EntryID, target.Port, held.EntryID, target.EntryID, held.EntryID)
}

// untold is the same for a target cria cannot tell is running or not. A script that was
// killed may have left the port taken however it is, so the way on is a question first.
func untold(target config.Entry, mayRemain, holding bool, held serve.Record) string {
	switch {
	case mayRemain && !holding:
		return fmt.Sprintf("`cria status` says whether %s is still running", target.ID)
	case mayRemain:
		return fmt.Sprintf("%s was not put back; `cria status` says whether %s is still running", held.EntryID, target.ID)
	case !holding:
		return fmt.Sprintf("`cria stop %s` ends it if it is still running", target.ID)
	}
	return fmt.Sprintf("%s was not put back; `cria stop %s`, then `cria start %s`", held.EntryID, target.ID, held.EntryID)
}

// unended is the same for a target whose start was refused over a port something else
// held, and whose script outlived that refusal.
func unended(script serve.Record, holding bool, held serve.Record) string {
	if !holding {
		return fmt.Sprintf("the script is still running as pid %d, and the port was held before its start; `cria stop %s` tries again to end it",
			script.PID, script.EntryID)
	}
	return fmt.Sprintf("the script is still running as pid %d and %s was not put back; `cria stop %s`, then `cria start %s`",
		script.PID, held.EntryID, script.EntryID, held.EntryID)
}

// unremoved is the same for a target killed by that refusal. Its script had the whole
// wait to free the port and did not, so the displaced server's own start is the one that
// may (docs/specs/SERVE.md, Validate).
func unremoved(script serve.Record, holding bool, held serve.Record) string {
	const before = ", as it did before the start"
	if !holding {
		return fmt.Sprintf("%s; no cria command ends that (log: %s)", before, script.LogPath)
	}
	return fmt.Sprintf("%s; %s was not put back; `cria start %s`", before, held.EntryID, held.EntryID)
}

// unclearable is the same for a target that served, was killed, and left what it started
// on the port. Its record went with the kill, so a stop alone finds nothing: its next
// start is what removes what the killed script left, which a script owes
// (docs/specs/SERVE.md, Script-served entries).
func unclearable(target config.Entry, holding bool, held serve.Record) string {
	if !holding {
		return fmt.Sprintf("; what it started is still there; `cria start %s` has its script remove it, then `cria stop %s`", target.ID, target.ID)
	}
	return fmt.Sprintf("; what it started still holds it and %s was not put back; `cria start %s`, whose script removes what the killed one left, then `cria stop %s`, then `cria start %s`",
		held.EntryID, target.ID, target.ID, held.EntryID)
}

// watchInterrupt arms the Ctrl-C watch a swap runs under and hands back the two
// halves of it: whether the operator has asked cria to stop, and the disarm that
// gives the signal back to the runtime.
//
// The signal is latched rather than acted on. There is no safe moment to end a
// process partway through a swap, so what an interrupt does is make the next
// stage boundary the last one: the target is abandoned, the displaced server
// goes back, and cria exits saying so. A stage already in flight — a spawn, a
// completion — is bound by its own budget, because the watch is read between
// them and never inside one.
func watchInterrupt() (interrupted func() bool, disarm func()) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt)

	// asked is read and written only by the returned check, which the protocol
	// calls from its own goroutine; the runtime's signal goroutine touches the
	// channel alone.
	asked := false
	return func() bool {
			select {
			case <-signals:
				asked = true
			default:
			}
			return asked
		}, func() {
			signal.Stop(signals)
		}
}

// uninterrupted is the watch a command that does not catch Ctrl-C runs under:
// the answer is always no, because the signal ends the process before anything
// could ask. `cria start --wait` is one — a killed start leaves its server
// running, which is exactly the state it is meant to leave behind.
func uninterrupted() bool { return false }
