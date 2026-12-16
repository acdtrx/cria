package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"cria/internal/format"
	"cria/internal/hubcache"
)

// Backing one target up (docs/specs/BACKUP.md, Backup): a complete unit of the
// cache, at the revision the cache holds it current in, into its repository's
// folder. Per file: a verified copy of the same content already there gets a
// record and no copy; anything else is copied into partial/, read back,
// compared, moved into files/ and recorded as verified. Nothing is deleted.

// roomToSpare is what a backup leaves free on the folder's volume (settled
// 2026-12-16, user; the script's reserve).
const roomToSpare = 1 << 30

// blobName is how the cache names a blob in a repository's own blobs/: the
// SHA-256 the Hub published for a large file, the git object id of a small one.
var blobName = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

// step is what one file of the unit needs.
type step struct {
	file hubcache.File
	ref  string // the SHA-256 the cache names the file by, when it has one
	blob string // the name of its blob in the repository's blobs/, when it has one
	skip bool   // this very file is already kept and verified
}

// backupTarget backs one target up.
func (st *jobState) backupTarget(t *Target) error {
	cache, err := st.runner.ReadCache(st.job.CacheRoot)
	if err != nil {
		return fmt.Errorf("cannot read the hub cache: %w", err)
	}
	repo := findRepo(cache, t.Repo, t.Type)
	if repo == nil {
		return errors.New("the cache no longer holds it")
	}
	current, found := repo.Current(t.Label)
	switch {
	case !found:
		return errors.New("the cache no longer holds it")
	case !current.Whole:
		return errors.New(notWhole(current))
	}
	revision, files := current.Revision, current.Files

	name := filepath.Base(repo.Dir)
	dir := filepath.Join(st.job.Dir, name)
	if err := st.guard(); err != nil {
		return err
	}
	m, err := manifestForWrite(dir, name)
	if err != nil {
		return err
	}

	// What the room is needed for: the bytes still to copy. A file whose content
	// is kept already — in the folder, or by a file before it in this target —
	// copies nothing, and a copy being continued only what the copier will not
	// keep of it.
	steps := make([]step, 0, len(files))
	var need int64
	planned := map[string]bool{}
	for _, file := range files {
		s := step{file: file}
		s.ref, s.blob = cacheNames(repo, file)
		held := false
		if at := m.find(revision, file.Name); at >= 0 && st.holds(dir, m.records[at], file.Bytes, s.ref) {
			s.skip, held = true, true
		} else if s.ref != "" {
			held = planned[s.ref] || st.twinOf(dir, m, s.ref, file.Bytes) >= 0
		}
		if !held {
			need += file.Bytes - st.continued(dir, revision, file)
		}
		if s.ref != "" {
			planned[s.ref] = true
		}
		steps = append(steps, s)
	}

	free, err := st.runner.Disk.Free(st.job.Dir)
	if err != nil {
		return fmt.Errorf("cannot tell what is free on the backup folder: %w", err)
	}
	if need > 0 && free-need < roomToSpare {
		return fmt.Errorf("the backup folder has %s free; this needs %s with %s to spare", format.Bytes(free), format.Bytes(need), format.Bytes(roomToSpare))
	}

	changed := false
	for _, s := range steps {
		if s.skip {
			st.advance(s.file.Bytes)
			continue
		}
		// The twin is looked up as the step runs, not taken from the plan: the
		// steps before it change the records — an upsert moves them — and a file
		// copied earlier in this very target is a twin too. What it finds must
		// still count as a copy at this moment, or the record would point at
		// something that is not this file's content.
		twin := -1
		if s.ref != "" {
			twin = st.twinOf(dir, m, s.ref, s.file.Bytes)
		}
		if twin >= 0 {
			kept := m.records[twin]
			m.upsert(newRecord(revision, s.file.Name, s.file.Bytes, s.ref, kept.location, s.blob, kept.verified))
			st.advance(s.file.Bytes)
		} else if err := st.copyFile(dir, m, revision, s); err != nil {
			return err
		}
		changed = true
		if err := saveManifest(dir, m, st.now(), st.guard); err != nil {
			return err
		}
	}

	if refs, err := cacheRefs(repo.Dir); err != nil {
		return err
	} else if len(refs) > 0 && !sameRefs(refs, m.refs) {
		m.refs, changed = refs, true
	}
	// A backup that found everything already kept writes nothing, a script's
	// manifest included: rewriting it as format 2 would take the repository from
	// the script for no change (docs/specs/BACKUP.md, Layout).
	if changed {
		return saveManifest(dir, m, st.now(), st.guard)
	}
	return nil
}

