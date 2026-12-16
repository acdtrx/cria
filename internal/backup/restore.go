package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"cria/internal/format"
	"cria/internal/hubcache"
)

// Restoring one target (docs/specs/BACKUP.md, Restore): an item's current copy
// in the folder, put back into the cache in the layout llama-server itself
// writes — the content a real file in the repository's own blobs/, under the
// blob name the manifest recorded, and a relative link at
// snapshots/<revision>/<path>. Nothing goes into huggingface_hub's shared blob
// store, and nothing a restore creates leaves the repository's cache folder.
//
// This is cria's one write into the cache besides deletion. Each file lands as
// blobs/<blob>.restoring — an unfinished download to the cache walk — is read
// back from the cache's disk and compared with the record, and only then takes
// its name and gets its link.

// cacheRoomToSpare is what a restore leaves free on the cache's disk (settled
// 2026-12-16, user): that disk is usually the system's.
const cacheRoomToSpare = 20 << 30

// errThroughCacheLink refuses a restore whose way into the cache passes through
// a link: what it wrote would land outside the repository's cache folder.
var errThroughCacheLink = errors.New("a link to somewhere else is in the way; nothing is restored through it")

// ResolveRestore reads the targets a restore request names against the folder
// as last read and the cache, refusing on what the request can tell (docs/specs/
// BACKUP.md, The job): a target the folder does not hold, a copy that does not
// count — naming its files — the cache holding the item at another revision, a
// server running from the repository. A GGUF repository named without a quant
// is every item the folder holds of it, and refuses whole when one of them
// would.
func ResolveRestore(folder *Folder, cache *hubcache.Cache, served []hubcache.Served, refs []string) ([]Target, error) {
	var targets []Target
	seen := map[Target]bool{}
	for _, ref := range refs {
		repoType, id, quant := parseRef(ref)
		held, found := folder.Repo(id, repoType)
		switch {
		case !found:
			return nil, &TargetError{Ref: ref, Reason: "the backup holds no such repository"}
		case held.Err != nil:
			return nil, &TargetError{Ref: ref, Reason: "its backup cannot be read: " + held.Err.Error()}
		}
		if who := servedFrom(served, held.ID, held.Type); who != "" {
			return nil, &TargetError{Ref: ref, Reason: who}
		}
		cached := findRepo(cache, held.ID, held.Type)

		var units []*Item
		switch {
		case held.Kind == hubcache.KindGGUF && quant == "":
			if len(held.Items) == 0 {
				return nil, &TargetError{Ref: ref, Reason: "the backup holds no quant of it"}
			}
			var refused []string
			for i := range held.Items {
				if reason := restoreRefusal(&held.Items[i], cached); reason != "" {
					refused = append(refused, held.Items[i].Label+": "+reason)
				}
				units = append(units, &held.Items[i])
			}
			if len(refused) > 0 {
				return nil, &TargetError{Ref: ref, Reason: "the repository is restored whole or not at all — " + strings.Join(refused, "; ")}
			}
		case held.Kind == hubcache.KindGGUF:
			labels := make([]string, len(held.Items))
			for i := range held.Items {
				labels[i] = held.Items[i].Label
			}
			at, found := hubcache.MatchQuant(labels, quant)
			if !found {
				return nil, &TargetError{Ref: ref, Reason: "the backup holds no such quant of it; it holds " + strings.Join(labels, ", ")}
			}
			units = []*Item{&held.Items[at]}
		case quant != "":
			return nil, &TargetError{Ref: ref, Reason: "the repository is one unit, restored whole; name it without a quant"}
		default:
			whole, found := held.Item("")
			if !found {
				return nil, &TargetError{Ref: ref, Reason: "the backup holds no finished copy of it"}
			}
			units = []*Item{whole}
		}

		for _, unit := range units {
			if reason := restoreRefusal(unit, cached); reason != "" {
				return nil, &TargetError{Ref: ref, Reason: reason}
			}
			t := Target{Repo: held.ID, Type: held.Type, Label: unit.Label, Bytes: unit.Current.Bytes}
			key := Target{Repo: t.Repo, Type: t.Type, Label: t.Label}
			if !seen[key] {
				seen[key] = true
				targets = append(targets, t)
			}
		}
	}
	return targets, nil
}

// restoreRefusal is why an item's current copy cannot be restored into the
// cache as it stands, or empty.
func restoreRefusal(unit *Item, cached *hubcache.Repo) string {
	if reason := uncounted(unit.Current); reason != "" {
		return reason
	}
	if cached == nil {
		return ""
	}
	if current, found := cached.Current(unit.Label); found && current.Revision != "" && current.Revision != unit.Current.Revision {
		return fmt.Sprintf("the cache holds it at revision %s, and the backup's copy is %s: restored files would land as superseded copies no server reads; delete the cached one first to restore the backup's",
			shortRev(current.Revision), shortRev(unit.Current.Revision))
	}
	return ""
}

