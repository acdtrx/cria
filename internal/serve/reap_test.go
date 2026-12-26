package serve

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"cria/internal/procs"
	"cria/internal/scripttest"
	"cria/internal/tools"
)

// A server that dies while the cria that spawned it lives on leaves no row
// behind in the process table, however it died, and reads as exited.
func TestADeadServerLeavesNoRowUnderALivingCria(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a real process")
	}
	path := filepath.Join(t.TempDir(), "server")
	program(t, path, `if [ "$1" = --version ]; then echo 1; exit; fi; sleep 0.3; exit 3`)
	manager := New(t.TempDir(), procs.System{})
	entry := llamaEntry()
	entry.Port = scripttest.FreePort(t)

	record, err := manager.Start(entry, nil, tools.Report{LlamaServer: tools.Tool{Name: tools.LlamaServer, Status: tools.StatusFound, Path: path}})
	if err != nil {
		t.Fatalf("starting: %v", err)
	}
	t.Cleanup(func() { _, _ = manager.Kill(record) })
	if live, err := manager.Live(record); err != nil || !live {
		t.Fatalf("the server reads live=%v (%v) right after its start, want it running", live, err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		live, err := manager.Live(record)
		if err != nil {
			t.Fatalf("asking whether it lives: %v", err)
		}
		// `ps` exits non-zero once nothing holds the pid, a defunct row included.
		if !live && exec.Command("ps", "-p", strconv.Itoa(record.PID)).Run() != nil {
			break
		}
		if time.Now().After(deadline) {
			row, _ := exec.Command("ps", "-o", "pid=,stat=,command=", "-p", strconv.Itoa(record.PID)).Output()
			t.Fatalf("the dead server is still in the process table: %s", row)
		}
		time.Sleep(50 * time.Millisecond)
	}

	listing, err := manager.List()
	if err != nil || len(listing.Servers) != 1 || listing.Servers[0].Live {
		t.Errorf("the listing is %+v (%v), want the one server, exited", listing, err)
	}
}
