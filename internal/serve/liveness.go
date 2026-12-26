package serve

import (
	"fmt"
	"path/filepath"
	"strings"

	"cria/internal/engine"
	"cria/internal/procs"
	"cria/internal/tools"
)

// Live reports whether a record still names a running server. The rule is the
// one docs/specs/SERVE.md settles: the pid exists *and* the process identity
// matches what cria recorded at launch. A pid the operating system has since
// handed to something else fails the second half, so it can never impersonate a
// dead server.
//
// A record that fails either half is exited. Exited is a state, not an error:
// it is the crash report, and the record is kept until the entry starts again or
// the user dismisses it.
//
// Which identity rule applies is the engine's answer, read from the backend the
// record carries, so a record still needs nothing but itself.
func (m *Manager) Live(record Record) (bool, error) {
	served, err := engine.For(record.Backend)
	if err != nil {
		return false, err
	}
	m.reap()
	identity, found, err := m.host.Identify(record.PID)
	if err != nil {
		return false, fmt.Errorf("cannot tell whether %s is still running as pid %d: %w", record.EntryID, record.PID, err)
	}
	if !found {
		return false, nil
	}
	return isLaunchedServer(served, record.Identity, record.Command, identity), nil
}

// isLaunchedServer is the identity half of liveness: whether what a pid runs now
// is the server cria recorded under recorded, launched as the argv launched.
//
// Every engine keeps the start time exact, which is what stops a recycled pid
// from impersonating a dead server. Most also keep the argument match
// (procs.Identity.SameProcess). An engine whose server replaces its own command
// line cannot: its pid runs a script, a launcher and then the server, and the
// last of them rewrites the arguments. Its record is matched on the shapes those
// command lines take instead (runsLaunchedServer), and one whose program may go on
// to run anything on the start time alone.
func isLaunchedServer(served engine.Engine, recorded procs.Identity, launched []string, now procs.Identity) bool {
	if served.Liveness() == engine.MatchArguments {
		return recorded.SameProcess(now)
	}
	if (recorded == procs.Identity{}) || recorded.StartedAt != now.StartedAt {
		return false
	}
	return served.Liveness() == engine.MatchStart || runsLaunchedServer(now.Command, launched, served.Program())
}

// runsLaunchedServer reports whether a command line, as `ps` prints it, is one
// of the two shapes a server that replaces its command line takes
// (docs/specs/SERVE.md, Liveness):
//
//   - it ends with the arguments cria launched it with — the script and its
//     launcher both pass them on verbatim, behind programs of their own;
//   - one of its words is a path whose last element is the engine's program —
//     the server names the engine it runs (`--binary …/engine/splash`).
//
// `ps` joins argv with spaces, so the words are whitespace-separated, and the
// path is told from a bare word by its separator, as the foreign scan tells a
// script's path in argv[1] (internal/procs). A command that only has the
// program's name somewhere inside a directory is neither shape: where a package
// manager installs a program is not something the program says about itself.
func runsLaunchedServer(command string, launched []string, program tools.Name) bool {
	if len(launched) > 1 && strings.HasSuffix(command, " "+strings.Join(launched[1:], " ")) {
		return true
	}
	for _, word := range strings.Fields(command) {
		if strings.ContainsRune(word, filepath.Separator) && filepath.Base(word) == string(program) {
			return true
		}
	}
	return false
}

// launchedProgram is what the identity capture at a spawn waits for the new pid
// to show: the program cria launched. For most engines that is the launched
// path, contained in the command line — a script-installed server runs it under
// its interpreter, in argv[1]. An engine whose server replaces its command line
// is asked the liveness question instead, since of its command lines only the
// first names that path, and only for some tens of milliseconds
// (docs/specs/SERVE.md, Process model). A program that may exec anything at once
// has nothing to wait for: whatever the pid shows is it.
func launchedProgram(served engine.Engine, command []string) func(string) bool {
	switch served.Liveness() {
	case engine.MatchProgram:
		return func(running string) bool { return runsLaunchedServer(running, command, served.Program()) }
	case engine.MatchStart:
		return func(string) bool { return true }
	}
	return func(running string) bool { return strings.Contains(running, command[0]) }
}

// Running is whether an entry has a live server right now — the first question
// a start asks (docs/specs/SERVE.md): it costs one record read and one process
// lookup, where the checks behind it exec programs, so an entry that is already
// up is refused before anything else runs.
//
// A record cria cannot read is no answer but a failure: it names a pid cria
// started, and a second server started over it is exactly what this question
// exists to prevent. Asked first, it is also what names the record, where the
// port could only say that some process holds it.
func (m *Manager) Running(entryID string) (Server, bool, error) {
	record, found, err := m.loadRecord(entryID)
	if err != nil {
		return Server{}, false, fmt.Errorf("cannot tell whether %s is already running: %w; delete the record file once the pid it names is gone", entryID, err)
	}
	if !found {
		return Server{}, false, nil
	}
	live, err := m.Live(record)
	if err != nil || !live {
		return Server{}, false, err
	}
	return Server{Record: record, Live: true}, true, nil
}

// List reads every state record and judges it against the process table. It is
// how a fresh cria invocation re-attaches to the servers a previous one started
// (docs/specs/SERVE.md).
//
// A process table that cannot be read fails the whole listing rather than
// reporting servers as exited: "everything stopped" is a plausible-looking
// answer, and it would be a lie (CODING-RULES §4).
func (m *Manager) List() (Listing, error) {
	paths, err := m.recordFiles()
	if err != nil {
		return Listing{}, err
	}

	var listing Listing
	for _, path := range paths {
		id := entryOf(path)
		record, err := readRecord(path, id)
		if err != nil {
			listing.Broken = append(listing.Broken, BrokenRecord{EntryID: id, Path: path, Err: err})
			continue
		}
		live, err := m.Live(record)
		if err != nil {
			return Listing{}, err
		}
		listing.Servers = append(listing.Servers, Server{Record: record, Live: live})
	}
	return listing, nil
}
