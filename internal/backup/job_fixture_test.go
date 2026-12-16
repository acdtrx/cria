package backup

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cria/internal/hubcache"
)

// The job's fixtures: a real hub cache on disk beside the backup folder — the
// per-repository layout llama-server writes, blobs named by their SHA-256,
// snapshots of relative links, refs/main — walked by the real cache walk, and a
// job run in this process through the same Start and Run the detached one
// takes. Only the disk is a seam: the cache root is one volume, the folder
// another.

// cachedRepo is one repository of the cache under construction.
type cachedRepo struct {
	t   *testing.T
	dir string
}

// cached starts a repository in the cache beside the folder.
func (f *folderTree) cached(name string) *cachedRepo {
	f.t.Helper()
	dir := filepath.Join(f.Cache, name)
	mkdir(f.t, dir)
	return &cachedRepo{t: f.t, dir: dir}
}

// file puts one file into a revision: its bytes in blobs/ under their SHA-256,
// the way the Hub names a large file, and a relative link in the snapshot. It
// returns the bytes.
func (r *cachedRepo) file(rev, path string, size int) []byte {
	r.t.Helper()
	data := content(rev[:4]+path, size)
	r.blob(rev, path, sha(data), data)
	return data
}

// same puts the very bytes another revision holds into this one: one blob, two
// names, as the cache keeps content once.
func (r *cachedRepo) same(rev, path string, data []byte) {
	r.t.Helper()
	r.blob(rev, path, sha(data), data)
}

// small puts a file the Hub keeps in git rather than LFS: its blob is named by
// a 40-digit git object id, not by its SHA-256.
func (r *cachedRepo) small(rev, path string, data []byte) {
	r.t.Helper()
	sum := sha1.Sum(data)
	r.blob(rev, path, hex.EncodeToString(sum[:]), data)
}

// damaged puts a file whose bytes do not match the SHA-256 it is named by: what
// a disk error or an interrupted write leaves behind.
func (r *cachedRepo) damaged(rev, path string, size int) []byte {
	r.t.Helper()
	data := content(rev[:4]+path, size)
	r.blob(rev, path, sha(append([]byte("what it should have been"), data...)), data)
	return data
}

// blob writes bytes under a blob name and links a snapshot path to them.
func (r *cachedRepo) blob(rev, path, name string, data []byte) {
	r.t.Helper()
	blob := filepath.Join(r.dir, "blobs", name)
	write(r.t, blob, data)
	link := filepath.Join(r.dir, "snapshots", rev, filepath.FromSlash(path))
	mkdir(r.t, filepath.Dir(link))
	target, err := filepath.Rel(filepath.Dir(link), blob)
	if err != nil {
		r.t.Fatal(err)
	}
	_ = os.Remove(link)
	if err := os.Symlink(target, link); err != nil {
		r.t.Fatal(err)
	}
}

// main points refs/main at a revision.
func (r *cachedRepo) main(rev string) *cachedRepo {
	r.t.Helper()
	write(r.t, filepath.Join(r.dir, "refs", "main"), []byte(rev))
	return r
}

// jobWorld is a state root, the folder beside the cache, and a runner over
// them whose disk the test can turn.
type jobWorld struct {
	*folderTree
	t      *testing.T
	Root   string
	free   atomic.Int64
	volume atomic.Uint64 // the folder's volume as the disk reports it now
	runner *Runner
}

func newJobWorld(t *testing.T) *jobWorld {
	t.Helper()
	w := &jobWorld{folderTree: newFolderTree(t), t: t, Root: t.TempDir()}
	w.free.Store(7 << 40)
	w.volume.Store(2)
	w.runner = &Runner{
		Root:      w.Root,
		Disk:      w.disk(),
		ReadCache: hubcache.Read,
		Now:       time.Now,
		chunk:     1024,
	}
	return w
}

// disk is the folder tree's seam, with the folder's volume and the free space
// the test sets.
func (w *jobWorld) disk() Disk {
	return Disk{
		Volume: func(path string) (uint64, error) {
			if within(w.Cache, path) {
				return 1, nil
			}
			return w.volume.Load(), nil
		},
		Free: func(string) (int64, error) { return w.free.Load(), nil },
	}
}

// jobs is the request side over the world, its job run in this process: Spawn
// runs the job to its end before Start returns.
func (w *jobWorld) jobs() *Jobs {
	return &Jobs{
		Root: w.Root, Disk: w.disk(), Now: time.Now,
		Spawn: func(lock, _ *os.File) (int, error) {
			if err := w.runner.Run(context.Background(), lock); err != nil {
				w.t.Errorf("the job did not run: %v", err)
			}
			return os.Getpid(), nil
		},
	}
}

// targets resolves refs against the cache as it is now.
func (w *jobWorld) targets(refs ...string) []Target {
	w.t.Helper()
	cache, err := hubcache.Read(w.Cache)
	if err != nil {
		w.t.Fatalf("reading the cache: %v", err)
	}
	targets, err := ResolveBackup(cache, refs)
	if err != nil {
		w.t.Fatalf("resolving %q: %v", refs, err)
	}
	return targets
}

// backup runs one backup job of the given refs to its end and returns its
// record.
func (w *jobWorld) backup(refs ...string) *Job {
	w.t.Helper()
	return w.run(w.targets(refs...))
}

// run runs one backup job of the given targets to its end.
func (w *jobWorld) run(targets []Target) *Job {
	w.t.Helper()
	return w.runOp(OpBackup, targets)
}

// restoreTargets resolves restore refs against the folder and the cache as
// they are now, with no server running.
func (w *jobWorld) restoreTargets(refs ...string) []Target {
	w.t.Helper()
	cache, err := hubcache.Read(w.Cache)
	if err != nil {
		w.t.Fatalf("reading the cache: %v", err)
	}
	targets, err := ResolveRestore(readFolder(w.t, w.folderTree), cache, nil, refs)
	if err != nil {
		w.t.Fatalf("resolving %q: %v", refs, err)
	}
	return targets
}

// restore runs one restore job of the given refs to its end.
func (w *jobWorld) restore(refs ...string) *Job {
	w.t.Helper()
	return w.runOp(OpRestore, w.restoreTargets(refs...))
}

// runOp runs one job of the given targets to its end and returns its record.
func (w *jobWorld) runOp(op Op, targets []Target) *Job {
	w.t.Helper()
	if _, err := w.jobs().Start(context.Background(), Request{Op: op, Dir: w.Dir, CacheRoot: w.Cache, Targets: targets}); err != nil {
		w.t.Fatalf("starting the %s: %v", op, err)
	}
	status, err := ReadStatus(w.Root)
	if err != nil || status.Job == nil {
		w.t.Fatalf("reading the job's record: %v", err)
	}
	if status.Running {
		w.t.Fatal("the job still holds the lock after it ended")
	}
	return status.Job
}

// manifestOf reads a repository folder's manifest.json as plain JSON.
func manifestOf(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		t.Fatalf("reading the manifest: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("the manifest is not JSON: %v", err)
	}
	return doc
}

// filesUnder is every regular file under a folder, by its slash path relative
// to it, with its bytes' SHA-256.
func filesUnder(t *testing.T, dir string) map[string]string {
	t.Helper()
	found := map[string]string{}
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(dir, path)
		found[filepath.ToSlash(rel)] = sha(data)
		return nil
	})
	return found
}

// outcomes is each target's outcome and reason, for a failure message.
func outcomes(job *Job) string {
	var lines []string
	for _, t := range job.Targets {
		lines = append(lines, t.Ref()+": "+string(t.Outcome)+" "+t.Reason)
	}
	return strings.Join(lines, "\n")
}
