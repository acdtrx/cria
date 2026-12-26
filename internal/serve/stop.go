package serve

import (
	"errors"
	"fmt"
	"syscall"
	"time"

	"cria/internal/engine"
)

// Stop ends a server the way docs/specs/SERVE.md settles it: SIGTERM, a grace
// period for it to release its model and close its port, then SIGKILL. The
// record is removed once the process is confirmed gone — a deliberate stop
// leaves nothing behind, so a record that survives is always a crash.
//
// Stopping a server that has already exited is not a failure: it removes the
// record, which is the state the caller asked for.
//
// Every signal goes to the server's process group, not its pid. cria spawned it
// leading a session of its own, so the group is the server and everything it
// started: a multi-process server's workers — vLLM's engine core, the router's
// child servers — would otherwise outlive a SIGKILL holding their memory.
// Whether the server is gone is still asked of its pid alone: that is the
// process the record names.
//
// It ends the router as readily as an entry's server: the escalation is the
// same signal at the same group, and where the record to remove lives is the
// record's own answer (recordPathOf).
//
// killed reports whether it took a SIGKILL, which is what may leave behind what a
// server started out of a signal's reach (KilledNote).
func (m *Manager) Stop(record Record) (killed bool, err error) {
	served, err := engine.For(record.Backend)
	if err != nil {
		return false, err
	}
	return m.end(record, m.Grace(served))
}

// Kill is Stop without the grace: SIGKILL straight away, for a server that is
// wedged or that the user does not want to wait for.
func (m *Manager) Kill(record Record) (killed bool, err error) {
	return m.end(record, 0)
}

// MayRemain reports whether a stop may have left running what the server started. A
// signal ends every process in the server's group, so only a server that is not one of
// them can outlive a kill: containers and other machines are the script's to clear, and
// a killed script did not.
func MayRemain(record Record, killed bool) bool {
	served, err := engine.For(record.Backend)
	return killed && err == nil && !served.SpawnedIsServer()
}

// KilledNote is what a face says of that, and empty when there is nothing to say.
func KilledNote(record Record, killed bool) string {
	if !MayRemain(record, killed) {
		return ""
	}
	return fmt.Sprintf("%s was killed before it exited, so what it started may still be running, here or on another machine", record.EntryID)
}

// Dismiss clears the record of a server that has exited — the crash report, once
// the user is done with it (docs/specs/SERVE.md). It refuses a live server:
// dropping a running server out of cria's view would leave it holding its port
// with nothing naming it.
func (m *Manager) Dismiss(record Record) error {
	live, err := m.Live(record)
	if err != nil {
		return err
	}
	if live {
		return fmt.Errorf("%s is running as pid %d; stop it rather than dismissing it", record.EntryID, record.PID)
	}
	return removeRecordAt(m.recordPathOf(record))
}

// WithKilledNote is a stop's failure with that same word beside it, for whoever has
// one line for both: a stop can kill and still fail.
func WithKilledNote(err error, record Record, killed bool) error {
	note := KilledNote(record, killed)
	if err == nil || note == "" {
		return err
	}
	return fmt.Errorf("%w; %s", err, note)
}

// StillAnswers reports whether an address goes on answering, for as long as a kill is
// given to take effect: of a killed server only its group's leader is known to be gone.
// A connection that says nothing of the port leaves its last known answer standing.
func (m *Manager) StillAnswers(host string, port int) bool {
	address := probeAddress(host, port)
	answered := false
	for deadline := time.Now().Add(m.confirm); ; time.Sleep(m.quietPoll) {
		switch m.answers(address) {
		case portQuiet:
			return false
		case portAnswers:
			answered = true
		}
		if !time.Now().Before(deadline) {
			return answered
		}
	}
}

// end is the whole escalation. grace is how long SIGTERM is given before SIGKILL
// follows; zero skips SIGTERM entirely. A confirmed exit is what removes the
// record, wherever the record lives (recordPathOf).
func (m *Manager) end(record Record, grace time.Duration) (killed bool, err error) {
	live, err := m.Live(record)
	if err != nil {
		return false, err
	}

	if live && grace > 0 {
		if err := signalled(m.host.TerminateGroup(record.PID)); err != nil {
			return false, err
		}
		gone, err := m.waitGone(record, grace)
		if err != nil {
			return false, err
		}
		live = !gone
	}

	if live {
		sent := m.host.KillGroup(record.PID)
		if err := signalled(sent); err != nil {
			return false, err
		}
		// A group with nobody left in it exited by itself: nothing was killed.
		killed = sent == nil
		gone, err := m.waitGone(record, m.confirm)
		if err != nil {
			return killed, err
		}
		if !gone {
			// The record stays: it names a process that is still holding whatever
			// it holds, and cria must keep showing it rather than forget it.
			return killed, fmt.Errorf("%s did not exit: pid %d is still running %s after SIGKILL",
				record.EntryID, record.PID, m.confirm)
		}
	}
	return killed, removeRecordAt(m.recordPathOf(record))
}

// signalled judges a group signal's answer. ESRCH says no process is left in the
// group — the server exited between the liveness check and the signal — which
// is the outcome the signal was for, not a failure; the wait that follows
// confirms it the same way it confirms any exit.
func signalled(err error) error {
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

// waitGone watches one pid until it stops being the server the record names, or
// until the window runs out.
//
// There is no event to wait on: the lifetime belongs to another process, one
// cria deliberately never waits on (docs/specs/SERVE.md). So this is
// observation — the same `ps` question liveness asks, repeated at a short
// interval and bounded by the caller's window (CODING-RULES §6).
func (m *Manager) waitGone(record Record, window time.Duration) (bool, error) {
	deadline := time.Now().Add(window)
	for {
		time.Sleep(m.poll)
		live, err := m.Live(record)
		if err != nil {
			return false, err
		}
		if !live {
			return true, nil
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
	}
}