// uncounted names what keeps a copy from counting, or is empty when it does.
func uncounted(held Copy) string {
	var bad []string
	for _, r := range held.Records {
		if !r.Counts() {
			bad = append(bad, r.Path+" ("+r.Problem+")")
		}
	}
	switch {
	case len(bad) > 0:
		return fmt.Sprintf("its copy at %s does not count: %s", shortRev(held.Revision), strings.Join(bad, ", "))
	case !held.Complete:
		return fmt.Sprintf("its copy at %s is missing shards of a series", shortRev(held.Revision))
	}
	return ""
}

// servedFrom names the server running from a repository, or is empty: a server
// started on a missing model is fetching the very files a restore would write.
func servedFrom(served []hubcache.Served, id string, repoType hubcache.RepoType) string {
	if repoType != hubcache.RepoModel {
		return ""
	}
	for _, s := range served {
		if s.Repo == id {
			return fmt.Sprintf("%s is running from it; stop it first", s.Entry)
		}
	}
	return ""
}

func shortRev(rev string) string { return rev[:min(8, len(rev))] }

// repoDirName is the folder the cache and the backup both name a repository by.
func repoDirName(id string, repoType hubcache.RepoType) string {
	return string(repoType) + "s--" + strings.ReplaceAll(id, "/", "--")
}

// restoreStep is what one record of the copy needs.
type restoreStep struct {
	record Record
	blob   string // the blob's name in the repository's blobs/
	kept   bool   // the cache holds this file at the revision already: left as it is, not read
	linked bool   // its blob is there under its name, at its size: linked, not copied
}

// restoreTarget restores one target.
func (st *jobState) restoreTarget(t *Target) error {
	if st.runner.Served != nil {
		served, err := st.runner.Served()
		if err != nil {
			return fmt.Errorf("cannot tell which servers run: %w", err)
		}
		if who := servedFrom(served, t.Repo, t.Type); who != "" {
			return errors.New(who)
		}
	}

	name := repoDirName(t.Repo, t.Type)
	held, found := readRepo(filepath.Join(st.job.Dir, name), name, t.Type, t.Repo)
	switch {
	case !found:
		return errors.New("the backup no longer holds it")
	case held.Err != nil:
		return fmt.Errorf("its backup cannot be read: %w", held.Err)
	}
	unit, found := held.Item(t.Label)
	if !found {
		return errors.New("the backup no longer holds it")
	}
	revision := unit.Current.Revision

	cache, err := st.runner.ReadCache(st.job.CacheRoot)
	if err != nil {
		return fmt.Errorf("cannot read the hub cache: %w", err)
	}
	cached := findRepo(cache, t.Repo, t.Type)
	if reason := restoreRefusal(unit, cached); reason != "" {
		return errors.New(reason)
	}

	if err := makeCacheRoot(st.job.CacheRoot); err != nil {
		return err
	}
	repoDir := filepath.Join(st.job.CacheRoot, name)

	steps := make([]restoreStep, 0, len(unit.Current.Records))
	var need int64
	planned := map[string]bool{}
	for _, r := range unit.Current.Records {
		s := restoreStep{record: r, blob: r.Blob}
		if s.blob == "" {
			s.blob = r.SHA256
		}
		if cachedAt(cached, r.Path, revision) {
			s.kept = true
			steps = append(steps, s)
			continue
		}
		present, err := st.blobPresent(repoDir, s.blob, r.Size)
		if err != nil {
			return err
		}
		s.linked = present
		if !present && !planned[s.blob] {
			need += r.Size - st.restoringKept(repoDir, s.blob, r.Size)
		}
		planned[s.blob] = true
		steps = append(steps, s)
	}

	if need > 0 {
		free, err := st.runner.Disk.Free(st.job.CacheRoot)
		if err != nil {
			return fmt.Errorf("cannot tell what is free on the cache's disk: %w", err)
		}
		if free-need < cacheRoomToSpare {
			return fmt.Errorf("the cache's disk has %s free; this needs %s with %s to spare", format.Bytes(free), format.Bytes(need), format.Bytes(cacheRoomToSpare))
		}
	}

	for _, s := range steps {
		if s.kept {
			st.advance(s.record.Size)
			continue
		}
		// A blob an earlier step of this target put back is linked, not copied
		// again.
		if !s.linked {
			present, err := st.blobPresent(repoDir, s.blob, s.record.Size)
			if err != nil {
				return err
			}
			s.linked = present
		}
		if !s.linked {
			if err := st.restoreFile(held.Dir, repoDir, s); err != nil {
				return err
			}
		} else {
			st.advance(s.record.Size)
		}
		if err := st.linkSnapshot(repoDir, revision, s); err != nil {
			return err
		}
	}
	return st.writeMain(repoDir, revision)
}

