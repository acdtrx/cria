//go:build !darwin

package backup

import (
	"os"
	"syscall"
)

// noFollow refuses to open a link where a file of the backup belongs.
const noFollow = syscall.O_NOFOLLOW

// uncached is macOS's alone: elsewhere the platform offers no per-file way to
// ask for it with the standard library, and the spec asks only where the
// platform lets it (docs/specs/BACKUP.md).
func uncached(*os.File) {}

// flush puts a file's bytes on the disk.
func flush(file *os.File) error { return file.Sync() }
