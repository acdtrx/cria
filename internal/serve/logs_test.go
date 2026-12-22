package serve

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The tail is the end of the file and a whole number of lines of it: a log
// longer than the tail keeps its end.
func TestLogTailReadsWholeLinesOffTheEnd(t *testing.T) {
	var log strings.Builder
	for i := range 500 {
		fmt.Fprintf(&log, "line %d\n", i)
	}
	path := writeLogFile(t, log.String())

	read, err := LogTail(path, 200)
	if err != nil {
		t.Fatalf("reading the tail: %v", err)
	}
	if len(read) != 200 {
		t.Fatalf("the tail is %d lines, want 200", len(read))
	}
	if read[0] != "line 300" || read[199] != "line 499" {
		t.Errorf("the tail runs %q…%q, want the last 200 lines", read[0], read[199])
	}
}

// A log longer than the window is read from its end, and the line the window
// began in the middle of is dropped.
func TestLogTailDropsTheLineItsWindowCuts(t *testing.T) {
	path := writeLogFile(t, strings.Repeat("x", logTailBytes)+"\nlast line\n")

	read, err := LogTail(path, 200)
	if err != nil {
		t.Fatalf("reading the tail: %v", err)
	}
	if len(read) != 1 || read[0] != "last line" {
		t.Errorf("the tail is %d lines, want the one whole line in the window", len(read))
	}
}

// A log with nothing in it yet is not a log of one empty line.
func TestLogTailOfAnEmptyLogIsEmpty(t *testing.T) {
	read, err := LogTail(writeLogFile(t, ""), 200)
	if err != nil {
		t.Fatalf("reading the tail: %v", err)
	}
	if len(read) != 0 {
		t.Errorf("an empty log read as %q, want nothing", read)
	}
}

func TestLogTailOfAMissingFileSaysSo(t *testing.T) {
	if _, err := LogTail(filepath.Join(t.TempDir(), "gone.log"), 200); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("reading a log that is gone answered %v, want that it does not exist", err)
	}
}

func writeLogFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "qwen-20260818-145730.log")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("writing a log file: %v", err)
	}
	return path
}
