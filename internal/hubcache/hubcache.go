// Package hubcache reads the Hugging Face hub cache — the single source of truth
// for model bytes (docs/cria.md, principle 2). It answers two questions: what the
// cache holds, with the true blob-deduped sizes docs/specs/CACHE.md promises, and
// whether a config entry's model is already fully present.
//
// Everything here is filesystem observation: no Hub API call, no server output
// parsed. The one exec is `hf cache rm`, for a delete hf's shared blob store is
// part of (hfrm.go). The result is data — naming repos, their quants, their
// files and their bytes belongs here; deciding how to show any of it belongs to
// the TUI and the CLI.
//
// The write side here is deletion, and only deletion: a plan states what would
// go before anything is touched, and executing it removes exactly that set
// (delete.go) — or hands it to hf, where hf's store holds the bytes. The one
// other write into the cache is a restore from the backup folder, which
// internal/backup makes in the layout this walk reads (docs/specs/BACKUP.md).
package hubcache

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// Kind is what cria can do with a cached repo: serve GGUF quants out of it, serve
// it whole the way MLX models are served, or nothing at all.
type Kind int

const (
	KindGGUF  Kind = iota // holds .gguf files; its quants are the selectable units
	KindMLX               // safetensors weights whose config.json carries mlx-lm's quantization block
	KindOther             // everything else the cache happens to hold
)

// String names the kind the way the cache view spells it.
func (k Kind) String() string {
	switch k {
	case KindGGUF:
		return "gguf"
	case KindMLX:
		return "mlx"
	case KindOther:
		return "other"
	default:
		return fmt.Sprintf("Kind(%d)", int(k))
	}
}

// RepoType is the Hub namespace a cached repo belongs to, read off the directory
// prefix. Models are what cria serves; the cache holds the others too, and the
// view shows them rather than pretending the disk they use does not exist.
type RepoType string

const (
	RepoModel   RepoType = "model"
	RepoDataset RepoType = "dataset"
	RepoSpace   RepoType = "space"
)

// Cache is one read of the hub cache.
type Cache struct {
	Root         string // the hub directory this read walked
	Repos        []Repo // ordered by id
	Bytes        int64  // what the cache occupies on disk
	PartialBytes int64  // the reclaimable subset: unfinished downloads
}

// Repo is one repository directory — models--org--name and its dataset and space
// siblings.
type Repo struct {
	ID       string   // org/name, the way the Hub spells it
	Type     RepoType // which Hub namespace it came from
	Kind     Kind     // what cria can do with it
	Dir      string   // the repository directory
	Revision string   // the snapshot refs/main names; empty when the repo has no main ref
	// Revisions is every snapshot the repo holds, in authority order: the one
	// refs/main names first when the cache holds it, then the rest newest first.
	// It is the order the current copy of a file is chosen in (docs/specs/CACHE.md).
	Revisions []string
	Items     []Item // the quants of a KindGGUF repo, ordered by label; empty otherwise, where the repo itself is the unit (docs/specs/CACHE.md)
	Files     []File // the files the repo's names resolve to today, ordered by name

	// Superseded is what an upstream re-upload left behind: copies of files
	// whose names now resolve to other bytes. They are on disk, they are
	// reclaimable as a unit of their own, and they are not part of what the repo
	// holds under those names any more (docs/specs/CACHE.md).
	Superseded      []File // ordered by name
	SupersededBytes int64

	Partials     []Partial // unfinished downloads, ordered by path
	Bytes        int64     // what the repository occupies on disk, partials, superseded copies and its blobs in the shared store included
	StoreBytes   int64     // the subset held in huggingface_hub's shared blob store, which other repos may link too
	PartialBytes int64     // the reclaimable subset
	Complete     bool      // the repo holds files, every shard series they declare is whole, and nothing is still downloading
	Modified     time.Time // the newest blob in the repo — when its bytes landed
}

// Item is a selectable unit inside a GGUF repo: one quantization, its shards
// folded into a single thing (docs/specs/CACHE.md).
type Item struct {
	Label string // the quantization as the file names spell it (Q4_K_M), or the file name when no quant token is recognizable
	Files []File // the current copies, ordered by name; more than one only for a sharded quant
	Bytes int64  // its blobs, each counted once

	// The copies of this quantization an upstream re-upload superseded: the same
	// tag, other bytes, still on disk and deletable on their own.
	Superseded      []File
	SupersededBytes int64

	Complete bool      // every shard the file names declare is present
	Modified time.Time // the newest of its blobs
}

