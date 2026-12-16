package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// The manifest's write side. cria writes format 2 (docs/specs/BACKUP.md,
// Layout): the fields it uses are set, and every field it does not use stays
// exactly as it was found — a format-1 record's store, links and refs lines, the
// script's trees and modes tables — so a rewrite loses nothing. That is why a
// record and a manifest are encoded from the raw fields they were read with,
// with only the fields cria sets laid over them.

// put sets one field of a record as it will be written.
func (r *record) put(field string, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("backup: a manifest field of type %T cannot be encoded: %v", value, err))
	}
	if r.raw == nil {
		r.raw = map[string]json.RawMessage{}
	}
	r.raw[field] = data
}

// setVerified records when a record's copy was read back and compared; the zero
// time takes the verification away, which is what a file about to be replaced
// is owed before it is.
func (r *record) setVerified(at time.Time) {
	r.verified = at
	if at.IsZero() {
		r.put("verified", nil)
		return
	}
	r.put("verified", at.UTC().Format(time.RFC3339))
}

// newRecord is a record cria writes: one file of one revision, its content at
// location, with the blob name the cache gave it when it had one.
func newRecord(rev, path string, size int64, sum, location, blob string, verified time.Time) record {
	r := record{rev: rev, path: path, size: size, sha256: sum, location: location, claims: location, blob: blob}
	r.put("rev", rev)
	r.put("path", path)
	r.put("size", size)
	r.put("sha256", sum)
	r.put("nas_rel", location)
	if blob != "" {
		r.put("blob", blob)
	}
	r.setVerified(verified)
	return r
}

// newManifest is the record of a repository folder nothing has been kept in yet.
func newManifest(name string) *manifest {
	m := &manifest{format: criaFormat, refs: map[string]string{}, raw: map[string]json.RawMessage{}}
	m.raw["repo"], _ = json.Marshal(name)
	return m
}

// find is the index of the record for one revision and path, or -1.
func (m *manifest) find(rev, path string) int {
	for i := range m.records {
		if m.records[i].rev == rev && m.records[i].path == path {
			return i
		}
	}
	return -1
}

// upsert puts a record in place of the one for the same revision and path, or
// appends it. Appending is what both writers do with a new record, so a later
// record is a newer one (item, which breaks verification ties by it).
func (m *manifest) upsert(r record) {
	if at := m.find(r.rev, r.path); at >= 0 {
		m.records = append(m.records[:at], m.records[at+1:]...)
	}
	m.records = append(m.records, r)
}

// encode is the manifest as cria writes it: format 2, its refs and records as
// they stand, every other field as it was found.
func (m *manifest) encode(now time.Time) ([]byte, error) {
	doc := make(map[string]json.RawMessage, len(m.raw)+4)
	for field, value := range m.raw {
		doc[field] = value
	}
	set := func(field string, value any) error {
		data, err := json.Marshal(value)
		doc[field] = data
		return err
	}
	files := make([]map[string]json.RawMessage, len(m.records))
	for i := range m.records {
		files[i] = m.records[i].raw
	}
	for _, err := range []error{
		set("format", criaFormat),
		set("refs", m.refs),
		set("files", files),
		set("updated", now.UTC().Format(time.RFC3339)),
	} {
		if err != nil {
			return nil, err
		}
	}
	return json.MarshalIndent(doc, "", " ")
}

// manifestTemp is where a manifest is written before it takes its name: a save
// interrupted half-way leaves the last whole manifest in place.
const manifestTemp = manifestName + ".tmp-cria"

// saveManifest writes the manifest, then its second copy. Each is written
// whole under a temporary name, flushed to the share and renamed over the old
// one, so neither is ever a half-written file. guard runs before every write and
// stops the save when the folder is no longer the one the job started on.
func saveManifest(dir string, m *manifest, now time.Time, guard func() error) error {
	data, err := m.encode(now)
	if err != nil {
		return fmt.Errorf("cannot encode the manifest: %w", err)
	}
	for _, name := range []string{manifestName, manifestPrevName} {
		if err := writeWhole(dir, name, data, guard); err != nil {
			return err
		}
	}
	m.format = criaFormat
	return nil
}

// writeWhole writes one file of the repository folder under a temporary name,
// flushes it, and renames it into place.
func writeWhole(dir, name string, data []byte, guard func() error) error {
	if err := guard(); err != nil {
		return err
	}
	if err := ensureDir(dir, "", guard); err != nil {
		return err
	}
	temp, err := underRepo(dir, manifestTemp)
	if err != nil {
		return err
	}
	final, err := underRepo(dir, name)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|noFollow, 0o644)
	if err != nil {
		return fmt.Errorf("cannot write %s: %w", name, err)
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return fmt.Errorf("cannot write %s: %w", name, err)
	}
	if err := flush(file); err != nil {
		file.Close()
		return fmt.Errorf("cannot flush %s to the backup folder: %w", name, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("cannot write %s: %w", name, err)
	}
	if err := guard(); err != nil {
		return err
	}
	if err := os.Rename(temp, final); err != nil {
		return fmt.Errorf("cannot put %s in place: %w", name, err)
	}
	return nil
}

// ensureDir makes the folder rel names under the repository folder dir, and dir
// itself, one element at a time and never through a link: what exists is
// checked by underRepo, and what does not is created as a plain directory.
func ensureDir(dir, rel string, guard func() error) error {
	if err := guard(); err != nil {
		return err
	}
	if err := mkdirOne(dir); err != nil {
		return err
	}
	if rel == "" {
		return nil
	}
	path := dir
	for _, part := range splitPath(rel) {
		path = filepath.Join(path, part)
		if err := mkdirOne(path); err != nil {
			return err
		}
	}
	_, err := underRepo(dir, rel)
	return err
}

// mkdirOne makes one directory, accepting a real directory already there and
// refusing anything else, a link above all.
func mkdirOne(path string) error {
	err := os.Mkdir(path, 0o755)
	if err == nil || !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	switch {
	case err != nil:
		return err
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s: %w", path, errThroughLink)
	case !info.IsDir():
		return fmt.Errorf("%s is in the way: it is not a directory", path)
	}
	return nil
}
