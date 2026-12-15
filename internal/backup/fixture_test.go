package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fixtures build a backup folder on disk the way its two writers leave one:
// plain files under files/<revision>/<path>, and a manifest beside them. The
// script's format-1 records carry the fields it needed to rebuild hf's shared
// blob store — the links, the store path, the store's .refs lines — and cria
// reads past them; they are written here exactly as the script writes them
// (../benches/scripts/chunky-model-nas.py, local_details).

// Revisions the fixtures use: 40 hex characters, as the Hub names commits.
const (
	revOld  = "1111111111111111111111111111111111111111"
	revNew  = "2222222222222222222222222222222222222222"
	revMain = "3333333333333333333333333333333333333333"
)

// Verification times, written the way the script writes them: local time with
// its offset, to the second.
const (
	verifiedEarly = "2026-12-14T09:00:00+02:00"
	verifiedLate  = "2026-12-15T21:30:00+02:00"
)

// folderTree is a backup folder under construction, beside a cache root on what
// the test disk says is another volume.
type folderTree struct {
	t     *testing.T
	Dir   string
	Cache string
}

// repoFolder is one repository folder inside it, and the manifest being
// written for it.
type repoFolder struct {
	t        *testing.T
	dir      string
	name     string
	format   int
	records  []map[string]any
	refs     map[string]string
	extra    map[string]any
	manifest string // which file the manifest is written to
}

func newFolderTree(t *testing.T) *folderTree {
	t.Helper()
	root := t.TempDir()
	tree := &folderTree{t: t, Dir: filepath.Join(root, "share"), Cache: filepath.Join(root, "hub")}
	mkdir(t, tree.Dir)
	mkdir(t, tree.Cache)
	return tree
}

// disk is the seam the folder check asks: the cache root is one volume and
// everything else another, unless the test says the folder shares the cache's.
func (f *folderTree) disk() Disk {
	return Disk{
		Volume: func(path string) (uint64, error) {
			if within(f.Cache, path) {
				return 1, nil
			}
			return 2, nil
		},
		Free: func(string) (int64, error) { return 7 << 40, nil },
	}
}

func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && !strings.HasPrefix(rel, "..")
}

// repo starts a repository folder whose manifest is written in the given format.
func (f *folderTree) repo(name string, format int) *repoFolder {
	f.t.Helper()
	dir := filepath.Join(f.Dir, name)
	mkdir(f.t, dir)
	return &repoFolder{t: f.t, dir: dir, name: name, format: format, refs: map[string]string{}, extra: map[string]any{}, manifest: manifestName}
}

// content is the bytes a fixture file holds: distinct per name and size.
func content(name string, size int) []byte {
	seed := []byte(name + "|")
	return bytes.Repeat(seed, size/len(seed)+1)[:size]
}

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// kept copies one file into files/<rev>/<path> and records it, verified at the
// given time ("" for never). It returns the record, for a test to bend.
func (r *repoFolder) kept(rev, path string, size int, verified string) map[string]any {
	r.t.Helper()
	data := content(path, size)
	location := filesDir + "/" + rev + "/" + path
	write(r.t, filepath.Join(r.dir, filepath.FromSlash(location)), data)
	return r.record(rev, path, data, location, verified)
}

// alias records a file whose content is already in the folder under another
// revision: the record points at that file, nothing is copied, and it takes the
// verification stamp of the record it points at, as the script gives it
// (chunky-model-nas.py, verified=g["verified"]).
func (r *repoFolder) alias(rev, path string, of map[string]any) map[string]any {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, filepath.FromSlash(of["nas_rel"].(string))))
	if err != nil {
		r.t.Fatalf("cannot alias %s: %v", path, err)
	}
	verified, _ := of["verified"].(string)
	return r.record(rev, path, data, of["nas_rel"].(string), verified)
}

