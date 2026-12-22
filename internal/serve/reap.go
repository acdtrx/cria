package serve

import (
	"errors"
	"syscall"
)

// A server is cria's child for as long as the cria that spawned it runs, and a
// child nobody collects stays in the process table after it died. `cria start`
// is gone long before that; the TUI and the listener are not
// (docs/specs/SERVE.md, Process model).

// spawnServer spawns one server and remembers the pid as a child to collect.
func (m *Manager) spawnServer(l launch) (int, error) {
	pid, err := m.spawn(l)
	if err != nil {
		return 0, err
	}
	m.memory.Lock()
	defer m.memory.Unlock()
	m.spawned[pid] = true
	return pid, nil
}

// reap collects the servers this cria spawned that have died, and waits for
// none. It runs ahead of every liveness question, so a face that keeps looking
// keeps its own table clean.
//
// The exit status is dropped: only the cria that happened to start a server
// could ever read one, and what a face says about a server must not depend on
// which that was. Only pids this process spawned are asked about, and each is
// forgotten once collected, before the operating system can hand it on.
func (m *Manager) reap() {
	m.memory.Lock()
	defer m.memory.Unlock()
	for pid := range m.spawned {
		collected, err := syscall.Wait4(pid, nil, syscall.WNOHANG, nil)
		if collected == pid || errors.Is(err, syscall.ECHILD) {
			delete(m.spawned, pid)
		}
	}
}
