//go:build !darwin

package cli

import (
	"errors"
	"runtime"
)

// launchdHere reports why this host has no launchd to run an agent.
func launchdHere() error {
	return errors.New("launchd is macOS's; this host runs " + runtime.GOOS)
}
