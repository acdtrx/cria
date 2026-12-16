package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"cria/internal/format"
	"cria/internal/hubcache"
)

// Deletion on the backup side (docs/specs/BACKUP.md, Delete). It is short work —
// a manifest rewritten, files unlinked — so it runs in the process that asks for
// it, off its UI thread, never as a job. Two steps, as the cache's delete has: a
// plan says what would go before anything is touched, and the execute reads the
// manifest again, refuses when what it would remove is no longer what was
// confirmed, and carries the plan out in the one order that leaves no record
// pointing at a missing file, wherever it is interrupted: the records first,
// then the files no remaining record points at.

// DeleteKind is which of the deletable units a delete takes.
type DeleteKind int

const (
	DeleteCurrent DeleteKind = iota // an item's current copy
	DeleteOlder                     // one older copy of an item
	DeleteRepo                      // the repository whole
)

// DeleteTarget names what a delete takes.
type DeleteTarget struct {
	Repo     string
	Type     hubcache.RepoType
	Kind     DeleteKind
	Label    string // the item, for a copy; empty where the repository is the unit
	Revision string // the copy's revision, for a copy
}

// String names the target the way a confirmation and an outcome do.
func (t DeleteTarget) String() string {
	ref := Target{Repo: t.Repo, Type: t.Type, Label: t.Label}.Ref()
	switch t.Kind {
	case DeleteCurrent:
		return "the backup's copy of " + ref + " at " + format.ShortRevision(t.Revision)
	case DeleteOlder:
		return "the backup's older copy of " + ref + " at " + format.ShortRevision(t.Revision)
	}
	return "the backup of " + Target{Repo: t.Repo, Type: t.Type}.Ref()
}

// DeletePlan is one delete, described before anything is touched.
type DeletePlan struct {
	Target    DeleteTarget
	Dir       string // the backup folder
	CacheRoot string // the hub cache the folder is checked against
	RepoDir   string // the repository folder the delete stays inside

	Records []string // the records it removes, each as revision/path
	Files   []string // the files no remaining record points at, relative to RepoDir
	Bytes   int64    // what the delete returns to the folder's disk

	// Whole says no record remains: the repository's folder goes, with what is
	// left under files/ and partial/ and both copies of the manifest.
	Whole bool
	// Stays is what the folder holds that cria does not recognise: it is never
	// removed, and the folder stays with it.
	Stays []string
	// Only names each copy the delete takes that the cache does not hold whole
	// at its revision: once deleted, there is no copy of it anywhere.
	Only []string
}

// ChangedError refuses a delete whose plan no longer matches the folder: the
// manifest changed between the confirmation and the execute.
type ChangedError struct{ Target DeleteTarget }

func (e *ChangedError) Error() string {
	return e.Target.String() + " changed since the confirmation; nothing was deleted"
}

// errDeleting refuses a second delete while one is running on this host.
var errDeleting = errors.New("another delete from the backup is running on this host; try again when it ends")

// deleteLock serialises deletes on one host. A delete holds it exclusive while
// it holds the job's lock shared: a job cannot start, a status reader still
// reads no job running.
const deleteLock = "delete.lock"

// PlanDelete describes deleting target from the backup folder dir. It refuses
// while a job works on the repository, as the execute will; it reads the share,
// so it runs off a UI thread. It walks the cache at cacheRoot itself, as a job
// does, to say whether a copy is the only one: a caller's last walk may be from
// before a delete in the cache, and would call that copy safe to delete.
func (j *Jobs) PlanDelete(ctx context.Context, dir, cacheRoot string, target DeleteTarget) (*DeletePlan, error) {
	status, err := readStatus(j.Root)
	if err != nil && status.Running {
		return nil, fmt.Errorf("a backup job is running and its record cannot be read (%w); a delete from the backup waits for it to end", err)
	}
	if err := status.DeleteRefusal(target.Repo, target.Type); err != nil {
		return nil, err
	}
	if err := Check(ctx, dir, cacheRoot, j.Disk); err != nil {
		return nil, err
	}
	repoDir := filepath.Join(dir, repoDirName(target.Repo, target.Type))
	m, err := manifestForDelete(repoDir, repoDirName(target.Repo, target.Type))
	if err != nil {
		return nil, err
	}
	plan, err := planDelete(repoDir, m, target)
	if err != nil {
		return nil, err
	}
	walk := j.ReadCache
	if walk == nil {
		walk = hubcache.Read
	}
	cache, err := walk(cacheRoot)
	if err != nil {
		return nil, fmt.Errorf("cannot walk the hub cache to tell whether this is the only copy, so nothing is offered for deletion: %w", err)
	}
	plan.Dir, plan.CacheRoot = dir, cacheRoot
	plan.Only = onlyCopies(repoDir, m, target, cache)
	return plan, nil
}

