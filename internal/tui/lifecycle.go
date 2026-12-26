package tui

import (
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/picks"
	"cria/internal/serve"
	"cria/internal/tools"
)

// This file is where a keypress becomes something happening on the host. Every
// action here runs as a command rather than inside Update: a start execs the
// tool check and asks `lsof` who holds the port, a stop blocks for as long as a
// SIGTERM grace period lasts (docs/specs/SERVE.md), and the frame has to keep
// redrawing while either does.
//
// The frame decides nothing about lifecycle. The order a start asks its
// questions in, what refuses it and what a refusal says are serve's and the
// CLI's alike; what is here is which key asks, and how the answer is drawn.

// The answers an action comes back with.
type (
	// startedMsg is one start attempt: the server it launched, the refusal that
	// stopped it, or the foreign processes holding its port — the one refusal
	// the user can act on from here.
	startedMsg struct {
		entry   config.Entry
		record  serve.Record
		holders []serve.Holder
		err     error
		left    bool // whether a script was killed on the way (leftRunning)
	}
	// actedMsg is what a stop, a kill or a dismiss had to report — which is
	// nothing at all when it worked: the status box shows the result on the
	// next refresh, and the alert line is for what the box cannot show (tui.go).
	// A failure is exactly that, so it travels here. The entry travels either
	// way: it is what the box was drawing as in-flight until this landed.
	actedMsg struct {
		entryID string
		text    string
		bad     bool
	}
	// warmedMsg is one warm's answer: the server was asked for a completion so
	// its weights are loaded, and this says whether the completion came back
	// (docs/specs/SERVE.md). Nothing is reported when it did — the box already
	// shows the server running.
	warmedMsg struct {
		entryID string
		err     error
	}
	// holderKilledMsg is the port asked again after a foreign holder was killed.
	holderKilledMsg struct {
		entry config.Entry
		use   serve.PortUse
		err   error
	}
	// routerStartedMsg is one attempt at starting this host's router: the
	// refusal that stopped it, or nothing at all when it launched. What it
	// composed travels nowhere — the list is drawn from the store and the tree,
	// and the observation this answer triggers redraws it (routerview.go).
	routerStartedMsg struct{ err error }
)

// pendingActions is what cria is in the middle of doing, entry id → the word for
// it. It is honest display state rather than a guess: between the keypress and
// the message the action answers with, cria *is* starting or stopping that
// entry, and the box is where a server's state is read (docs/specs/TUI.md). The
// next observation supersedes it — an entry is only in here while its own action
// is in flight.
type pendingActions map[string]string

// The words the box shows while an action runs. Each is what cria is doing, not
// what it will have done: a restart says so for both of its legs, and an entry
// with nothing to stop is only being started.
const (
	verbStarting   = "starting…"
	verbStopping   = "stopping…"
	verbKilling    = "killing…"
	verbRestarting = "restarting…"
)

// verb is what cria is doing to an entry right now, or the empty string when it
// is doing nothing to it.
func (p pendingActions) verb(entryID string) string { return p[entryID] }

// pend records that an action on one entry is in flight. The map is rebuilt
// rather than written into: the frame is a value that gets copied on every
// message, and a map shared between those copies would let an action change what
// an earlier frame said it was doing.
func (m model) pend(entryID, verb string) model {
	pending := make(pendingActions, len(m.pending)+1)
	maps.Copy(pending, m.pending)
	pending[entryID] = verb
	m.pending = pending
	return m
}

// settled drops an entry's in-flight verb: its action has answered, and what the
// box says about that entry is the observation's job again.
func (m model) settled(entryID string) model {
	if _, waiting := m.pending[entryID]; !waiting {
		return m
	}
	pending := make(pendingActions, len(m.pending))
	maps.Copy(pending, m.pending)
	delete(pending, entryID)
	m.pending = pending
	return m
}

// modal is a refusal the user can answer: the processes holding the port an
// entry asked for, with the kill cria offers here and nowhere else
// (docs/specs/SERVE.md, docs/specs/CLI.md).
type modal struct {
	entry   config.Entry
	holders []serve.Holder
	note    string // what the last answer in the modal did; empty until one has
}

