// Package backup owns the backup folder: a second place for model files, on
// another disk than the hub cache — a NAS share above all — that a server never
// reads (docs/specs/BACKUP.md). It answers what the folder holds, and how that
// compares with what the cache holds.
//
// The folder is somebody else's disk on the other end of a network. Every read
// here is a read of that share, so it happens when it is asked for and never on
// a timer the caller did not choose; whoever draws a screen from it runs it off
// that screen's thread (docs/specs/BACKUP.md, The folder).
//
// Nothing in the read path writes: a read leaves the folder exactly as it found
// it, an unreadable manifest included — it is the only record of what the files
// are.
package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"cria/internal/hubcache"
)

// Folder is one read of the backup folder.
type Folder struct {
	Dir   string // the folder backup_dir names
	Repos []Repo // ordered by id, then by Hub namespace
	Bytes int64  // what the repository folders occupy on disk: finished copies and copies in progress
	Free  int64  // what is free on the folder's volume
}

// Repo is one repository folder: models--org--name and its dataset and space
// siblings, named the way the cache names them.
type Repo struct {
	Dir  string            // the repository folder
	ID   string            // org/name, the way the Hub spells it
	Type hubcache.RepoType // which Hub namespace it came from
	Kind hubcache.Kind     // what cria can do with it, by the cache's own rule

	// Err is why the repository could not be read: neither manifest.json nor
	// manifest.json.prev answered, or something inside the folder could not be
	// listed or looked at. Nothing else about it is known, and nothing is done to
	// it — the manifest is the only record of what the files are.
	Err error
	// FromPrev says manifest.json could not be read and its second copy was.
	FromPrev bool

	// Items are the units the cache view selects, read off the manifest's paths
	// by the cache's own naming rules: one per quant of a GGUF repository, and
	// otherwise one, with an empty label, standing for the repository whole.
	Items []Item
	Bytes int64 // what the folder occupies under files/ and partial/
}

// Item is one unit as the backup holds it: the copy a restore would bring back,
// and the copies of it older revisions left.
type Item struct {
	Label   string // the quant, as the cache spells it; empty where the repository is the unit
	Current Copy   // the copy the spec's rule picks: refs/main's revision when it holds the item, else the most recently verified
	Older   []Copy // every other revision that holds the item, most recently verified first
}

// Copy is one revision of an item.
type Copy struct {
	Revision string
	Records  []Record // ordered by path
	Bytes    int64    // the item's files at this revision, each finished file once

	// Verified is when the least recently verified of its records was checked;
	// zero when any of them never was.
	Verified time.Time
	// Complete says every record counts as a copy and every shard series it
	// declares is whole: the only state a copy is restored from or offered as a
	// reason a cached file is safe to delete (docs/specs/BACKUP.md).
	Complete bool
}

// Record is one file the manifest keeps.
type Record struct {
	Path     string    // the file's path inside the repository
	Size     int64     // the size the manifest records
	SHA256   string    // the content's SHA-256, as the manifest records it
	Location string    // where its content is, relative to the repository folder: under files/; empty on a record that is not one a writer produces
	Blob     string    // the name the content's blob had in the cache's blobs/, when the manifest records one
	Verified time.Time // when the copy was last read back and compared; zero when never

	// Problem is why the record does not count as a copy; empty when it does
	// (docs/specs/BACKUP.md: its file is there, at the recorded size, and it is
	// verified).
	Problem string
}

// Counts reports whether the record is a copy cria would restore from.
func (r Record) Counts() bool { return r.Problem == "" }

// Disk is what the folder check and the free-space figure ask the operating
// system. It is a seam: a test cannot mount a second volume, so it says which
// paths are on which volume (docs/features/model-backup.md).
type Disk struct {
	Volume func(path string) (uint64, error) // the device a path lives on
	Free   func(path string) (int64, error)  // the bytes free on a path's volume
}

// SystemDisk is the host's own answer to both.
func SystemDisk() Disk { return Disk{Volume: volumeOf, Free: freeBytes} }

// Reason is why a folder is not usable, in the words the spec reports it in.
type Reason int

const (
	NotMounted  Reason = iota // missing, or not a directory: what an unmounted share's mount point is not
	OnCacheDisk               // on the volume the hub cache is on: an unmounted share's mount point left behind on the system disk
)

// UnusableError refuses a folder that cannot be the backup: nothing is read
// from it or written to it (docs/specs/BACKUP.md, The folder).
type UnusableError struct {
	Dir    string
	Reason Reason
	Detail string // what was found there
	Cache  string // the cache root it shares a volume with, for OnCacheDisk
}

func (e *UnusableError) Error() string {
	if e.Reason == OnCacheDisk {
		return fmt.Sprintf("the backup folder %s is on the cache's own disk (%s), so it is not a mounted share", e.Dir, e.Cache)
	}
	return fmt.Sprintf("the backup folder %s is not mounted: %s", e.Dir, e.Detail)
}

