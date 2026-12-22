package remote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The first read of a host with no token generates one its owner alone may read,
// and every later read answers with the same one.
func TestReadTokenGeneratesOneAndKeepsIt(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cria")

	first, err := ReadToken(root)
	if err != nil {
		t.Fatalf("reading the token of a fresh host: %v", err)
	}
	if !tokenText.MatchString(first.Text) || !first.Created {
		t.Fatalf("a fresh host's token is %d characters, created=%v; want 64 hex digits, created now", len(first.Text), first.Created)
	}
	if want := filepath.Join(root, "remote", "token"); first.Path != want {
		t.Errorf("the token is at %s, want %s", first.Path, want)
	}
	info, err := os.Stat(first.Path)
	if err != nil {
		t.Fatalf("looking at the token file: %v", err)
	}
	if info.Mode() != 0o600 {
		t.Errorf("the token file's mode is %v, want 0600", info.Mode())
	}
	files, err := os.ReadDir(filepath.Dir(first.Path))
	if err != nil || len(files) != 1 {
		t.Errorf("generating the token left %d files (%v), want the token alone", len(files), err)
	}

	second, err := ReadToken(root)
	if err != nil {
		t.Fatalf("reading the token again: %v", err)
	}
	if second.Text != first.Text || second.Created {
		t.Errorf("the second read answered another token, or created one (created=%v)", second.Created)
	}

	if other, err := ReadToken(t.TempDir()); err != nil || other.Text == first.Text {
		t.Errorf("another host has the same token (%v), want one of its own", err)
	}
}

// A file that does not hold a token refuses, naming itself and its fix, is left
// as it was, and is not quoted: it may be a token with something added.
func TestReadTokenRefusesAFileThatIsNotOne(t *testing.T) {
	token := strings.Repeat("ab", 32)
	for name, content := range map[string]string{
		"empty":               "",
		"too short":           "abc123",
		"not hex":             strings.Repeat("zz", 32),
		"upper case":          strings.ToUpper(token),
		"a second line":       token + "\n" + token + "\n",
		"a space after it":    token + " \n",
		"a comment before it": "# token\n" + token + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "remote", "token")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}

			_, err := ReadToken(root)

			if err == nil {
				t.Fatal("the file was taken for a token")
			}
			if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "delete it") {
				t.Errorf("the refusal is %q, want it to name %s and say to delete it", err, path)
			}
			if strings.Contains(err.Error(), token) {
				t.Errorf("the refusal quotes what the file holds: %q", err)
			}
			if kept, readErr := os.ReadFile(path); readErr != nil || string(kept) != content {
				t.Errorf("the refused file now holds %q (%v), want it untouched", kept, readErr)
			}
		})
	}
}

// A token written between the look and the write is the host's token: two crias
// started together agree on one.
func TestCreateTokenNeverReplacesOne(t *testing.T) {
	root := t.TempDir()
	first, err := ReadToken(root)
	if err != nil {
		t.Fatal(err)
	}

	if err := createToken(first.Path); err == nil {
		t.Error("a second token was written over the first")
	}
	if again, err := ReadToken(root); err != nil || again.Text != first.Text {
		t.Errorf("the token changed (%v), want the first one kept", err)
	}
}
