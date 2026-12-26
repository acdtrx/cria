package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"cria/internal/remote"
)

// What keeps the listener running is the host's own service manager, under a file
// cria prints and the user installs: launchd's agent (remotelaunchd.go) or
// systemd's unit (remotesystemd.go). Here is what the two are made of
// (docs/specs/REMOTE.md, Keeping it running).

// listenerSetup is the listener as one of those files runs it.
type listenerSetup struct {
	program     string // this binary
	home        string // what it runs in
	output      string // the file it writes to
	environment []listenerVariable
}

type listenerVariable struct{ name, value string }

// listenerEnvironment is what the file carries of the shell that printed it: a
// service manager gives what it runs a bare environment, in which neither the
// user's own programs nor a moved cache would be found.
var listenerEnvironment = []string{"PATH", "HF_HOME", "HF_HUB_CACHE", "XDG_CACHE_HOME"}

// listenerSetup reads the setup off this invocation.
func (a *app) listenerSetup() (listenerSetup, error) {
	program, err := a.executable()
	if err != nil {
		return listenerSetup{}, fmt.Errorf("cannot tell which binary this is: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return listenerSetup{}, err
	}
	root, err := a.stateRoot()
	if err != nil {
		return listenerSetup{}, err
	}
	setup := listenerSetup{program: program, home: home, output: remote.OutputPath(root)}
	for _, name := range listenerEnvironment {
		value := os.Getenv(name)
		if value == "" {
			continue
		}
		// The listener's working directory is the home, so a folder named relative
		// to this one would be another there. PATH is a list, and stays as it is.
		if name != "PATH" {
			if value, err = filepath.Abs(value); err != nil {
				return listenerSetup{}, fmt.Errorf("cannot resolve %s: %w", name, err)
			}
		}
		setup.environment = append(setup.environment, listenerVariable{name, value})
	}
	return setup, nil
}

// check refuses a value the file cannot carry, naming the one at fault and
// quoting no other. file is what the file is called, and unwritable reports a
// character its format has no spelling for.
func (s listenerSetup) check(file string, unwritable func(rune) bool) error {
	written := append([]listenerVariable{
		{"this binary's path", s.program}, {"the home directory", s.home}, {"the output file's path", s.output},
	}, s.environment...)
	for _, held := range written {
		if !utf8.ValidString(held.value) || strings.ContainsFunc(held.value, unwritable) {
			return fmt.Errorf("%s holds a character %s cannot carry: %q", held.name, file, held.value)
		}
	}
	return nil
}
