package backup

import "syscall"

// freeBytes is what an unprivileged writer may still put on a path's volume.
// Linux counts free blocks in fragment-size units, which is not always the
// block size Bsize reports (statfs(2)).
func freeBytes(path string) (int64, error) {
	var stats syscall.Statfs_t
	if err := syscall.Statfs(path, &stats); err != nil {
		return 0, err
	}
	return int64(stats.Bavail) * int64(stats.Frsize), nil
}
