//go:build !darwin

package backup

// HoldAwake holds nothing off the Mac: elsewhere idle sleep is the host's own
// business, and a server host rarely sleeps.
func HoldAwake(int) func() { return func() {} }
