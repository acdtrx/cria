package cli

import (
	"fmt"
	"syscall"
)

// physicalMemory is this host's memory in bytes: what /proc/meminfo calls
// MemTotal, asked of the kernel directly.
func physicalMemory() (int64, error) {
	var info syscall.Sysinfo_t
	if err := syscall.Sysinfo(&info); err != nil {
		return 0, fmt.Errorf("cannot read this machine's memory size (sysinfo): %w", err)
	}
	return int64(uint64(info.Totalram) * uint64(info.Unit)), nil
}
