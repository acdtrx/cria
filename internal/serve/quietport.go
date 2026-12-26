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

// quietPoll is how often a start asks whether the port has gone quiet. The gap
// between the old server's end and the new one's bind is all there is to see, so it
// is short; seconds usually pass in it, while the new server loads.
const quietPoll = 50 * time.Millisecond

// dialer reports whether a connection to one address is answered.
type dialer func(address string) bool

// connects is the real dialer. Only a refused connection says nothing is there: one
// that times out may be a server too busy to accept.
func connects(address string) bool {
	conn, err := net.DialTimeout("tcp", address, probeTimeout)
	if err == nil {
		conn.Close()
	}
	return !errors.Is(err, syscall.ECONNREFUSED)
}

// probeAddress is where a server bound to host and port is reached from here.
func probeAddress(host string, port int) string {
	return net.JoinHostPort(probeTarget(host), strconv.Itoa(port))
}

// awaitQuiet holds a start until the port has refused a connection once, and
// refuses it when that takes longer than the stop's grace: what still answers then
// is nothing the script removed. The script is ended before the refusal, and leaves
// its log and no record.
//
// A script that exits meanwhile ends the wait too. Its record stays and reads
// exited, the crash report every failed start leaves.
func (m *Manager) awaitQuiet(record Record, served engine.Engine) error {
	grace := m.grace(served)
	address := probeAddress(record.Host, record.Port)
	deadline := time.Now().Add(grace)
	// Whether the script lives costs a `ps`, and is asked less often so that it does
	// not widen the gap between two looks at the port.
	var lived time.Time
	for ; m.answers(address); time.Sleep(m.quietPoll) {
		if time.Since(lived) >= m.poll {
			if live, err := m.Live(record); err == nil && !live {
				return nil
			}
			lived = time.Now()
		}
		if time.Now().Before(deadline) {
			continue
		}
		killed, err := m.end(record, grace)
		if err != nil {
			return fmt.Errorf("port %d still answers %s after the start, from something cria cannot see, and the script could not be ended (log: %s): %w",
				record.Port, grace, record.LogPath, err)
		}
		return &StartRefusal{Port: record.Port, Unseen: &Unseen{
			Within: grace, LogPath: record.LogPath, LeftBehind: KilledNote(record, killed),
		}}
	}
	return nil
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
