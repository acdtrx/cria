package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"cria/internal/hubcache"
)

// The manifest's two formats (docs/specs/BACKUP.md, Layout). Format 1 is what
// chunky-model-nas.py writes; format 2 is cria's: the same records, the fields
// that describe huggingface_hub's shared blob store optional, the blob name a
// field of its own. Both are read here by the same fields — the ones the two
// share — and every other field is kept as it was found, so a rewrite can carry
// it over untouched.
const (
	scriptFormat = 1
	criaFormat   = 2
)

// The manifest's own file names inside a repository folder: the record, and the
// second copy every save leaves beside it.
const (
	manifestName     = "manifest.json"
	manifestPrevName = manifestName + ".prev"
	filesDir         = "files"
	partialDir       = "partial"
)

// sha256Hex is how a manifest spells a SHA-256: lower-case hex, as both writers
// produce it.
var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// manifest is one repository's record, as read. raw holds the whole document so
// a rewrite keeps every field it does not use as it found it.
type manifest struct {
	format  int
	refs    map[string]string // refs/<name> → its text, as the cache held it at the backup
	records []record
	raw     map[string]json.RawMessage
}

// record is one entry of the manifest's files list. raw holds the entry as it
// was found, for the same reason the manifest's does.
type record struct {
	rev      string
	path     string
	size     int64
	sha256   string
	location string
	claims   string // where the record says its content is, malformed or not; empty when it names no plain place under files/
	blob     string
	verified time.Time

	// malformed names the field that is not what either writer puts there; a
	// record with one never counts as a copy.
	malformed string
	// damaged is the script's own warning that it copied a cache file which did
	// not match the hash it was named by: a faithful copy of bad bytes, never
	// restored (settled 2026-12-16, with the user).
	damaged bool

	raw map[string]json.RawMessage
}

// main is the revision the manifest's refs/main names, if it names one.
func (m *manifest) main() string {
	return strings.TrimSpace(m.refs["main"])
}

// parseManifest reads one manifest document for the repository folder named dir.
//
// A document is refused whole when a record cannot be placed — its revision or
// its path is not a plain relative name — because every later step joins those
// two onto a folder, and a manifest that can say "../" is not one to act on. A
// record that can be placed but carries a field of the wrong shape is kept, and
// counts as no copy.
func parseManifest(data []byte, dir string) (*manifest, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("not a JSON object: %w", err)
	}

	m := &manifest{raw: raw, refs: map[string]string{}}
	if err := json.Unmarshal(raw["format"], &m.format); err != nil || (m.format != scriptFormat && m.format != criaFormat) {
		return nil, fmt.Errorf("format %s is not one cria reads (1 or 2)", orNothing(raw["format"]))
	}
	var repo string
	if err := json.Unmarshal(raw["repo"], &repo); err != nil || repo != dir {
		return nil, fmt.Errorf("it names repository %s, not %s", orNothing(raw["repo"]), dir)
	}
	if refs, present := raw["refs"]; present && string(refs) != "null" {
		if err := json.Unmarshal(refs, &m.refs); err != nil {
			return nil, errors.New("its refs are not a table of texts")
		}
	}

	var files []map[string]json.RawMessage
	if err := json.Unmarshal(raw["files"], &files); err != nil || files == nil {
		return nil, errors.New("its files are not a list of records")
	}
	for i, fields := range files {
		r, err := parseRecord(fields)
		if err != nil {
			return nil, fmt.Errorf("record %d: %w", i+1, err)
		}
		m.records = append(m.records, r)
	}
	return m, nil
}

// parseRecord reads one record's fields.
func parseRecord(fields map[string]json.RawMessage) (record, error) {
	r := record{raw: fields}
	if err := json.Unmarshal(fields["rev"], &r.rev); err != nil || !plainName(r.rev) {
		return record{}, fmt.Errorf("its revision %s is not a plain revision name", orNothing(fields["rev"]))
	}
	if err := json.Unmarshal(fields["path"], &r.path); err != nil || !plainPath(r.path) {
		return record{}, fmt.Errorf("its path %s is not a plain relative path", orNothing(fields["path"]))
	}

	if err := json.Unmarshal(fields["size"], &r.size); err != nil || r.size < 0 {
		r.malformed = "size"
	}
	if err := json.Unmarshal(fields["sha256"], &r.sha256); err != nil || !sha256Hex.MatchString(r.sha256) {
		r.malformed = orFirst(r.malformed, "sha256")
	}

	// Where the content is: a record whose content was already in the folder
	// under another path or revision points at that file (docs/specs/BACKUP.md).
	r.location = filesDir + "/" + r.rev + "/" + r.path
	if located, present := fields["nas_rel"]; present && string(located) != "null" {
		var named string
		if err := json.Unmarshal(located, &named); err != nil || !plainPath(named) || !strings.HasPrefix(named, filesDir+"/") {
			r.malformed = orFirst(r.malformed, "nas_rel")
			r.location = ""
		} else {
			r.location = named
		}
	}

	// The blob name a restore puts the content back under: a file name in the
	// cache's blobs/, so nothing but the hex names the cache gives blobs.
	if blob, present := fields["blob"]; present && string(blob) != "null" {
		var named string
		// A 64-digit name is a SHA-256, and the content's own: one that is not
		// the record's would put the bytes back under another file's name.
		if err := json.Unmarshal(blob, &named); err != nil || !hubcache.IsBlobName(named) || (sha256Hex.MatchString(named) && named != r.sha256) {
			r.malformed = orFirst(r.malformed, "blob")
		} else {
			r.blob = named
		}
	}

	if verified, present := fields["verified"]; present && string(verified) != "null" {
		var stamp string
		at, err := time.Time{}, json.Unmarshal(verified, &stamp)
		if err == nil {
			at, err = time.Parse(time.RFC3339, stamp)
		}
		if err != nil {
			r.malformed = orFirst(r.malformed, "verified")
		}
		r.verified = at
	}

	if note, present := fields["note"]; present && string(note) != "null" && string(note) != `""` {
		r.damaged = true
	}
	// A record that is not what a writer produces points at nothing: no later
	// step may act on a location it states. What it claims is still kept, so a
	// delete never takes a file a remaining record names, however malformed.
	r.claims = r.location
	if r.malformed != "" {
		r.location = ""
	}
	return r, nil
}

// plainName is a single path element: no separator, nothing that climbs.
func plainName(name string) bool {
	return !strings.Contains(name, "/") && plainPath(name)
}

// plainPath is a relative path whose every element is a name — no empty, "."
// or ".." element, nothing absolute — so joining it onto a folder stays inside
// that folder.
func plainPath(path string) bool {
	if path == "" || strings.HasPrefix(path, "/") || strings.ContainsRune(path, 0) {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// orNothing spells a raw field for a message, an absent one as such.
func orNothing(value json.RawMessage) string {
	if len(value) == 0 {
		return "(none)"
	}
	return string(value)
}

// orFirst keeps the first reason found.
func orFirst(found, next string) string {
	if found != "" {
		return found
	}
	return next
}