// DeleteRefusal is the refusal a running job gives a delete from the backup:
// one that works on the repository, in the spec's words, and any other because
// the delete takes the job's lock while it writes, so a job cannot start
// mid-delete. It reads the status it is asked of, local state, so a key asks it
// as it is pressed and again at the confirmation.
func (s Status) DeleteRefusal(id string, repoType hubcache.RepoType) error {
	switch {
	case !s.Running:
		return nil
	case s.Job != nil && s.Job.WorksOn(id, repoType):
		return fmt.Errorf("%s: the running backup job works on it (%s); wait for it, or stop it", id, s.Describe())
	}
	return fmt.Errorf("a backup job is running (%s); a delete from the backup waits for it to end", s.Describe())
}

// manifestForDelete is the repository's manifest as a delete reads it: the one
// a backup would write over (manifestForWrite), and refused when the folder is
// not there — there is nothing to delete — or holds no manifest.
func manifestForDelete(repoDir, name string) (*manifest, error) {
	info, err := os.Lstat(repoDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("the backup holds no %s", name)
	case err != nil:
		return nil, err
	case !info.IsDir():
		return nil, fmt.Errorf("%s is not a repository folder", repoDir)
	}
	m, err := manifestForWrite(repoDir, name)
	if err != nil {
		return nil, fmt.Errorf("its manifest cannot be read, so nothing is deleted: %w", err)
	}
	if len(m.records) == 0 && m.raw["files"] == nil {
		// manifestForWrite starts a new manifest for a folder with neither copy
		// and no files/: nothing a delete may act on.
		return nil, fmt.Errorf("%s holds no manifest; nothing is deleted", repoDir)
	}
	return m, nil
}

// planDelete is the plan for one target over one reading of the manifest: which
// records go, and which files no remaining record — in any revision, counting or
// not — still points at.
func planDelete(repoDir string, m *manifest, target DeleteTarget) (*DeletePlan, error) {
	records, err := checkRecords(repoDir, m.records)
	if err != nil {
		return nil, err
	}
	taken, err := takenRecords(repoDir, m, records, target)
	if err != nil {
		return nil, err
	}

	plan := &DeletePlan{Target: target, RepoDir: repoDir}
	var remaining []record
	for at, r := range m.records {
		if taken[at] {
			plan.Records = append(plan.Records, r.rev+"/"+r.path)
			continue
		}
		remaining = append(remaining, r)
	}
	plan.Whole = len(plan.Records) == len(m.records)

	claimed, err := claimsOf(repoDir, remaining)
	if err != nil {
		return nil, err
	}
	files := map[string]bool{}
	for at, r := range m.records {
		if taken[at] && r.claims != "" && !claimed.names(repoDir, r.claims) {
			files[r.claims] = true
		}
	}
	for file := range files {
		plan.Files = append(plan.Files, file)
	}
	sort.Strings(plan.Files)

	if plan.Whole {
		bytes, err := diskBytes(repoDir)
		if err != nil {
			return nil, err
		}
		plan.Bytes = bytes
		plan.Stays, err = unrecognised(repoDir)
		if err != nil {
			return nil, err
		}
		return plan, nil
	}
	for _, file := range plan.Files {
		at, err := underRepo(repoDir, file)
		if err != nil {
			continue
		}
		if info, err := os.Lstat(at); err == nil && info.Mode().IsRegular() {
			plan.Bytes += info.Size()
		}
	}
	return plan, nil
}

// claims is what the remaining records point at: by name, by name with case
// folded, and by the files themselves. Two names are one file wherever the
// folder's disk says so — a share that folds case, or Unicode form, or a hard
// link — and a file any remaining record reaches by any of its names stays.
// A remaining record whose file cria cannot look at — a link on its way, a
// folder it may not read — might reach a planned file under another name, so it
// refuses the delete, naming the record: keeping the file would leave a delete
// that reads as done and is not, removing it might lose the record's only copy.
type claims struct {
	exact  map[string]bool
	folded map[string]bool
	files  []fs.FileInfo
}

