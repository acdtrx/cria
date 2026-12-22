package procs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// standIn puts a shell script in place of both programs this package runs.
func standIn(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{psProgram, lsofProgram} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatalf("writing the stand-in for %s: %v", name, err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// asking is every question this package puts to a program, as whether it was
// answered with something and whether it failed.
var asking = map[string]func() (bool, error){
	"Identify":   func() (bool, error) { _, found, err := System{}.Identify(4242); return found, err },
	"Stats":      func() (bool, error) { _, found, err := System{}.Stats(4242); return found, err },
	"WorkingDir": func() (bool, error) { _, found, err := System{}.WorkingDir(4242); return found, err },
	"Listeners":  func() (bool, error) { pids, err := System{}.Listeners(8080); return len(pids) > 0, err },
	"Servers":    func() (bool, error) { servers, err := System{}.Servers(); return len(servers) > 0, err },
}

// A program killed before its verdict said nothing: reading its silence, or the
// row it was cut off in, as an answer would call a running server gone.
func TestAProgramKilledByASignalIsAFailureAndNotAnAbsence(t *testing.T) {
	for _, signal := range []string{"INT", "TERM", "KILL"} {
		for name, printed := range map[string]string{
			"with nothing printed": "",
			"halfway through":      "4242 Tue Dec 22 18:04:11 2026 /opt/llama-serv",
		} {
			t.Run(signal+" "+name, func(t *testing.T) {
				standIn(t, "printf '%s' '"+printed+"'; kill -"+signal+" $$; sleep 5")
				for question, ask := range asking {
					if found, err := ask(); err == nil || found {
						t.Errorf("%s answered found=%v with %v, want a failure", question, found, err)
					}
				}
			})
		}
	}
}

// An exit status is still an answer: nothing there.
func TestAProgramThatExitsNonZeroAnswersAnAbsence(t *testing.T) {
	standIn(t, "exit 1")
	for question, ask := range asking {
		if found, err := ask(); err != nil || found {
			t.Errorf("%s answered found=%v with %v, want a clean absence", question, found, err)
		}
	}
}

// A terminal's Ctrl-C goes to cria's whole process group, and must not reach a
// question cria is asking.
func TestAQuestionIsAskedInAGroupOfItsOwn(t *testing.T) {
	ps, err := exec.LookPath(psProgram)
	if err != nil {
		t.Skip("no ps on this host")
	}
	standIn(t, "exec "+ps+" -o pgid= -p $$")

	out, err := run(psProgram)

	if group := strings.TrimSpace(out); err != nil || group == "" || group == strconv.Itoa(syscall.Getpgrp()) {
		t.Errorf("the question ran in the group %q (%v), want one that is not cria's own (%d)", group, err, syscall.Getpgrp())
	}
}