// File is one name a repo's snapshots give to one blob. Snapshots hold names,
// blobs hold bytes; several snapshots giving the same blob the same name are one
// file here. Two names for one blob are two files — each is part of whatever its
// name makes it — so bytes are summed per item, and only the walk's totals count
// each blob once (docs/specs/CACHE.md).
type File struct {
	Name  string   // the name the snapshots give it
	Blob  string   // the file holding the bytes: a blob, or the snapshot entry itself where the cache stores copies instead of symlinks
	Links []string // the snapshot entries pointing at Blob, ordered; a delete has to remove every one of them (docs/specs/CACHE.md)
	// Revisions is every snapshot that gives Blob this very name, in the repo's
	// authority order: the first is the revision this copy is current in.
	Revisions []string
	Bytes     int64     // the blob's size
	Modified  time.Time // when the blob landed
}

// Partial is an unfinished download: bytes sitting in blobs/ that no snapshot can
// reach yet. It is reclaimable on its own (docs/specs/CACHE.md), which is why it
// is reported apart from the files rather than mixed into them.
type Partial struct {
	Path     string
	Blob     string // the blob these bytes are becoming: the file name without its suffix, which is the hash the Hub publishes for that file
	Bytes    int64
	Modified time.Time
}

// Presence is what the cache holds for one config entry: whether starting it
// would download anything, and how many of its bytes are on disk right now — the
// numerator of the downloading progress (docs/specs/SERVE.md).
type Presence struct {
	Cached bool  // the entry's model is fully present; starting it fetches nothing
	Bytes  int64 // what it occupies so far, unfinished downloads included
}

// Root resolves the hub cache directory the way huggingface_hub does, so cria
// reads exactly the tree hf and the servers write into: HF_HUB_CACHE names it
// outright, else HF_HOME holds it under hub/, else it sits in the XDG cache
// location — ~/.cache when the variable is unset.
func Root() (string, error) {
	if dir := os.Getenv("HF_HUB_CACHE"); dir != "" {
		return dir, nil
	}
	if home := os.Getenv("HF_HOME"); home != "" {
		return filepath.Join(home, "hub"), nil
	}
	cache := os.Getenv("XDG_CACHE_HOME")
	if cache == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("cannot locate the home directory that holds the Hugging Face cache: %w", err)
		}
		cache = filepath.Join(home, ".cache")
	}
	return filepath.Join(cache, "huggingface", "hub"), nil
}

// Unit is one of the repository's selectable units (docs/specs/CACHE.md): the
// GGUF quant with that label, or, with an empty label, a repository that is one
// unit whole. found is false for a label it does not hold, and for the empty
// label on a GGUF repository, whose units are its quants.
func (r *Repo) Unit(label string) (files []File, complete, found bool) {
	if label == "" {
		if r.Kind == KindGGUF || len(r.Files) == 0 {
			return nil, false, false
		}
		return r.Files, r.Complete, true
	}
	for i := range r.Items {
		if r.Items[i].Label == label {
			return r.Items[i].Files, r.Items[i].Complete, true
		}
	}
	return nil, false, false
}

// currentRevision is the revision a unit's files are current in, by the cache's
// own rule — the first revision in authority order that names any of them,
// which is refs/main when it holds the unit, else the newest snapshot that does
// — and whether that one revision names every one of them. A unit whose files
// are current in different revisions is whole in none of them: what an upgrade
// interrupted half-way leaves behind (docs/specs/BACKUP.md).
func (r *Repo) currentRevision(files []File) (string, bool) {
	for _, revision := range r.Revisions {
		if !slices.ContainsFunc(files, func(file File) bool { return slices.Contains(file.Revisions, revision) }) {
			continue
		}
		whole := !slices.ContainsFunc(files, func(file File) bool { return !slices.Contains(file.Revisions, revision) })
		return revision, whole
	}
	return "", false
}