func claimsOf(repoDir string, remaining []record) (claims, error) {
	c := claims{exact: map[string]bool{}, folded: map[string]bool{}}
	for _, r := range remaining {
		location := r.claims
		if location == "" || c.exact[location] {
			continue
		}
		c.exact[location], c.folded[strings.ToLower(location)] = true, true
		at, err := underRepo(repoDir, location)
		var info fs.FileInfo
		if err == nil {
			info, err = os.Lstat(at)
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return claims{}, fmt.Errorf("the record of %s at %s, which stays, names %s, and cria cannot look at it (%v), so it cannot tell whether that is a file this delete would remove; nothing is deleted",
				r.path, format.ShortRevision(r.rev), location, err)
		case info.Mode().IsRegular():
			c.files = append(c.files, info)
		}
	}
	return c, nil
}

// names says whether location is a file a remaining record points at, under
// whichever name.
func (c claims) names(repoDir, location string) bool {
	if c.exact[location] || c.folded[strings.ToLower(location)] {
		return true
	}
	at, err := underRepo(repoDir, location)
	if err != nil {
		return false
	}
	info, err := os.Lstat(at)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(c.files, func(claimed fs.FileInfo) bool { return os.SameFile(claimed, info) })
}

// takenRecords is which of the manifest's records the target takes, by their
// place in its files list: the item's records at the copy's revision, or every
// record for the repository whole. A copy that is no longer the kind the target
// names — the current copy moved on, the older copy gone — refuses.
func takenRecords(repoDir string, m *manifest, records []keptRecord, target DeleteTarget) (map[int]bool, error) {
	taken := map[int]bool{}
	if target.Kind == DeleteRepo {
		for at := range m.records {
			taken[at] = true
		}
		return taken, nil
	}

	units, kind := items(repoDir, m.main(), records)
	var unit *Item
	for i := range units {
		if units[i].Label == target.Label {
			unit = &units[i]
		}
	}
	ref := Target{Repo: target.Repo, Type: target.Type, Label: target.Label}.Ref()
	switch {
	case unit == nil:
		return nil, fmt.Errorf("the backup holds no %s", ref)
	case target.Kind == DeleteCurrent && unit.Current.Revision != target.Revision:
		return nil, fmt.Errorf("the backup's current copy of %s is at %s, not %s", ref, format.ShortRevision(unit.Current.Revision), format.ShortRevision(target.Revision))
	case target.Kind == DeleteOlder && !slices.ContainsFunc(unit.Older, func(c Copy) bool { return c.Revision == target.Revision }):
		return nil, fmt.Errorf("the backup holds no older copy of %s at %s", ref, format.ShortRevision(target.Revision))
	}
	for _, r := range records {
		if r.rev != target.Revision {
			continue
		}
		if kind == hubcache.KindGGUF {
			if label, ok := hubcache.GGUFItem(r.Path); !ok || label != target.Label {
				continue
			}
		}
		taken[r.at] = true
	}
	return taken, nil
}

// unrecognised is what the repository folder holds besides the manifest, its
// second copy, files/ and partial/ — and the manifest's temporary name, which a
// save interrupted half-way leaves.
func unrecognised(repoDir string) ([]string, error) {
	entries, err := os.ReadDir(repoDir)
	if err != nil {
		return nil, fmt.Errorf("cannot list %s: %w", repoDir, err)
	}
	var stays []string
	for _, entry := range entries {
		switch entry.Name() {
		case manifestName, manifestPrevName, manifestTemp:
			if entry.Type().IsRegular() {
				continue
			}
		case filesDir, partialDir:
			if entry.IsDir() {
				continue
			}
		}
		stays = append(stays, entry.Name())
	}
	return stays, nil
}