// copyFile copies one file into partial/, reads it back, and only when it
// matches gives it its place in files/ and its verified record.
func (st *jobState) copyFile(dir string, m *manifest, revision string, s step) error {
	rel := s.file.Name
	partialRel := partialDir + "/" + revision + "/" + rel
	finalRel := filesDir + "/" + revision + "/" + rel
	if err := ensureDir(dir, path.Dir(partialRel), st.guard); err != nil {
		return err
	}
	partial, err := underRepo(dir, partialRel)
	if err != nil {
		return err
	}

	st.setFile(rel, PhaseCopying)
	base := st.job.Done
	err = copier{
		src: s.file.Blob, dst: partial, size: s.file.Bytes, chunk: st.runner.chunkSize(), back: st.runner.rewindBytes(),
		guard:    st.guard,
		progress: func(done int64) { st.progress(base + done) },
		paced:    st.runner.paced,
		resumed:  st.runner.resumed,
		ctx:      st.ctx,
		openSrc:  st.runner.openSource,
	}.run()
	if err != nil {
		return err
	}
	if st.runner.afterCopy != nil {
		st.runner.afterCopy(partial)
	}

	st.setFile(rel, PhaseChecking)
	got, err := readBack(st.ctx, partial)
	if err != nil {
		return err
	}
	want, local := s.ref, ""
	if want == "" {
		// A small file the cache names by its git object id: its own bytes are
		// the only reference there is.
		if local, err = hashFile(st.ctx, st.runner.openSource, s.file.Blob); err != nil {
			return err
		}
		want = local
	}
	if got != want {
		if local == "" {
			if local, err = hashFile(st.ctx, st.runner.openSource, s.file.Blob); err != nil {
				return err
			}
		}
		if err := st.guard(); err != nil {
			return err
		}
		if err := os.Remove(partial); err != nil {
			return fmt.Errorf("the copy of %s does not match, and cannot be removed: %w", rel, err)
		}
		switch {
		case local == got:
			return fmt.Errorf("%s does not match its own SHA-256 name: the cached file is damaged, and a backup of it would be too", rel)
		case local == want:
			return fmt.Errorf("the copy of %s read back different from the cache; it was removed — back it up again", rel)
		}
		return fmt.Errorf("%s does not match its own SHA-256 name, and its copy differs from it too: the cached file is damaged", rel)
	}

	if err := st.makeWay(dir, m, finalRel, revision, rel); err != nil {
		return err
	}
	if err := ensureDir(dir, path.Dir(finalRel), st.guard); err != nil {
		return err
	}
	final, err := underRepo(dir, finalRel)
	if err != nil {
		return err
	}
	if err := st.guard(); err != nil {
		return err
	}
	if err := os.Rename(partial, final); err != nil {
		return fmt.Errorf("cannot move the copy of %s into files/: %w", rel, err)
	}
	pruneEmpty(dir, path.Dir(partialRel), partialDir, st.guard)
	m.upsert(newRecord(revision, rel, s.file.Bytes, got, finalRel, s.blob, st.now()))
	return nil
}

// makeWay clears the place a verified copy is about to take in files/. A file
// already there that another record counts on is the only copy of that record's
// content and is never replaced; one nothing counts on stops being counted, in
// the manifest first, before it is replaced.
func (st *jobState) makeWay(dir string, m *manifest, finalRel, revision, rel string) error {
	final, err := underRepo(dir, finalRel)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(final); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var only []string
	touched := false
	for i := range m.records {
		r := &m.records[i]
		if r.location != finalRel {
			continue
		}
		if !(r.rev == revision && r.path == rel) && st.holds(dir, *r, r.size, "") {
			only = append(only, r.rev[:min(8, len(r.rev))]+"/"+r.path)
			continue
		}
		if !r.verified.IsZero() {
			r.setVerified(time.Time{})
			touched = true
		}
	}
	if len(only) > 0 {
		return fmt.Errorf("its place in files/ holds the only copy of %s; it is not replaced", strings.Join(only, ", "))
	}
	if touched {
		return saveManifest(dir, m, st.now(), st.guard)
	}
	return nil
}

