package config

import (
	"errors"
	"strings"
	"testing"
)

// The path is carried as the file wrote it, into the entry and into every launch
// of it. Whether it names a program is the host's state, so a path with nothing
// at it loads like any other (docs/specs/CONFIG.md, The program an entry names).
func TestAnEntryNamesItsProgram(t *testing.T) {
	const named = "/nowhere/llama.cpp-pr/build/bin/llama-server"
	entry, err := loadOne(t, "", entryWith(`program = "`+named+`"`))
	if err != nil {
		t.Fatalf("an entry naming a program was refused: %v", err)
	}
	launch, err := Resolve(entry, DefaultSelection(entry))
	if err != nil {
		t.Fatalf("resolving: %v", err)
	}
	if entry.Program != named || launch.Program != named {
		t.Errorf("the entry holds the program %q and its launch %q, want %q in both", entry.Program, launch.Program, named)
	}

	plain, err := loadOne(t, "", entryWith(""))
	if err != nil {
		t.Fatalf("an entry naming no program was refused: %v", err)
	}
	if launch, err = Resolve(plain, DefaultSelection(plain)); err != nil || plain.Program != "" || launch.Program != "" {
		t.Errorf("an entry naming no program holds %q and launches %q (%v), want neither", plain.Program, launch.Program, err)
	}
}

// Anything but an absolute path is refused naming the key, and costs the tree
// that entry alone.
func TestAProgramThatIsNotAnAbsolutePathDisablesItsEntryAlone(t *testing.T) {
	for name, value := range map[string]string{
		"a bare name":     `"llama-server"`,
		"a relative path": `"./build/bin/llama-server"`,
		"a home path":     `"~/build/bin/llama-server"`,
		"an empty string": `""`,
		"another type":    `7`,
	} {
		t.Run(name, func(t *testing.T) {
			tree, err := Load(writeTree(t, map[string]string{
				"models/demo.toml":    entryWith("program = " + value),
				"models/healthy.toml": entryWith(""),
			}))
			if err != nil {
				t.Fatalf("the whole tree was refused: %v", err)
			}
			if len(tree.Entries) != 1 || tree.Entries[0].ID != "healthy" || len(tree.Broken) != 1 {
				t.Fatalf("the tree loaded %+v and refused %+v, want demo refused alone", tree.Entries, tree.Broken)
			}
			var refused *KeyError
			if !errors.As(tree.Broken[0].Err, &refused) || refused.Key != "program" {
				t.Errorf("the refusal is %v, want one naming the key program", tree.Broken[0].Err)
			}
		})
	}
}

// The example a new entry starts from names no program until somebody uncomments
// the line, and the line is a valid one when they do. A script entry has no other
// program, so its example names one.
func TestTheExampleProgramIsCommentedOut(t *testing.T) {
	declared := entrySchema.lookup("program")
	if declared == nil {
		t.Fatal("the entry schema declares no program")
	}
	for _, backend := range Backends() {
		example := ExampleEntry(backend)
		if backend == BackendScript {
			if want := "\nprogram = " + declared.exampleFor(backend) + "\n"; !strings.Contains(example, want) {
				t.Errorf("the script example does not hold %q", want)
			}
			continue
		}
		if want := "\n# program = " + declared.exampleFor(backend) + "\n"; !strings.Contains(example, want) {
			t.Errorf("the %q example does not hold %q", backend, want)
		}
		entry, err := loadOne(t, "", example)
		if err != nil || entry.Program != "" {
			t.Errorf("the %q example loaded with the program %q (%v), want none", backend, entry.Program, err)
		}

		uncommented := strings.Replace(example, "\n# program = ", "\nprogram = ", 1)
		if entry, err = loadOne(t, "", uncommented); err != nil || entry.Program == "" {
			t.Errorf("the %q example with its program line uncommented loaded as %q (%v), want the path", backend, entry.Program, err)
		}
	}
}

// The config root's page is what an agent reads first, so it says when an entry
// needs a program of its own.
func TestTheAgentsPageTeachesTheProgram(t *testing.T) {
	if want := `program = "/absolute/path"`; !strings.Contains(string(agentsPage), want) {
		t.Errorf("%s never mentions %q", agentsFile, want)
	}
}