// onlyCopies names each copy the target takes that the cache does not hold
// whole at its revision, by the cache's own rule for a unit (hubcache Current).
func onlyCopies(repoDir string, m *manifest, target DeleteTarget, cache *hubcache.Cache) []string {
	records, err := checkRecords(repoDir, m.records)
	if err != nil {
		return nil
	}
	units, _ := items(repoDir, m.main(), records)
	var cached *hubcache.Repo
	if cache != nil {
		cached = findRepo(cache, target.Repo, target.Type)
	}
	var only []string
	for _, unit := range units {
		if target.Kind != DeleteRepo && unit.Label != target.Label {
			continue
		}
		for _, held := range unit.Copies() {
			if target.Kind != DeleteRepo && held.Revision != target.Revision {
				continue
			}
			if cached != nil {
				if current, found := cached.Current(unit.Label); found && current.Whole && current.Revision == held.Revision {
					continue
				}
			}
			ref := Target{Repo: target.Repo, Type: target.Type, Label: unit.Label}.Ref()
			only = append(only, ref+" at "+format.ShortRevision(held.Revision))
		}
	}
	return only
}

// Deleted is what a delete did.
type Deleted struct {
	Reclaimed int64    // the bytes of every file it removed, measured as it removed them
	Stays     []string // what it left in the repository's folder, and why
}

// Delete carries out a confirmed plan. It takes the job's lock for as long as
// it writes, so no job starts mid-delete, and refuses while one runs. It reads
// the manifest again and refuses, removing nothing, when what it would remove is
// no longer what the plan says. The records go first — the manifest saved,
// both copies — and only then the files no remaining record points at: an
// interruption at any step leaves no record pointing at a missing file.
func (j *Jobs) Delete(ctx context.Context, plan *DeletePlan) (Deleted, error) {
	var done Deleted
	release, err := j.lockForDelete(plan.Target)
	if err != nil {
		return done, err
	}
	defer release()

	if err := Check(ctx, plan.Dir, plan.CacheRoot, j.Disk); err != nil {
		return done, err
	}
	volume, err := j.Disk.Volume(plan.Dir)
	if err != nil {
		return done, err
	}
	guard := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if now, err := j.Disk.Volume(plan.Dir); err != nil || now != volume {
			return errVolumeChanged
		}
		return nil
	}
	step := func(name string) error {
		if j.interrupt != nil {
			return j.interrupt(name)
		}
		return nil
	}

	name := repoDirName(plan.Target.Repo, plan.Target.Type)
	if plan.RepoDir != filepath.Join(plan.Dir, name) {
		return done, fmt.Errorf("the plan's folder %s is not the repository's own", plan.RepoDir)
	}
	m, err := manifestForDelete(plan.RepoDir, name)
	if err != nil {
		return done, err
	}
	again, err := planDelete(plan.RepoDir, m, plan.Target)
	if err != nil {
		return done, fmt.Errorf("%s: %w", plan.Target, err)
	}
	if !slices.Equal(again.Records, plan.Records) || !slices.Equal(again.Files, plan.Files) || again.Whole != plan.Whole {
		return done, &ChangedError{Target: plan.Target}
	}

	// The records, first: a manifest without them, both copies.
	gone := map[string]bool{}
	for _, key := range plan.Records {
		gone[key] = true
	}
	kept := m.records[:0:0]
	for _, r := range m.records {
		if !gone[r.rev+"/"+r.path] {
			kept = append(kept, r)
		}
	}
	m.records = kept
	if err := saveManifest(plan.RepoDir, m, j.Now(), guard); err != nil {
		return done, err
	}
	if err := step("records"); err != nil {
		return done, err
	}

	// Then every file no remaining record points at.
	for _, file := range plan.Files {
		freed, err := removeFile(plan.RepoDir, file, guard)
		done.Reclaimed += freed
		switch {
		case errors.Is(err, errThroughLink):
			done.Stays = append(done.Stays, file+": "+errThroughLink.Error()+", so it is left")
		case err != nil:
			return done, err
		}
		pruneEmpty(plan.RepoDir, path.Dir(file), filesDir, guard)
		if err := step("file"); err != nil {
			return done, err
		}
	}
	if !plan.Whole {
		return done, nil
	}

	// The last record gone, the folder goes: what is left under files/ and
	// partial/, the manifest's copies — its second first, so a reader always
	// finds one while any is there — and the folder, unless it holds what cria
	// does not recognise.
	for _, sub := range []string{filesDir, partialDir} {
		freed, stays, err := removeTree(plan.RepoDir, sub, guard)
		done.Reclaimed += freed
		done.Stays = append(done.Stays, stays...)
		if err != nil {
			return done, err
		}
	}
	if err := step("trees"); err != nil {
		return done, err
	}
	for _, file := range []string{manifestTemp, manifestPrevName, manifestName} {
		if _, err := removeFile(plan.RepoDir, file, guard); err != nil {
			return done, err
		}
		if err := step("manifest"); err != nil {
			return done, err
		}
	}
	if err := guard(); err != nil {
		return done, err
	}
	if err := os.Remove(plan.RepoDir); err != nil {
		stays, listErr := unrecognised(plan.RepoDir)
		for _, name := range stays {
			done.Stays = append(done.Stays, name+": not something a backup writes, so it is left, and the folder with it")
		}
		if listErr != nil || len(done.Stays) == 0 {
			return done, fmt.Errorf("cannot remove %s: %w", plan.RepoDir, err)
		}
	}
	return done, nil
}

