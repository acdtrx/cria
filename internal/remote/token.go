package remote

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// stateDir is the listener's own folder under the state root, tokenFile the
	// token in it, and outputFile what it writes when the host's service
	// manager keeps it running (docs/specs/REMOTE.md, The token; Keeping it
	// running).
	stateDir   = "remote"
	tokenFile  = "token"
	outputFile = "remote.log"

	// tokenBytes is how much randomness a token holds; it is spelled in hex.
	tokenBytes = 32
)

// tokenText is a token as cria spells one, and the only thing its file may hold.
var tokenText = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Token is this host's token and where it is kept.
type Token struct {
	Text    string
	Path    string
	Created bool // this call generated it
}

// OutputPath is where a listener that no terminal is attached to writes.
func OutputPath(root string) string { return filepath.Join(root, stateDir, outputFile) }

// ReadToken reads the host's token from under the state root, generating one
// when there is none.
//
// A file that holds anything else is refused and left alone. Writing another
// over it would lock out a coordinator holding whatever was there, over what may
// be one stray edit.
func ReadToken(root string) (Token, error) {
	path := filepath.Join(root, stateDir, tokenFile)
	text, err := readTokenFile(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return Token{Text: text, Path: path}, err
	}
	if err := createToken(path); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return Token{}, fmt.Errorf("cannot create the token file %s: %w", path, err)
		}
		// Another cria generated one between the read and the write, and that is
		// the host's token.
		text, err := readTokenFile(path)
		return Token{Text: text, Path: path}, err
	}
	text, err = readTokenFile(path)
	return Token{Text: text, Path: path, Created: true}, err
}

// readTokenFile reads one token file. What a refused one holds is never quoted:
// it may be a token with something added.
func readTokenFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err != nil {
		return "", fmt.Errorf("cannot read the token file: %w; delete it, and cria generates another", err)
	}
	text := strings.TrimSuffix(string(data), "\n")
	if !tokenText.MatchString(text) {
		return "", fmt.Errorf("%s does not hold a token; delete it, and cria generates another", path)
	}
	return text, nil
}

// createToken writes a new token to a path nothing holds yet. It lands whole and
// only where there is none: a half-written token would refuse every start of the
// listener, and one written over another would lock out whoever holds that one.
func createToken(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	secret := make([]byte, tokenBytes)
	rand.Read(secret)

	// os.CreateTemp makes its file readable by its owner alone, which is the mode
	// the token is kept at.
	staged, err := os.CreateTemp(dir, "."+tokenFile+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(staged.Name())
	_, err = staged.WriteString(hex.EncodeToString(secret) + "\n")
	if closed := staged.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	// A link, not a rename: it fails where the path already holds a token.
	return os.Link(staged.Name(), path)
}