// builds is a choice between two builds of one server: the host's own, which its
// option leaves unnamed, and one the option names.
const builds = `[[choice]]
name = "build"
  [[choice.option]]
  name = "host"
  [[choice.option]]
  name = "pr"
  program = "/src/llama.cpp-pr/build/bin/llama-server"
`

// A picked option's program is the launch's; an option that names none leaves the
// entry's, or no program at all, in place.
func TestAPickedOptionNamesTheProgram(t *testing.T) {
	const own, picked = "/src/llama.cpp/build/bin/llama-server", "/src/llama.cpp-pr/build/bin/llama-server"
	for _, test := range []struct{ name, lines, option, want string }{
		{"over the backend's own", builds, "pr", picked},
		{"over the entry's", "program = \"" + own + "\"\n" + builds, "pr", picked},
		{"an option without one keeps the backend's own", builds, "host", ""},
		{"an option without one keeps the entry's", "program = \"" + own + "\"\n" + builds, "host", own},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry, err := loadOne(t, "", entryWith(test.lines))
			if err != nil {
				t.Fatalf("the entry was refused: %v", err)
			}
			launch, err := Resolve(entry, Selection{"build": test.option})
			if err != nil {
				t.Fatalf("resolving: %v", err)
			}
			if launch.Program != test.want {
				t.Errorf("the launch names the program %q, want %q", launch.Program, test.want)
			}
		})
	}
}

// Options of two choices are picked at once and a launch runs one program, so the
// two may not both name one, whatever the paths. Options of one choice may.
func TestTwoChoicesMayNotBothNameAProgram(t *testing.T) {
	second := func(path string) string {
		return "[[choice]]\nname = \"speed\"\n  [[choice.option]]\n  name = \"plain\"\n  [[choice.option]]\n  name = \"fork\"\n  program = \"" + path + "\"\n"
	}
	for _, path := range []string{"/src/fork/llama-server", "/src/llama.cpp-pr/build/bin/llama-server"} {
		_, err := loadOne(t, "", entryWith(builds+second(path)))
		var refused *KeyError
		if !errors.As(err, &refused) || refused.Key != "choice.option.program" {
			t.Fatalf("two choices naming programs loaded with %v, want choice.option.program refused", err)
		}
		for _, want := range []string{`option "pr" of choice "build"`, `option "fork" of choice "speed"`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal is %q, want it to name %s", err, want)
			}
		}
	}

	third := "  [[choice.option]]\n  name = \"fork\"\n  program = \"/src/fork/llama-server\"\n"
	if _, err := loadOne(t, "", entryWith(builds+third)); err != nil {
		t.Errorf("two options of one choice naming programs were refused: %v", err)
	}
}

// An option's program follows the entry's rules at load.
func TestAnOptionsProgramMustBeAnAbsolutePath(t *testing.T) {
	for _, value := range []string{`"llama-server"`, `"~/llama-server"`, `""`, `7`} {
		_, err := loadOne(t, "", entryWith("[[choice]]\nname = \"build\"\n  [[choice.option]]\n  name = \"pr\"\n  program = "+value+"\n"))
		var refused *KeyError
		if !errors.As(err, &refused) || refused.Key != "choice.option.program" {
			t.Errorf("an option with program = %s loaded with %v, want choice.option.program refused", value, err)
		}
	}
}

// Uncommenting an example's axis does not switch its program on: the path there is
// an example, and an entry must not come to name a file nobody has. The line under
// it is a valid one once it is uncommented too.
func TestTheExampleAxisKeepsItsProgramCommentedOut(t *testing.T) {
	for _, backend := range Backends() {
		axis := uncommentAxis(ExampleEntry(backend))
		entry, err := loadOne(t, "", axis)
		if err != nil || entry.Choices[0].Options[0].Program != "" {
			t.Errorf("the %q example's axis loaded as %+v (%v), want an option naming no program", backend, entry.Choices, err)
		}
		entry, err = loadOne(t, "", strings.Replace(axis, "\n  # program = ", "\n  program = ", 1))
		if err != nil || entry.Choices[0].Options[0].Program == "" {
			t.Errorf("the %q example with its option's program uncommented loaded as %+v (%v), want the path", backend, entry.Choices, err)
		}
	}
}