// lockForDelete takes this host's delete lock, then the job's lock shared: no
// job runs, and none can start until release. A job running refuses, in the
// words PlanDelete uses.
func (j *Jobs) lockForDelete(target DeleteTarget) (release func(), err error) {
	if err := os.MkdirAll(filepath.Join(j.Root, jobDir), 0o755); err != nil {
		return nil, err
	}
	deleting, err := os.OpenFile(jobPath(j.Root, deleteLock), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("cannot open the backup's delete lock: %w", err)
	}
	if err := syscall.Flock(int(deleting.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		deleting.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errDeleting
		}
		return nil, fmt.Errorf("cannot take the backup's delete lock: %w", err)
	}
	lock, err := os.OpenFile(jobPath(j.Root, jobLock), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		deleting.Close()
		return nil, fmt.Errorf("cannot open the backup job's lock: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		lock.Close()
		deleting.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			status, _ := readStatus(j.Root)
			status.Running = true
			return nil, status.DeleteRefusal(target.Repo, target.Type)
		}
		return nil, fmt.Errorf("cannot take the backup job's lock: %w", err)
	}
	return func() {
		lock.Close()
		deleting.Close()
	}, nil
}

// deleting says whether a delete holds this host's delete lock.
func deleting(root string) bool {
	lock, err := os.Open(jobPath(root, deleteLock))
	if err != nil {
		return false
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	return false
}

// removeFile removes one regular file of the repository folder, never through
// a link and never once the folder has left its volume, and says what it freed.
// A file already gone frees nothing and is no error; anything that is not a
// regular file is left.
func removeFile(repoDir, rel string, guard func() error) (int64, error) {
	if err := guard(); err != nil {
		return 0, err
	}
	at, err := underRepo(repoDir, rel)
	if err != nil {
		return 0, fmt.Errorf("%s is not removed: %w", rel, err)
	}
	// underRepo refuses a link as the last element too; what is left here is a
	// path whose every element is real.
	info, err := os.Lstat(at)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return 0, nil
	case err != nil:
		return 0, err
	case !info.Mode().IsRegular():
		return 0, nil
	}
	if err := os.Remove(at); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("cannot remove %s: %w", rel, err)
	}
	return info.Size(), nil
}

// removeTree removes every regular file under one of the repository folder's
// own subfolders, then the folders that leaves empty, deepest first. Anything
// else found there — a link above all — is left, and named.
func removeTree(repoDir, sub string, guard func() error) (int64, []string, error) {
	root := filepath.Join(repoDir, sub)
	if info, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return 0, nil, nil
	} else if err != nil {
		return 0, nil, err
	} else if !info.IsDir() {
		return 0, []string{sub + ": not a folder, so it is left"}, nil
	}

	var freed int64
	var stays, dirs []string
	err := filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(repoDir, at)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case entry.IsDir():
			dirs = append(dirs, rel)
		case entry.Type().IsRegular():
			bytes, err := removeFile(repoDir, rel, guard)
			freed += bytes
			return err
		default:
			stays = append(stays, rel+": not a file a backup writes, so it is left")
		}
		return nil
	})
	if err != nil {
		return freed, stays, err
	}
	sort.Slice(dirs, func(a, b int) bool { return strings.Count(dirs[a], "/") > strings.Count(dirs[b], "/") })
	for _, rel := range dirs {
		if err := guard(); err != nil {
			return freed, stays, err
		}
		if at, err := underRepo(repoDir, rel); err == nil {
			_ = os.Remove(at)
		}
	}
	return freed, stays, nil
}