// makeCacheRoot makes the hub cache's own folder when it is missing, and only
// that one: the folder it sits in must be there. A cache set on a disk that is
// not mounted leaves its path missing further up, and building that path would
// put the restore on the system disk instead (docs/specs/BACKUP.md, The folder,
// for the same reason on the backup's side).
func makeCacheRoot(root string) error {
	info, err := os.Stat(root)
	switch {
	case err == nil && info.IsDir():
		return nil
	case err == nil:
		return fmt.Errorf("the hub cache %s is not a folder", root)
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("cannot look at the hub cache %s: %w", root, err)
	}
	parent := filepath.Dir(root)
	if info, err := os.Stat(parent); err != nil || !info.IsDir() {
		return fmt.Errorf("the cache's folder %s is not there; mount the disk it is on, or create the folder, and restore again — nothing was restored", parent)
	}
	if err := os.Mkdir(root, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("cannot create the hub cache %s: %w", root, err)
	}
	return nil
}

// ensureCacheDir is ensureDir inside the repository's cache folder, refusing a
// link on the way in the cache side's words.
func ensureCacheDir(repoDir, rel string, guard func() error) error {
	err := ensureDir(repoDir, rel, guard)
	if errors.Is(err, errThroughLink) {
		return fmt.Errorf("%s: %w", filepath.Join(repoDir, filepath.FromSlash(rel)), errThroughCacheLink)
	}
	return err
}

// cachedAt says whether the cache holds a file under that name at that
// revision: one a restore leaves as it is.
func cachedAt(cached *hubcache.Repo, name, revision string) bool {
	if cached == nil {
		return false
	}
	for _, files := range [][]hubcache.File{cached.Files, cached.Superseded} {
		for _, file := range files {
			if file.Name == name && slices.Contains(file.Revisions, revision) {
				return true
			}
		}
	}
	return false
}

// cacheEntry looks at one path inside the repository's cache folder without
// following links: every element above the last must be a real directory, and
// the last is returned as it is — nil when it does not exist.
func cacheEntry(repoDir, rel string) (string, fs.FileInfo, error) {
	at := repoDir
	parts := splitPath(rel)
	for i, part := range parts {
		at = filepath.Join(at, part)
		info, err := os.Lstat(at)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return filepath.Join(repoDir, filepath.FromSlash(rel)), nil, nil
		case err != nil:
			return "", nil, err
		case i == len(parts)-1:
			return at, info, nil
		case info.Mode()&fs.ModeSymlink != 0:
			return "", nil, fmt.Errorf("%s: %w", at, errThroughCacheLink)
		case !info.IsDir():
			return "", nil, fmt.Errorf("%s is in the way: it is not a directory", at)
		}
	}
	return at, nil, nil
}

// blobPresent says whether the blob is in the repository's blobs/ under its
// name at the record's size: a regular file, or a link that resolves inside the
// cache (the shared store's). A link that leads out of the cache refuses.
func (st *jobState) blobPresent(repoDir, blob string, size int64) (bool, error) {
	if info, err := os.Lstat(repoDir); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return false, fmt.Errorf("%s: %w", repoDir, errThroughCacheLink)
	}
	at, info, err := cacheEntry(repoDir, "blobs/"+blob)
	switch {
	case err != nil:
		return false, err
	case info == nil:
		return false, nil
	case info.Mode().IsRegular():
		return info.Size() == size, nil
	case info.Mode()&fs.ModeSymlink == 0:
		return false, fmt.Errorf("%s is in the way: it is not a file", at)
	}
	target, err := filepath.EvalSymlinks(at)
	if err != nil {
		return false, fmt.Errorf("%s is a link to nothing: %w", at, errThroughCacheLink)
	}
	root, err := filepath.EvalSymlinks(st.job.CacheRoot)
	if err != nil {
		return false, err
	}
	resolved, err := os.Stat(target)
	if err != nil || !insideDir(root, target) || !resolved.Mode().IsRegular() || resolved.Size() != size {
		return false, fmt.Errorf("%s: %w", at, errThroughCacheLink)
	}
	return true, nil
}