// record adds a record the way its writer would.
func (r *repoFolder) record(rev, path string, data []byte, location, verified string) map[string]any {
	digest := sha(data)
	rec := map[string]any{
		"rev": rev, "path": path, "size": len(data), "sha256": digest, "nas_rel": location, "verified": nil,
	}
	if verified != "" {
		rec["verified"] = verified
	}
	if r.format == scriptFormat {
		// hf 2.x's layout, as the script records it: the snapshot link, the
		// repository's blob link into the shared store, the stored file, its
		// .refs line and its lock (local_details).
		stored := sha(append([]byte("store|"), data...))
		blob := r.name + "/blobs/" + digest
		snap := r.name + "/snapshots/" + rev + "/" + path
		rec["mode"] = 0o444
		rec["links"] = [][]string{
			{snap, strings.Repeat("../", 2+strings.Count(path, "/")) + "blobs/" + digest},
			{blob, "../../blobs/" + stored[:2] + "/" + stored},
		}
		rec["store"] = "blobs/" + stored[:2] + "/" + stored
		rec["refs_lines"] = []string{blob}
		rec["lock"] = true
	} else {
		rec["blob"] = digest
	}
	r.records = append(r.records, rec)
	return rec
}

// main sets the manifest's copy of refs/main, as the cache held it.
func (r *repoFolder) main(rev string) *repoFolder {
	r.refs["main"] = rev + "\n"
	return r
}

// save writes the manifest.
func (r *repoFolder) save() *repoFolder {
	r.t.Helper()
	files := append([]map[string]any{}, r.records...) // a list, empty or not, as both writers write it
	doc := map[string]any{"format": r.format, "repo": r.name, "files": files, "refs": r.refs, "updated": verifiedLate}
	if r.format == scriptFormat {
		doc["trees"] = map[string]string{revOld + ".json": `{"tree": []}`}
		doc["modes"] = map[string]int{"refs/main": 0o644}
	}
	for key, value := range r.extra {
		doc[key] = value
	}
	data, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		r.t.Fatalf("cannot encode the manifest: %v", err)
	}
	write(r.t, filepath.Join(r.dir, r.manifest), data)
	return r
}

// writeRaw puts a manifest file's bytes in place as they are.
func (r *repoFolder) writeRaw(name, text string) *repoFolder {
	r.t.Helper()
	write(r.t, filepath.Join(r.dir, name), []byte(text))
	return r
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("cannot write %s: %v", path, err)
	}
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", dir, err)
	}
}

// readFolder reads a fixture and fails the test if the read itself errors.
func readFolder(t *testing.T, tree *folderTree) *Folder {
	t.Helper()
	folder, err := Read(context.Background(), tree.Dir, tree.Cache, tree.disk())
	if err != nil {
		t.Fatalf("reading the backup folder: %v", err)
	}
	return folder
}

// repoIn finds one repository in a read, failing the test when it is missing.
func repoIn(t *testing.T, folder *Folder, id string) *Repo {
	t.Helper()
	for i := range folder.Repos {
		if folder.Repos[i].ID == id {
			return &folder.Repos[i]
		}
	}
	t.Fatalf("the read found no repository %q", id)
	return nil
}

// itemIn finds one item of a repository, failing the test when it is missing.
func itemIn(t *testing.T, repo *Repo, label string) *Item {
	t.Helper()
	found, ok := repo.Item(label)
	if !ok {
		var labels []string
		for _, i := range repo.Items {
			labels = append(labels, i.Label)
		}
		t.Fatalf("%s has no item %q; it has %q", repo.ID, label, labels)
	}
	return found
}

// snapshotTree is everything under a folder — every path with its type, mode,
// size, modification time and content hash — so a test can prove a read left
// it exactly as it was.
func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	state := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		fact := info.Mode().String() + " " + info.ModTime().String()
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fact += " " + sha(data)
		}
		state[path] = fact
		return nil
	})
	if err != nil {
		t.Fatalf("cannot walk %s: %v", root, err)
	}
	return state
}
