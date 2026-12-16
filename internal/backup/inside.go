package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// errThroughLink refuses a path under a repository folder that passes through a
// link. The backup is plain files under their real names (docs/specs/BACKUP.md,
// Principles), so a link in it is something cria did not write — and following
// one would let a read, a write or a delete leave the repository folder.
var errThroughLink = errors.New("it is reached through a link, which a backup never holds")

// underRepo is the path rel names inside the repository folder dir, once every
// element of it that exists has been looked at without following links: each
// one above the last must be a real directory, and the last, when it exists,
// must not be a link. rel is slash-separated and plain (plainPath), as every
// location a manifest is allowed to state is.
func underRepo(dir, rel string) (string, error) {
	if !plainPath(rel) {
		return "", fmt.Errorf("%q is not a plain relative path", rel)
	}
	parts := splitPath(rel)
	path := dir
	for i, part := range parts {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return filepath.Join(dir, filepath.FromSlash(rel)), nil
		case err != nil:
			return "", err
		case info.Mode()&fs.ModeSymlink != 0:
			return "", errThroughLink
		case i < len(parts)-1 && !info.IsDir():
			return "", fmt.Errorf("%s is not a directory", filepath.Join(parts[:i+1]...))
		}
	}
	return path, nil
}

// splitPath is a plain relative path's elements.
func splitPath(rel string) []string { return strings.Split(rel, "/") }