// holds says whether a record is a verified copy the folder still has: well
// formed, not damaged, verified, its file there at the recorded size — the
// size wanted, and the hash wanted when one is given.
func (st *jobState) holds(dir string, r record, size int64, sum string) bool {
	if r.malformed != "" || r.damaged || r.verified.IsZero() || r.size != size || (sum != "" && r.sha256 != sum) {
		return false
	}
	at, err := underRepo(dir, r.location)
	if err != nil {
		return false
	}
	info, err := os.Lstat(at)
	return err == nil && info.Mode().IsRegular() && info.Size() == r.size
}

// continued is how much of an unfinished copy of the file the copier will keep.
func (st *jobState) continued(dir, revision string, file hubcache.File) int64 {
	at, err := underRepo(dir, partialDir+"/"+revision+"/"+file.Name)
	if err != nil {
		return 0
	}
	info, err := os.Lstat(at)
	if err != nil || !info.Mode().IsRegular() || info.Size() > file.Bytes {
		return 0
	}
	return resumeFrom(info.Size(), st.runner.rewindBytes(), st.runner.chunkSize())
}

// twinOf is the record whose verified content is the file named by sum, or -1:
// content is kept once per repository (docs/specs/BACKUP.md, Layout).
func (st *jobState) twinOf(dir string, m *manifest, sum string, size int64) int {
	for i := range m.records {
		if st.holds(dir, m.records[i], size, sum) {
			return i
		}
	}
	return -1
}

// cacheNames is the reference hash and the blob name the cache gives a file:
// a blob in the repository's own blobs/ is named by its content's SHA-256 when
// the name is 64 hex digits — the hash the Hub published and the download was
// checked against — and by its git object id when it is 40.
func cacheNames(repo *hubcache.Repo, file hubcache.File) (ref, blob string) {
	if filepath.Dir(file.Blob) != filepath.Join(repo.Dir, "blobs") {
		return "", ""
	}
	name := filepath.Base(file.Blob)
	if !blobName.MatchString(name) {
		return "", ""
	}
	if sha256Hex.MatchString(name) {
		return name, name
	}
	return "", name
}

// manifestForWrite is the repository's manifest as a backup may change it. A
// manifest.json that cannot be read refuses the backup and is left untouched: it
// is the only record of what the files are (docs/specs/BACKUP.md). Its second
// copy stands in only where manifest.json is missing, as a save interrupted
// between the two leaves it.
func manifestForWrite(dir, name string) (*manifest, error) {
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return newManifest(name), nil
	case err != nil:
		return nil, err
	case !info.IsDir():
		return nil, fmt.Errorf("%s is not a repository folder", dir)
	}

	m, err := readManifestFile(filepath.Join(dir, manifestName), name)
	if err == nil {
		return m, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s cannot be read (%v); it is left as it is", manifestName, unreadable(err))
	}
	m, err = readManifestFile(filepath.Join(dir, manifestPrevName), name)
	if err == nil {
		return m, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s is missing and %s cannot be read (%v); both are left as they are", manifestName, manifestPrevName, unreadable(err))
	}
	if _, err := os.Lstat(filepath.Join(dir, filesDir)); err == nil {
		return nil, fmt.Errorf("the folder holds %s/ and no %s; no new manifest is started over those files", filesDir, manifestName)
	}
	return newManifest(name), nil
}

// cacheRefs is the text of every ref the cached repository holds, by name.
func cacheRefs(repoDir string) (map[string]string, error) {
	root := filepath.Join(repoDir, "refs")
	refs := map[string]string{}
	err := filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && at == root {
				return filepath.SkipDir
			}
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(at)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, at)
		if err != nil {
			return err
		}
		refs[filepath.ToSlash(rel)] = string(data)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("cannot read the cached repository's refs: %w", err)
	}
	return refs, nil
}

func sameRefs(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for name, text := range a {
		if b[name] != text {
			return false
		}
	}
	return true
}

// pruneEmpty removes the empty folders a finished copy leaves under top — a
// copy moved out of partial/, a file deleted from files/ — from rel up to top
// itself, which stays. guard runs before each removal, as before every write.
func pruneEmpty(dir, rel, top string, guard func() error) {
	for rel != top && strings.HasPrefix(rel, top+"/") {
		at, err := underRepo(dir, rel)
		if err != nil || guard() != nil || os.Remove(at) != nil {
			return
		}
		rel = path.Dir(rel)
	}
}

// findRepo is a cached repository by its id and namespace.
func findRepo(cache *hubcache.Cache, id string, repoType hubcache.RepoType) *hubcache.Repo {
	for i := range cache.Repos {
		if cache.Repos[i].ID == id && cache.Repos[i].Type == repoType {
			return &cache.Repos[i]
		}
	}
	return nil
}
