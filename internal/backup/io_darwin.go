package backup

import (
	"os"
	"syscall"
)

// noFollow refuses to open a link where a file of the backup belongs.
const noFollow = syscall.O_NOFOLLOW

// uncached asks macOS to keep a file's data out of its file cache, so a read
// comes from the disk — the share, for the backup folder — rather than from the
// memory the write just went through (docs/specs/BACKUP.md: a copy counts only
// once it has been read back). It is advice, and an error from it is not one
// worth failing a copy over: the read still compares every byte.
func uncached(file *os.File) {
	_, _, _ = syscall.Syscall(syscall.SYS_FCNTL, file.Fd(), syscall.F_NOCACHE, 1)
}

// flush puts a file's bytes on the disk itself: on macOS fsync reaches the
// drive's cache only, and F_FULLFSYNC is what asks the drive to write it. A
// file system that does not take it — a share, often — gets the fsync.
func flush(file *os.File) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, file.Fd(), syscall.F_FULLFSYNC, 0); errno == 0 {
		return nil
	}
	return file.Sync()
}
