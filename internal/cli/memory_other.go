//go:build !darwin && !linux

package cli

import (
	"errors"
	"runtime"
)

// physicalMemory refuses where cria has no way to ask.
func physicalMemory() (int64, error) {
	return 0, errors.New("cannot read this machine's memory size on " + runtime.GOOS)
}
