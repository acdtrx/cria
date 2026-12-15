package backup

import "syscall"

// volumeOf is the device a path lives on. Two paths on one volume share it; a
// mounted share has a device of its own (docs/specs/BACKUP.md, The folder).
func volumeOf(path string) (uint64, error) {
	var info syscall.Stat_t
	if err := syscall.Stat(path, &info); err != nil {
		return 0, err
	}
	return uint64(info.Dev), nil
}