// startSelected is ⏎: start the highlighted entry.
//
// A row with nothing to launch — an entry file cria refused — never reaches
// here: the key is not offered for one, and a key the bar does not draw does
// nothing when pressed. What that row needs is in the detail pane beside it,
// which is the file, the offending key and the fix (docs/specs/CONFIG.md).
func (m model) startSelected() (tea.Model, tea.Cmd) {
	selected, ok := m.selectedRow()
	if !ok || selected.broken != nil {
		return m, nil
	}
	return m.pend(selected.entry.ID, verbStarting), m.launch(selected.entry)
}

// launch is the start sequence as a command, under the picks this frame holds
// for the entry.
func (m model) launch(entry config.Entry) tea.Cmd {
	return m.launchWith(entry, m.picks(entry))
}

// launchWith is that sequence under a selection the caller settled — the stored
// picks for a start, a record's own picks for a replay (restartServer). The
// sequence itself is the one every face goes through (serve.StartEntry).
func (m model) launchWith(entry config.Entry, selection config.Selection) tea.Cmd {
	settings := m.settings()
	check, servers := m.host.tools, m.host.servers
	return func() tea.Msg { return startEntry(entry, selection, settings, check, servers) }
}

// picks is what a start off this frame composes with: the picks the store holds
// for the entry, over its config defaults — the first option of each axis, and
// nothing at all for a flat entry (docs/specs/CONFIG.md). A stored pick naming a
// choice or an option the entry no longer declares falls back to the default
// without a word, which is the store's own doctrine: the entry file is the
// authority that moved (internal/picks).
//
// The merge can only refuse an explicit pick, and a frame has none to give — the
// picker sets defaults, and one-shot picks are CLI territory (docs/specs/TUI.md).
// The refusal it cannot reach is left to travel rather than swallowed: the
// selection it would come back with is nil, and config.Resolve turns that down
// in the detail pane and in serve alike, where quietly falling back to the
// config defaults would launch a combination nobody picked.
func (m model) picks(entry config.Entry) config.Selection {
	selection, _ := picks.Merge(entry, m.stored[entry.ID], nil)
	return selection
}

// startEntry runs that sequence off the UI thread, and says what it was refused
// over the way this frame answers it: a process cria did not start is the
// modal's to describe, and a server of cria's is one keypress on something
// already on screen.
func startEntry(entry config.Entry, selection config.Selection, settings config.Settings, check func(config.Settings) tools.Report, servers servers) startedMsg {
	record, err := serve.StartEntry(servers, entry, selection, func() tools.Report { return check(settings) }, nil)
	var refused *serve.StartRefusal
	switch {
	case err == nil:
		return startedMsg{entry: entry, record: record}
	case !errors.As(err, &refused):
		return startedMsg{entry: entry, err: err}
	case len(refused.Use.Holders) > 0:
		return startedMsg{entry: entry, holders: refused.Use.Holders}
	case refused.Use.Managed != nil:
		return startedMsg{entry: entry, err: managedRefusal(entry, *refused.Use.Managed)}
	}
	return startedMsg{entry: entry, err: refused, left: serve.LeftByStart(refused)}
}

// startRouter is ⏎ in the router's view while nothing is routing: start this
// host's router. The screen is about the router, so the key that starts things
// starts it — where the entry list's ⏎ starts the row under the cursor, this
// list's rows are models of a server that has to exist first (docs/specs/TUI.md).
//
// It is the same sequence `cria router start` runs, in the same order, and every
// refusal it gives is that command's (routerStartSequence).
func (m model) startRouter() (tea.Model, tea.Cmd) {
	if m.tree == nil || m.router.live() {
		return m, nil
	}
	tree, settings := m.tree, m.settings()
	check, servers := m.host.tools, m.host.servers
	return m.pend(string(config.BackendRouter), verbStarting), func() tea.Msg {
		return routerStartSequence(tree, settings, check, servers)
	}
}

