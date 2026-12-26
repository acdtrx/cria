package serve

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"syscall"
	"time"

	"cria/internal/engine"
)

// A script entry's server can outlive the script that started it: another user's
// container is still answering on the port after a kill, and no question cria may
// ask names it. The next run of the script removes it, and until it has, a green
// probe is the old server's (docs/specs/SERVE.md, Script-served entries).

const (
	// quietPoll is how often a start asks whether the port has gone quiet. The gap
	// between the old server's end and the new one's bind is all there is to see, so
	// it is as short as asking a busy server for a minute allows.
	quietPoll = 5 * time.Millisecond

	// scriptPoll is how often it asks meanwhile whether the script still runs, which
	// costs a `ps`.
	scriptPoll = 250 * time.Millisecond
)

// portState is what one connection says of a port.
type portState int

const (
	portUnknown portState = iota // the connection failed before anything there could speak
	portQuiet                    // it was refused: nothing listens
	portAnswers                  // it was accepted, or timed out as a server too busy to accept makes it
)

// dialer asks one address for a connection.
type dialer func(address string) portState

// connects is the real dialer. It resets the connection it opened rather than
// closing it: one left in TIME_WAIT holds a local port for half a minute, and a
// whole wait's worth of them would use those up.
func connects(address string) portState {
	conn, err := net.DialTimeout("tcp", address, probeTimeout)
	if err == nil {
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetLinger(0)
		}
		conn.Close()
	}
	return stateOf(err)
}

// stateOf reads a dial's outcome. A name lookup that timed out is a timeout too, and
// says nothing of the port.
func stateOf(err error) portState {
	var timeout net.Error
	switch {
	case err == nil:
		return portAnswers
	case errors.Is(err, syscall.ECONNREFUSED):
		return portQuiet
	case errors.As(err, new(*net.DNSError)):
		return portUnknown
	case errors.As(err, &timeout) && timeout.Timeout():
		return portAnswers
	}
	return portUnknown
}

// probeAddress is where a server bound to host and port is reached from here.
func probeAddress(host string, port int) string {
	return net.JoinHostPort(probeTarget(host), strconv.Itoa(port))
}

// awaitQuiet holds a start until the port has refused a connection once, and
// refuses it when the port still answers once the stop's grace is over: that is
// nothing the script removed. The script is ended before the refusal, and leaves its
// log and no record.
//
// A connection that failed any other way ends nothing by itself: taken for quiet, it
// would let the old server's green through.
//
// A script that exits meanwhile ends the wait too. Its record stays and reads
// exited, the crash report every failed start leaves.
func (m *Manager) awaitQuiet(record Record, served engine.Engine) error {
	grace := m.grace(served)
	address := probeAddress(record.Host, record.Port)
	deadline := time.Now().Add(grace)
	over := make(chan struct{})
	defer close(over)
	gone := m.watchGone(record, over)
	for {
		state := m.answers(address)
		if state == portQuiet {
			return nil
		}
		if !time.Now().Before(deadline) {
			if state != portAnswers {
				return nil
			}
			return m.refuseUnseen(record, grace)
		}
		select {
		case <-gone:
			return nil
		case <-time.After(m.quietPoll):
		}
	}
}

// watchGone closes the channel it hands back once the record's process has exited,
// asking until over is closed. It runs beside the port's questions, so that a slow
// `ps` hides no gap from them.
func (m *Manager) watchGone(record Record, over <-chan struct{}) <-chan struct{} {
	gone := make(chan struct{})
	go func() {
		for {
			if live, err := m.Live(record); err == nil && !live {
				close(gone)
				return
			}
			select {
			case <-over:
				return
			case <-time.After(scriptPoll):
			}
		}
	}()
	return gone
}

// refuseUnseen ends the script of a start whose port never went quiet, and says why
// that start is refused.
func (m *Manager) refuseUnseen(record Record, grace time.Duration) error {
	killed, err := m.end(record, grace)
	left := KilledNote(record, killed)
	if err == nil {
		return &StartRefusal{Port: record.Port, Unseen: &Unseen{Within: grace, LogPath: record.LogPath, LeftBehind: left}}
	}
	if left != "" {
		left = "; " + left
	}
	return fmt.Errorf("port %d still answers %s after the start, from something cria cannot see, and the script could not be ended (log: %s): %w%s",
		record.Port, grace, record.LogPath, err, left)
}

// await marks a pid as one whose start still waits for the port, and hands back
// what clears the mark. While it stands the port's answers are not this server's,
// so nothing this Manager observes asks it (docs/specs/SERVE.md).
func (m *Manager) await(pid int) (done func()) {
	m.memory.Lock()
	defer m.memory.Unlock()
	m.awaiting[pid] = true
	return func() {
		m.memory.Lock()
		defer m.memory.Unlock()
		delete(m.awaiting, pid)
	}
}

// awaits reports whether a pid's start still waits for the port to go quiet.
func (m *Manager) awaits(pid int) bool {
	m.memory.Lock()
	defer m.memory.Unlock()
	return m.awaiting[pid]
}

// awaitingDetail is what an observation says in place of an answer meanwhile.
const awaitingDetail = "not asked: what answers on the port was there before this start"