// Remedy is what clears the refusal.
func (e *UnusableError) Remedy() string {
	if e.Reason == OnCacheDisk {
		return "mount the share at it, or point backup_dir in config.toml at a folder on another disk"
	}
	return "mount the share, or point backup_dir in config.toml at a folder that exists"
}

// Check says whether dir can be the backup folder: it exists, it is a
// directory, and it is on another volume than the hub cache at cacheRoot. An
// unmounted share leaves its mount point behind as a plain folder on the system
// disk, and the volume is what tells the two apart (docs/specs/BACKUP.md).
func Check(ctx context.Context, dir, cacheRoot string, disk Disk) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return &UnusableError{Dir: dir, Reason: NotMounted, Detail: "it does not exist"}
	case err != nil:
		return &UnusableError{Dir: dir, Reason: NotMounted, Detail: err.Error()}
	case !info.IsDir():
		return &UnusableError{Dir: dir, Reason: NotMounted, Detail: "it is not a directory"}
	}

	folder, err := disk.Volume(dir)
	if err != nil {
		return &UnusableError{Dir: dir, Reason: NotMounted, Detail: err.Error()}
	}
	// A cache nothing has been downloaded into yet may not exist; what it will
	// be written onto is the nearest folder above it that does.
	cache, err := disk.Volume(existingAncestor(cacheRoot))
	if err != nil {
		return fmt.Errorf("cannot tell which disk the hub cache %s is on: %w", cacheRoot, err)
	}
	if folder == cache {
		return &UnusableError{Dir: dir, Reason: OnCacheDisk, Cache: cacheRoot}
	}
	return nil
}

// existingAncestor is path, or the nearest directory above it that exists.
func existingAncestor(path string) string {
	for {
		if _, err := os.Stat(path); err == nil {
			return path
		}
		parent := filepath.Dir(path)
		if parent == path {
			return path
		}
		path = parent
	}
}

// Read reads the backup folder at dir, after checking it is usable against the
// cache at cacheRoot. An unusable folder is an *UnusableError and nothing of it
// is read. A repository whose manifest cannot be read is listed with the reason
// and the others still are: one bad folder costs only itself.
func Read(ctx context.Context, dir, cacheRoot string, disk Disk) (*Folder, error) {
	if err := Check(ctx, dir, cacheRoot, disk); err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot read the backup folder %s: %w", dir, err)
	}
	folder := &Folder{Dir: dir}
	for _, entry := range entries {
		// A share that answers slowly is read one repository at a time, and a
		// caller that stopped waiting stops the read between two of them.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() {
			continue
		}
		repoType, id, ok := hubcache.ParseRepoDir(entry.Name())
		if !ok {
			continue
		}
		repo, kept := readRepo(filepath.Join(dir, entry.Name()), entry.Name(), repoType, id)
		if !kept {
			continue
		}
		folder.Repos = append(folder.Repos, repo)
		folder.Bytes += repo.Bytes
	}
	sort.Slice(folder.Repos, func(i, j int) bool {
		if folder.Repos[i].ID != folder.Repos[j].ID {
			return folder.Repos[i].ID < folder.Repos[j].ID
		}
		return folder.Repos[i].Type < folder.Repos[j].Type
	})

	free, err := disk.Free(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot tell what is free on the backup folder %s: %w", dir, err)
	}
	folder.Free = free
	return folder, nil
}

// ReadRepo reads one repository's folder, after the same check Read makes: what
// the cache view's delete confirmation asks for as it opens, since a claim read
// hours ago is not one to delete on (docs/specs/CACHE.md). A folder that holds no
// backup of it is nil.
func ReadRepo(ctx context.Context, dir, cacheRoot string, disk Disk, id string, repoType hubcache.RepoType) (*Repo, error) {
	if err := Check(ctx, dir, cacheRoot, disk); err != nil {
		return nil, err
	}
	name := repoDirName(id, repoType)
	repo, kept := readRepo(filepath.Join(dir, name), name, repoType, id)
	if !kept {
		return nil, nil
	}
	return &repo, nil
}

// Repo finds a repository by its Hub id and namespace. The match is exact, as
// the cache's is: the folder is named after the id the cache named it by.
func (f *Folder) Repo(id string, repoType hubcache.RepoType) (*Repo, bool) {
	for i := range f.Repos {
		if f.Repos[i].ID == id && f.Repos[i].Type == repoType {
			return &f.Repos[i], true
		}
	}
	return nil, false
}

// Item finds one unit of a repository by its label: the cache's own label, read
// off the same names by the same rule, so the two spell it alike.
func (r *Repo) Item(label string) (*Item, bool) {
	for i := range r.Items {
		if r.Items[i].Label == label {
			return &r.Items[i], true
		}
	}
	return nil, false
}

// Copies is every copy of the item, the current one first.
func (i *Item) Copies() []Copy {
	return append([]Copy{i.Current}, i.Older...)
}