// routerStartSequence is that start off the UI thread, refusing in the order
// docs/specs/SERVE.md sets: what the tree declares, then whether one is already
// running, then the tool, then the port — each answered before anything on the
// host has changed.
func routerStartSequence(tree *config.Tree, settings config.Settings, check func(config.Settings) tools.Report, servers servers) routerStartedMsg {
	port, err := serve.RouterPort(tree.Router)
	if err != nil {
		return routerStartedMsg{err: err}
	}
	held, found, err := servers.RouterServer()
	if err != nil {
		return routerStartedMsg{err: err}
	}
	if found && held.Live {
		return routerStartedMsg{err: fmt.Errorf("the router is already running as pid %d on port %d; stop it first",
			held.PID, held.Port)}
	}

	served, err := engine.For(config.BackendRouter)
	if err != nil {
		return routerStartedMsg{err: err}
	}
	report := check(settings)
	if _, err := engine.LaunchTool(served, report); err != nil {
		return routerStartedMsg{err: err}
	}

	use, err := servers.PortUse(port)
	if err != nil {
		return routerStartedMsg{err: err}
	}
	if refusal := routerPortRefusal(tree.Router, port, use); refusal != "" {
		return routerStartedMsg{err: errors.New(refusal)}
	}
	if _, _, err := servers.StartRouter(tree, report); err != nil {
		return routerStartedMsg{err: err}
	}
	return routerStartedMsg{}
}

// routerStarted takes that start's answer. A router that launched says nothing:
// the status box shows it on the observation this fires, and a line announcing
// what the box is about to say is one more true thing to read (tui.go). What it
// composed is drawn on the list the same way — the models it holds, and the ones
// it skipped, are rows there already.
func (m model) routerStarted(msg routerStartedMsg) (model, tea.Cmd) {
	m = m.settled(string(config.BackendRouter))
	m.alert = alert{}
	if msg.err != nil {
		m.alert = alert{text: msg.err.Error(), bad: true}
	}
	return m, m.refresh
}

// routerPortRefusal is why the router cannot have the port its engine file names
// (docs/specs/SERVE.md): a server cria started is stopped by naming it, and a
// process cria did not start is reported and left alone. The held-port modal is
// not offered here — it kills on one entry's behalf, and the router is not an
// entry — so the refusal is a sentence naming the holder and the file that would
// give the router a port of its own.
func routerPortRefusal(router config.RouterConfig, port int, use serve.PortUse) string {
	if held := use.Managed; held != nil {
		return fmt.Sprintf("port %d is already serving %s (pid %d); stop %s first, or give the router a port of its own in %s",
			port, held.EntryID, held.PID, held.EntryID, router.Path)
	}
	if len(use.Holders) == 0 {
		return ""
	}

	holders := make([]string, 0, len(use.Holders))
	for _, holder := range use.Holders {
		holders = append(holders, fmt.Sprintf("pid %d (%s)", holder.PID, orUnreadable(holder.Command)))
	}
	return fmt.Sprintf("port %d is held by a process cria did not start: %s; stop it, or give the router a port of its own in %s",
		port, strings.Join(holders, ", "), router.Path)
}

// managedRefusal is a port held by a server cria started. It needs no modal: the
// fix is one keypress on something already on screen — stop that entry — and the
// status box is where it is (docs/specs/SERVE.md).
func managedRefusal(entry config.Entry, held serve.Server) error {
	if held.EntryID == entry.ID {
		return fmt.Errorf("%s is already running as pid %d on port %d; stop it first",
			entry.ID, held.PID, held.Port)
	}
	return fmt.Errorf("port %d is serving %s (pid %d); stop %s first",
		entry.Port, held.EntryID, held.PID, held.EntryID)
}

// started takes a start's answer. A launched server is recorded as the
// last-started entry, which is what the status box falls back to when nothing is
// running and what restart-last acts on across sessions (docs/specs/TUI.md).
//
// A preferences write that fails does not unstart the server: what was lost is
// cria's memory of it, and that is what the alert says.
//
// The start is no longer in flight either way, so the box stops drawing it as
// such and is asked for the truth immediately: the answer is milliseconds old
// and waiting a whole tick to show it would leave "starting…" on screen after
// cria already knew better.
func (m model) started(msg startedMsg) (model, tea.Cmd) {
	m = m.settled(msg.entry.ID)
	if len(msg.holders) > 0 {
		m.modal = &modal{entry: msg.entry, holders: msg.holders}
		m.alert = alert{text: warned(msg.left, "")}
		return m, m.refresh
	}
	if msg.err != nil {
		m.alert = alert{text: warned(msg.left, msg.err.Error()), bad: true}
		return m, m.refresh
	}

	// The server is up and the status box says so on the next tick; the line
	// that reported the start would only repeat it (tui.go). What a restart's stop may
	// have left behind it cannot show.
	m.prefs.LastStarted = msg.record.EntryID
	m.alert = alert{text: warned(msg.left, "")}
	if err := savePrefs(m.root, m.prefs); err != nil {
		m.alert = alert{text: warned(msg.left, err.Error()), bad: true}
	}
	m.keys.retarget(targetOf(m.listing, m.prefs))
	return m, tea.Batch(m.refresh, m.warmStarted(msg.record))
}