// insideDir says whether path is dir or under it.
func insideDir(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// restoringKept is how much of an unfinished restore of the blob the copier
// will keep.
func (st *jobState) restoringKept(repoDir, blob string, size int64) int64 {
	_, info, err := cacheEntry(repoDir, "blobs/"+blob+hubcache.RestoringSuffix)
	if err != nil || info == nil || !info.Mode().IsRegular() || info.Size() > size {
		return 0
	}
	return resumeFrom(info.Size(), st.runner.rewindBytes(), st.runner.chunkSize())
}

// restoreFile copies one file's content from the folder into blobs/ as an
// unfinished copy, reads it back from the cache's disk, and only when it
// matches the record gives it its blob name.
func (st *jobState) restoreFile(heldDir, repoDir string, s restoreStep) error {
	r := s.record
	source, err := underRepo(heldDir, r.Location)
	if err != nil {
		return fmt.Errorf("the backup's copy of %s: %w", r.Path, err)
	}
	if err := ensureCacheDir(repoDir, "blobs", st.guard); err != nil {
		return err
	}
	restoring, info, err := cacheEntry(repoDir, "blobs/"+s.blob+hubcache.RestoringSuffix)
	switch {
	case err != nil:
		return err
	case info != nil && !info.Mode().IsRegular():
		return fmt.Errorf("%s: %w", restoring, errThroughCacheLink)
	}

	st.setFile(r.Path, PhaseCopying)
	base := st.job.Done
	err = copier{
		src: source, dst: restoring, size: r.Size, chunk: st.runner.chunkSize(), back: st.runner.rewindBytes(),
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
		st.runner.afterCopy(restoring)
	}

	st.setFile(r.Path, PhaseChecking)
	got, err := readBack(st.ctx, restoring)
	if err != nil {
		return err
	}
	if got != r.SHA256 {
		kept, err := hashFile(st.ctx, st.runner.openSource, source)
		if err != nil {
			return err
		}
		if err := os.Remove(restoring); err != nil {
			return fmt.Errorf("the restored copy of %s does not match, and cannot be removed: %w", r.Path, err)
		}
		if kept != r.SHA256 {
			return fmt.Errorf("the backup's copy of %s does not match its record: it is damaged, and nothing of it was restored", r.Path)
		}
		return fmt.Errorf("the restored copy of %s read back different from the backup; it was removed — restore it again", r.Path)
	}

	final, info, err := cacheEntry(repoDir, "blobs/"+s.blob)
	switch {
	case err != nil:
		return err
	case info != nil && !info.Mode().IsRegular():
		return fmt.Errorf("%s: %w", final, errThroughCacheLink)
	}
	if err := os.Rename(restoring, final); err != nil {
		return fmt.Errorf("cannot give the restored copy of %s its name: %w", r.Path, err)
	}
	return st.syncDir(filepath.Dir(final))
}

// linkSnapshot puts the relative link at snapshots/<revision>/<path> that
// names the blob, replacing a link there that leads nowhere.
func (st *jobState) linkSnapshot(repoDir, revision string, s restoreStep) error {
	rel := "snapshots/" + revision + "/" + s.record.Path
	if err := ensureCacheDir(repoDir, path.Dir(rel), st.guard); err != nil {
		return err
	}
	link, info, err := cacheEntry(repoDir, rel)
	switch {
	case err != nil:
		return err
	case info != nil && info.Mode()&fs.ModeSymlink == 0:
		return fmt.Errorf("%s is in the way: it is not a link", link)
	case info != nil:
		if err := os.Remove(link); err != nil {
			return fmt.Errorf("cannot replace the link at %s: %w", link, err)
		}
	}
	target, err := filepath.Rel(filepath.Dir(link), filepath.Join(repoDir, "blobs", s.blob))
	if err != nil {
		return err
	}
	if err := os.Symlink(target, link); err != nil {
		return fmt.Errorf("cannot link %s: %w", s.record.Path, err)
	}
	return st.syncDir(filepath.Dir(link))
}

// writeMain writes refs/main naming the restored revision when the repository
// has none; one already there is the cache's, and stays.
func (st *jobState) writeMain(repoDir, revision string) error {
	ref, info, err := cacheEntry(repoDir, "refs/main")
	switch {
	case err != nil:
		return err
	case info != nil:
		return nil
	}
	if err := ensureCacheDir(repoDir, "refs", st.guard); err != nil {
		return err
	}
	temp := ref + ".tmp-cria"
	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|noFollow, 0o644)
	if err != nil {
		return fmt.Errorf("cannot write refs/main: %w", err)
	}
	if _, err := file.Write([]byte(revision)); err != nil {
		file.Close()
		return fmt.Errorf("cannot write refs/main: %w", err)
	}
	if err := flush(file); err != nil {
		file.Close()
		return fmt.Errorf("cannot flush refs/main: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("cannot write refs/main: %w", err)
	}
	if err := os.Rename(temp, ref); err != nil {
		return fmt.Errorf("cannot write refs/main: %w", err)
	}
	if st.runner.synced != nil {
		st.runner.synced(ref)
	}
	return st.syncDir(filepath.Dir(ref))
}

// syncDir flushes a directory's entries — the name a rename gave, the link
// just made — so a crash after the restore says it is done cannot take them
// back.
func (st *jobState) syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("cannot flush %s: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) {
		return fmt.Errorf("cannot flush %s: %w", dir, err)
	}
	if st.runner.synced != nil {
		st.runner.synced(dir)
	}
	return nil
}
