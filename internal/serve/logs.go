package serve

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// logTailBytes is how far back a tail reaches for its lines. Nothing in a
// server's log wraps anywhere near this, so it is the last few hundred lines
// with margin, and a gigabyte log costs one seek.
const logTailBytes = 256 * 1024

// logPath names the file one launch of an entry writes to. Everything the server
// prints lands there raw and is never parsed — the tail is what a person reads
// when a server dies (docs/cria.md, principle 6).
func (m *Manager) logPath(entryID string, at time.Time) string {
	return launchLogPath(m.logsRoot(), entryID, at)
}

// launchLogPath names one launch's log inside the directory that holds it: the
// shared log directory for an entry's server, an engine's own state folder for
// the server that engine runs itself (router.go).
func launchLogPath(dir, name string, at time.Time) string {
	return filepath.Join(dir, name+"-"+at.Format(logStamp)+logExt)
}

// createLog opens a launch's log file. It is opened for appending rather than
// truncating: two launches of one entry inside the same second would otherwise
// have the second erase the first one's crash.
func (m *Manager) createLog(path string) (*os.File, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("cannot create the server log directory %s: %w", dir, err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("cannot create the log file %s: %w", path, err)
	}
	return file, nil
}

// pruneLogs keeps the newest keep logs of one entry and deletes the rest —
// retention by count, at launch, with no rotation machinery
// (docs/specs/SERVE.md). It runs before the launch it makes room for, so a
// directory cria cannot tidy fails the start rather than a server that is
// already running.
//
// Only this entry's logs are considered, and only files whose name carries a
// launch stamp: an entry id can be the prefix of another one, and the stamp is
// what tells "qwen-30b-20260818-150405.log" from any log of entry "qwen".
func (m *Manager) pruneLogs(entryID string, keep int) error {
	return pruneLogsIn(m.logsRoot(), entryID, keep)
}

// pruneLogsIn is that rule in one directory, so a server whose logs live beside
// its own engine's state is kept to the same retention as an entry's.
func pruneLogsIn(dir, name string, keep int) error {
	files, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read the server log directory %s: %w", dir, err)
	}

	type launchLog struct {
		name string
		at   time.Time
	}
	var logs []launchLog
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		at, ok := launchStamp(file.Name(), name)
		if !ok {
			continue
		}
		logs = append(logs, launchLog{name: file.Name(), at: at})
	}

	// Newest first, so what is dropped is the tail. Names break a tie between two
	// launches inside one second, which keeps the order total.
	sort.Slice(logs, func(i, j int) bool {
		if logs[i].at.Equal(logs[j].at) {
			return logs[i].name > logs[j].name
		}
		return logs[i].at.After(logs[j].at)
	})

	for _, log := range logs[min(keep, len(logs)):] {
		path := filepath.Join(dir, log.name)
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("cannot remove the old log %s: %w", path, err)
		}
	}
	return nil
}

// launchStamp reads the launch time out of a log file's name, and reports
// whether the name is a log of this entry at all.
func launchStamp(name, entryID string) (time.Time, bool) {
	rest, ok := strings.CutPrefix(name, entryID+"-")
	if !ok {
		return time.Time{}, false
	}
	rest, ok = strings.CutSuffix(rest, logExt)
	if !ok {
		return time.Time{}, false
	}
	at, err := time.ParseInLocation(logStamp, rest, time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return at, true
}

// LogTail reads the last count lines of a server's log, raw: what a face shows
// when a server died, never a source of facts (docs/cria.md, principle 6).
//
// The read starts at most logTailBytes from the end, so following a log costs
// the same whatever it has grown to, and the first line of that window is
// dropped when the window began mid-line — half a line is not something a server
// printed.
func LogTail(path string, count int) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, err
	}

	at, size := int64(0), info.Size()
	if size > logTailBytes {
		at = size - logTailBytes
	}
	data := make([]byte, size-at)
	read, err := file.ReadAt(data, at)
	// A short read is what a file being appended to while it is read looks like;
	// what came back is still what the server printed.
	if err != nil && read == 0 {
		return nil, err
	}

	printed := strings.TrimRight(string(data[:read]), "\n")
	if printed == "" {
		return nil, nil
	}
	lines := strings.Split(printed, "\n")
	if at > 0 && len(lines) > 0 {
		lines = lines[1:]
	}
	if len(lines) > count {
		lines = lines[len(lines)-count:]
	}
	return lines, nil
}