// warmStarted is the load a fresh server still owes whoever uses it: an mlx
// server answers before it has read a weight, and the first completion pays for
// all of them (docs/specs/SERVE.md). cria sends that completion itself, in the
// background — the whole frame keeps redrawing while a load that can take
// minutes runs.
//
// It is fired straight off the start, before the server holds its port: waiting
// for the port to answer is part of the warm (serve.Manager.Warm), so the frame
// has no readiness of its own to track and no second observer of a phase the
// ticker already watches.
//
// An engine whose server loads at startup has nothing to warm and gets no
// command at all; which those are is the engine's own knowledge, not the
// frame's (internal/engine).
func (m model) warmStarted(record serve.Record) tea.Cmd {
	served, err := engine.For(record.Backend)
	if err != nil {
		return func() tea.Msg { return warmedMsg{entryID: record.EntryID, err: err} }
	}
	if !served.LoadsLazily() {
		return nil
	}
	servers := m.host.servers
	return func() tea.Msg {
		return warmedMsg{entryID: record.EntryID, err: servers.Warm(record)}
	}
}

// warmed takes the warm's answer. A load that worked says nothing: the box shows
// the server running, and a line announcing that its weights are in memory would
// be one more true thing to read (tui.go). A load that did not come back is
// exactly what the box cannot show — the server is still running there — so it
// goes on the line under it.
//
// A server that died before it answered says nothing either, for the same
// reason the other way round: the box is already showing it exited, with its log
// one keypress away (docs/specs/TUI.md).
func (m model) warmed(msg warmedMsg) model {
	if msg.err != nil && !errors.Is(msg.err, serve.ErrServerGone) {
		m.alert = alert{text: msg.err.Error(), bad: true}
	}
	return m
}

// acted takes a stop's, a kill's or a dismiss's answer: that entry is no longer
// in flight, and the box is asked for the truth right away rather than at the
// next tick.
func (m model) acted(msg actedMsg) (model, tea.Cmd) {
	m = m.settled(msg.entryID)
	m.alert = alert{text: msg.text, bad: msg.bad}
	return m, m.refresh
}

// stopServer is s on the server it landed on. Stop is global — it acts on a
// running server whatever the list selection is (docs/specs/TUI.md) — and it
// blocks for as long as the grace period plus the kill confirmation lasts
// (docs/specs/SERVE.md), which is why it runs as a command with the ticker
// redrawing behind it.
func (m model) stopServer(record serve.Record) (tea.Model, tea.Cmd) {
	servers := m.host.servers
	return m.pend(record.EntryID, verbStopping), func() tea.Msg {
		killed, err := servers.Stop(record)
		return ended(record, killed, err)
	}
}

// ended is the answer a stop and a kill both come back with. One that worked says
// nothing, since the box shows it, unless it may have left something the box cannot
// show (serve.MayRemain).
func ended(record serve.Record, killed bool, err error) actedMsg {
	left := serve.MayRemain(record, killed)
	if err != nil {
		return actedMsg{entryID: record.EntryID, text: warned(left, err.Error()), bad: true}
	}
	return actedMsg{entryID: record.EntryID, text: warned(left, "")}
}

// leftRunning is serve.KilledNote in the words the notice line has room for.
const leftRunning = "killed; what it started may still run"

// warned puts that warning ahead of whatever else the notice line says: the line is
// cut at the frame's edge, and nothing else on the screen says it.
func warned(left bool, rest string) string {
	switch {
	case !left:
		return rest
	case rest == "":
		return leftRunning
	}
	return leftRunning + "; " + rest
}

// killServer is K: the same stop without the grace period, for a server that is
// wedged or that the user does not want to wait for (docs/specs/SERVE.md).
func (m model) killServer(record serve.Record) (tea.Model, tea.Cmd) {
	servers := m.host.servers
	return m.pend(record.EntryID, verbKilling), func() tea.Msg {
		killed, err := servers.Kill(record)
		return ended(record, killed, err)
	}
}

