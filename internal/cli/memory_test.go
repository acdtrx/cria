package cli

import (
	"fmt"
	"os"
	"runtime"
	"testing"
)

// The build's own reader, over the host the suite runs on: on Linux it is what
// /proc/meminfo says, to the byte.
func TestPhysicalMemoryIsTheHosts(t *testing.T) {
	memory, err := physicalMemory()
	if err != nil {
		t.Fatalf("this host's memory was not read: %v", err)
	}
	if memory < 1<<30 {
		t.Errorf("this host has %d bytes of memory, want at least a gibibyte", memory)
	}
	if runtime.GOOS != "linux" {
		return
	}
	table, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		t.Fatal(err)
	}
	var kilobytes int64
	if _, err := fmt.Sscanf(string(table), "MemTotal: %d kB", &kilobytes); err != nil {
		t.Fatalf("/proc/meminfo does not start with MemTotal (%v):\n%s", err, table)
	}
	if memory != kilobytes<<10 {
		t.Errorf("this host has %d bytes of memory, want the %d of /proc/meminfo", memory, kilobytes<<10)
	}
}