// CurrentUnit is a unit as its current revision names it: the files of the
// unit that revision gives a name to, which is what a backup copies and a copy
// is compared with (docs/specs/BACKUP.md, Backup: "every file present in the
// cache's current revision"). A file of the unit that only older snapshots name
// is left out only as a shard of a series the current revision replaces with a
// complete series of its own — a series re-cut upstream (-of-00004 now
// -of-00002). Any other file left out — weights an update has not fetched yet,
// beside a config it has — means the current revision does not hold the unit
// whole, however complete its own files look: the unit is Spread.
type CurrentUnit struct {
	Revision string // the revision the unit is current in; empty when no snapshot names it
	Files    []File // the unit's files that revision names, ordered by name
	// Whole says the current revision names a unit that is all there: every
	// shard series its files declare is present, and for a repository unit,
	// nothing of the repository is still downloading.
	Whole bool
	// Spread says the cache holds files of the unit that its current revision
	// does not name, other than the shards of a series it re-cut: an update
	// interrupted half-way, a file upstream dropped or re-cut into another shape —
	// what cria cannot tell apart, so it takes no one copy for the unit.
	Spread bool
	// LeftOut is the unit's files the current revision does not name, ordered by
	// name: what a Spread unit is refused over.
	LeftOut []File
}

// Current is a unit as its current revision names it. found is false where
// Unit's is.
func (r *Repo) Current(label string) (CurrentUnit, bool) {
	files, complete, found := r.Unit(label)
	if !found {
		return CurrentUnit{}, false
	}
	revision, _ := r.currentRevision(files)
	unit := CurrentUnit{Revision: revision}
	for _, file := range files {
		if revision != "" && slices.Contains(file.Revisions, revision) {
			unit.Files = append(unit.Files, file)
		}
	}
	// The series the current revision holds, by the name they share.
	recut := map[string]bool{}
	for _, file := range unit.Files {
		if base, _, _, sharded := splitShard(file.Name); sharded {
			recut[base] = true
		}
	}
	leftOut := false
	for _, file := range files {
		if revision != "" && slices.Contains(file.Revisions, revision) {
			continue
		}
		unit.LeftOut = append(unit.LeftOut, file)
		if base, _, _, sharded := splitShard(file.Name); !sharded || !recut[base] {
			leftOut = true
		}
	}
	unit.Whole = !leftOut && len(unit.Files) > 0 && SeriesComplete(names(unit.Files)) && (label != "" || len(r.Partials) == 0)
	unit.Spread = !unit.Whole && (complete || leftOut)
	return unit, true
}

// Repo finds a repository by its Hub id. The match is exact: the cache directory
// is named after the id the download asked for, so an entry spelled with
// different capitalisation genuinely names a different directory — and the server
// would fetch it again into that one.
func (c *Cache) Repo(id string) (*Repo, bool) {
	for i := range c.Repos {
		if c.Repos[i].ID == id {
			return &c.Repos[i], true
		}
	}
	return nil, false
}

// blobHash is how the cache names a blob in a repository's own blobs/: the
// SHA-256 the Hub published for a large file, the git object id of a small one.
var blobHash = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

// IsBlobName reports whether a name is one the cache gives a blob.
func IsBlobName(name string) bool { return blobHash.MatchString(name) }

// BlobName is the hash the cache names a file's bytes by, or empty where it
// keeps them under no hash: a snapshot holding a copy instead of a link.
func (r *Repo) BlobName(file File) string {
	name := filepath.Base(file.Blob)
	if filepath.Dir(file.Blob) != filepath.Join(r.Dir, "blobs") || !IsBlobName(name) {
		return ""
	}
	return name
}

// Item finds the quantization a llama entry names, by the rule MatchQuant
// holds: the spellings llama-server would accept for the same tag all find the
// same item.
func (r *Repo) Item(quant string) (*Item, bool) {
	match, found := MatchQuant(itemLabels(r), quant)
	if !found {
		return nil, false
	}
	return &r.Items[match], true
}

// itemLabels lists the quants a repo holds, for the lookups and the messages
// that speak of a repo by what it offers.
func itemLabels(r *Repo) []string {
	labels := make([]string, len(r.Items))
	for i := range r.Items {
		labels[i] = r.Items[i].Label
	}
	return labels
}