// dismissRecord is d: clear a crash report the box is showing, once the user is
// done reading it (docs/specs/SERVE.md). It is the one action the box does not
// draw as in-flight: it removes a file and the row goes with it, so there is no
// interval to describe.
func (m model) dismissRecord(record serve.Record) (tea.Model, tea.Cmd) {
	servers := m.host.servers
	return m, func() tea.Msg {
		if err := servers.Dismiss(record); err != nil {
			return actedMsg{entryID: record.EntryID, text: err.Error(), bad: true}
		}
		return actedMsg{entryID: record.EntryID}
	}
}

// restartServer is r on a server cria can see: stop it, then start its entry
// again — the one-keypress swap-back after a stop. Both legs are one action, so
// the box says "restarting" until the second one lands.
//
// The program the second leg needs is checked ahead of the first: a server whose
// build has been deleted, or rebuilt to one cria refuses, keeps running rather than
// being stopped for a start that cannot be (docs/specs/TOOLS.md). Both legs read
// one check of the host's tools.
func (m model) restartServer(record serve.Record) (tea.Model, tea.Cmd) {
	entry, selection, err := m.replayOf(record)
	if err != nil {
		m.alert = alert{text: err.Error(), bad: true}
		return m, nil
	}

	settings := m.settings()
	check, servers := m.host.tools, m.host.servers
	return m.pend(entry.ID, verbRestarting), func() tea.Msg {
		checked := sync.OnceValue(func() tools.Report { return check(settings) })
		if err := serve.Startable(entry, selection, checked); err != nil {
			return startedMsg{entry: entry, err: err}
		}
		killed, err := servers.Stop(record)
		if err != nil {
			return startedMsg{entry: entry, err: err, left: serve.MayRemain(record, killed)}
		}
		landed := startEntry(entry, selection, settings, func(config.Settings) tools.Report { return checked() }, servers)
		landed.left = landed.left || serve.MayRemain(record, killed)
		return landed
	}
}

// restartShownEntry is r with nothing running to act on. The box is showing a
// crash report, or the entry that was started last on a host where nothing is
// (docs/specs/TUI.md), and a restart there is a start: there is nothing to stop.
//
// A crash report is a record, so it is replayed like any other — the box names
// the combination that crashed and the key reproduces it. The last-started entry
// crosses sessions as an id alone, with no record behind it, so that one starts
// on the stored picks exactly as ⏎ on the list would.
func (m model) restartShownEntry() (tea.Model, tea.Cmd) {
	if record, exited := m.exitedRecord(); exited {
		entry, selection, err := m.replayOf(record)
		if err != nil {
			m.alert = alert{text: err.Error(), bad: true}
			return m, nil
		}
		return m.pend(entry.ID, verbStarting), m.launchWith(entry, selection)
	}

	id := m.prefs.LastStarted
	if id == "" {
		return m, nil
	}
	entry, found := m.entryNamed(id)
	if !found {
		m.alert = alert{text: restartsNothing(id), bad: true}
		return m, nil
	}
	return m.pend(entry.ID, verbStarting), m.launch(entry)
}

// replayOf is the launch one record is started again from: its entry as the tree
// declares it now, and the picks the record itself was composed with — never the
// stored ones. The box shows what ran, so a swap-back reproduces it, records
// being self-contained (docs/specs/TUI.md, docs/specs/SERVE.md).
//
// The resolution is serve's, so this key and the restore a `cria validate` owes
// a displaced server refuse the same combinations for the same reasons
// (serve.Replay, CODING-RULES §2). What is the frame's own is *when* it asks:
// before the stop, because falling back to the config defaults would swap the
// model under a swap-back, and stopping first would leave nothing running for
// the refusal to have protected.
func (m model) replayOf(record serve.Record) (config.Entry, config.Selection, error) {
	return serve.Replay(m.tree, record)
}

// restartsNothing is an entry the config tree no longer declares: a record is
// self-contained, but a start needs the file (docs/specs/SERVE.md).
func restartsNothing(id string) string {
	return fmt.Sprintf("%s is not an entry cria can read any more; nothing to restart", id)
}

// pressInModal is the keyboard while a refusal is up: kill what holds the port,
// or leave it alone. Nothing else acts — a start refused for a busy port must
// not become a stop of something else because a key underneath was still live.
func (m model) pressInModal(pressed tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(pressed, m.keys.quit):
		return m, tea.Quit
	case key.Matches(pressed, m.keys.leaveModal):
		m.modal = nil
		return m, nil
	case key.Matches(pressed, m.keys.killHolder):
		return m.killHolders()
	}
	return m, nil
}

