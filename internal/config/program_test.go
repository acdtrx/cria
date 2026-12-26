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
// the line, and the line is a valid one when they do.
func TestTheExampleProgramIsCommentedOut(t *testing.T) {
	declared := entrySchema.lookup("program")
	if declared == nil {
		t.Fatal("the entry schema declares no program")
	}
	for _, backend := range Backends() {
		example := ExampleEntry(backend)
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
