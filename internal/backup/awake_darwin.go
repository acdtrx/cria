package backup

import (
	"os/exec"
	"strconv"
)

// HoldAwake keeps a Mac from idle sleep while the job runs: a sleeping Mac drops
// the share (docs/specs/BACKUP.md, The job). caffeinate is told the job's pid
// too, so it lets go by itself if the job dies before it can release it. A Mac
// without caffeinate runs the job unheld.
func HoldAwake(pid int) func() {
	cmd := exec.Command("caffeinate", "-i", "-w", strconv.Itoa(pid))
	if err := cmd.Start(); err != nil {
		return func() {}
	}
	return func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}