// killHolders is the kill the modal offers: every process holding the port, then
// the port asked again. The re-check is what clears the modal — cria does not
// start the entry off the back of a kill, so the user presses ⏎ again once the
// port is free, deliberately (docs/specs/SERVE.md).
func (m model) killHolders() (tea.Model, tea.Cmd) {
	held := *m.modal
	killing := held
	killing.note = "killing…"
	m.modal = &killing

	servers := m.host.servers
	return m, func() tea.Msg {
		for _, holder := range held.holders {
			if err := servers.KillHolder(holder); err != nil {
				return holderKilledMsg{entry: held.entry, err: err}
			}
		}
		use, err := servers.PortUse(held.entry.Port)
		return holderKilledMsg{entry: held.entry, use: use, err: err}
	}
}

// holderKilled takes the answer: a port that is free closes the modal and says
// so, and a port something still holds keeps it up with whoever holds it now.
func (m model) holderKilled(msg holderKilledMsg) model {
	if msg.err != nil {
		if m.modal != nil {
			m.modal.note = msg.err.Error()
		}
		m.alert = alert{text: msg.err.Error(), bad: true}
		return m
	}
	if msg.use.Free() {
		m.modal = nil
		m.alert = alert{text: fmt.Sprintf("port %d is free; ⏎ starts %s", msg.entry.Port, msg.entry.ID)}
		return m
	}

	m.modal = &modal{entry: msg.entry, holders: msg.use.Holders, note: "still held"}
	if held := msg.use.Managed; held != nil {
		m.modal = nil
		m.alert = alert{text: managedRefusal(msg.entry, *held).Error(), bad: true}
	}
	if router := msg.use.Router; router != nil {
		m.modal = nil
		m.alert = alert{text: serve.RouterHolds(msg.entry.Port, router.Record), bad: true}
	}
	return m
}

// panel draws the refusal: which port, who holds it, what each one is running
// and where — the facts docs/specs/SERVE.md requires of this refusal — and the
// two answers to it.
func (h modal) panel(width, rows int) string {
	lines := []string{alarmStyle.Render(fmt.Sprintf(
		"port %d is held by a process cria did not start", h.entry.Port))}

	inner := width - 4
	for _, holder := range h.holders {
		lines = append(lines, detailField("pid", strconv.Itoa(holder.PID), inner, factStyle)...)
		lines = append(lines, detailField("command", orUnreadable(holder.Command), inner, factStyle)...)
		lines = append(lines, detailField("cwd", orUnreadable(holder.WorkingDir), inner, quietStyle)...)
	}
	lines = append(lines, "", quietStyle.Render(fmt.Sprintf(
		"k kills it and asks the port again; esc leaves it alone. %s keeps its port either way.", h.entry.ID)))
	if h.note != "" {
		lines = append(lines, noticeStyle.Render(h.note))
	}
	return pane(paneTitle(modalScope), width, sizeLines(lines, rows-2))
}

// orUnreadable keeps the refusal readable when one of a holder's two details
// could not be read: the pid is the part that matters, and it is already there.
func orUnreadable(value string) string {
	if strings.TrimSpace(value) == "" {
		return "(unreadable)"
	}
	return value
}

// exitedRecord is the crash report the status box is showing, when it is showing
// one. It is the half of "what the box names with nothing running" that has a
// record behind it — the other half is the last-started entry, an id the
// preferences carry across sessions (restartShownEntry, docs/specs/TUI.md).
// A server cria can see is never answered for here: the keys that could mean any
// of several ask which (pick.go). Neither is the router: a restart is one entry's
// combination started again, and the router is composed from no entry at all
// (pick.go, reaches).
func (m model) exitedRecord() (serve.Record, bool) {
	for _, status := range m.listing.Servers {
		if status.Phase == serve.PhaseExited && status.Backend != config.BackendRouter {
			return status.Record, true
		}
	}
	return serve.Record{}, false
}

// settings is the tree-wide configuration an action resolves against — the tool
// overrides, in particular. A tree that has not been read yet has none, and the
// tool check falls back to PATH, which is what an unconfigured host uses anyway.
func (m model) settings() config.Settings {
	if m.tree == nil {
		return config.Settings{}
	}
	return m.tree.Settings
}
