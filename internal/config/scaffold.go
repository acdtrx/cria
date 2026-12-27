package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	// dirPerm and filePerm are the modes the scaffold creates with — a config tree
	// is the user's own, readable by them, written by nobody else.
	dirPerm  = 0o755
	filePerm = 0o644
)

// Scaffold creates the parts of the config tree that are missing: the root and the
// models/ directory. It touches nothing that already exists — the files in the tree
// belong to whoever wrote them (docs/specs/CONFIG.md) — so running it on every
// invocation costs one stat and changes nothing after the first. It creates no
// files: those are written from `cria docs`, by hand or by an agent.
func Scaffold(root string) error {
	entries := filepath.Join(root, entriesDir)
	if err := os.MkdirAll(entries, dirPerm); err != nil {
		return fmt.Errorf("cannot create the config tree at %s: %w", entries, err)
	}
	return nil
}

// CreateEntry writes a new models/<id>.toml holding the commented example for
// backend — the very string `cria docs` prints, so what `cria new` hands someone
// and what the docs teach cannot diverge. It returns the file's path whether or
// not it managed to create it, because every refusal is about that path.
//
// It is create-only: an id whose file already exists comes back as fs.ErrExist,
// refused entry files included. cria does not rewrite files in the tree
// (docs/specs/CONFIG.md) — a file that is already there is someone's work, and
// `cria edit` is what opens it.
//
// A missing models/ directory comes back as fs.ErrNotExist naming the directory:
// Scaffold creates it on every invocation, so its absence is something to report,
// not to paper over.
func CreateEntry(root, id string, backend Backend) (string, error) {
	dir := filepath.Join(root, entriesDir)
	path := filepath.Join(dir, id+tomlExt)

	err := createExclusive(path, []byte(ExampleEntry(backend)))
	if errors.Is(err, fs.ErrNotExist) {
		return path, fmt.Errorf("the entries directory %s does not exist: %w", dir, err)
	}
	return path, err
}

// createExclusive writes content to a file it creates itself. O_EXCL makes "does
// it exist" and "create it" one step, so two cria processes starting at once
// cannot have one overwrite the other's file. The open error travels unwrapped, so
// the caller can read it with errors.Is.
func createExclusive(path string, content []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
	if err != nil {
		return err
	}
	if _, err := file.Write(content); err != nil {
		file.Close()
		return fmt.Errorf("cannot write %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("cannot write %s: %w", path, err)
	}
	return nil
}
