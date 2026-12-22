package cli

import (
	"runtime"
	"strings"
	"testing"
)

// The build's own answer: a Mac has a launchd, and any other host is named.
func TestLaunchdIsHereOnMacOSAlone(t *testing.T) {
	err := launchdHere()
	if runtime.GOOS == "darwin" {
		if err != nil {
			t.Errorf("a Mac was refused: %v", err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), runtime.GOOS) {
		t.Errorf("%s answered %v, want a refusal naming it", runtime.GOOS, err)
	}
}
