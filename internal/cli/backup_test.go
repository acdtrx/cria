package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"cria/internal/backup"
	"cria/internal/config"
	"cria/internal/hubcache"
)

// Revisions the listing's fixture uses.
const (
	listRevOld = "1111111111111111111111111111111111111111"
	listRevNew = "2222222222222222222222222222222222222222"
)

// scriptManifest is a format-1 manifest shaped the way chunky-model-nas.py
// writes one: hf 2.x's shared-store links, the store path, its .refs lines and
// lock, the trees and modes tables, two revisions sharing one shard's content
// through nas_rel, and local-time verification stamps.
const scriptManifest = `{
 "format": 1,
 "repo": "models--unsloth--Fake-GGUF",
 "files": [
  {"rev": "1111111111111111111111111111111111111111", "path": "Fake-UD-Q2_K_XL.gguf", "size": 3000,
   "mode": 292,
   "links": [["models--unsloth--Fake-GGUF/snapshots/1111111111111111111111111111111111111111/Fake-UD-Q2_K_XL.gguf", "../../blobs/@SHA_Q2@"],
             ["models--unsloth--Fake-GGUF/blobs/@SHA_Q2@", "../../blobs/ab/abababababababababababababababababababababababababababababababab"]],
   "store": "blobs/ab/abababababababababababababababababababababababababababababababab",
   "refs_lines": ["models--unsloth--Fake-GGUF/blobs/@SHA_Q2@"], "lock": true,
   "sha256": "@SHA_Q2@", "nas_rel": "files/1111111111111111111111111111111111111111/Fake-UD-Q2_K_XL.gguf",
   "verified": "2026-12-14T12:00:00+00:00"},
  {"rev": "2222222222222222222222222222222222222222", "path": "Fake-UD-Q2_K_XL.gguf", "size": 3000,
   "mode": 292,
   "links": [["models--unsloth--Fake-GGUF/snapshots/2222222222222222222222222222222222222222/Fake-UD-Q2_K_XL.gguf", "../../blobs/@SHA_Q2@"],
             ["models--unsloth--Fake-GGUF/blobs/@SHA_Q2@", "../../blobs/ab/abababababababababababababababababababababababababababababababab"]],
   "store": "blobs/ab/abababababababababababababababababababababababababababababababab",
   "refs_lines": ["models--unsloth--Fake-GGUF/blobs/@SHA_Q2@"], "lock": true,
   "sha256": "@SHA_Q2@", "nas_rel": "files/1111111111111111111111111111111111111111/Fake-UD-Q2_K_XL.gguf",
   "verified": "2026-12-15T12:00:00+00:00"},
  {"rev": "2222222222222222222222222222222222222222", "path": "Fake-Q8_0.gguf", "size": 5000,
   "mode": 292, "links": [], "store": "models--unsloth--Fake-GGUF/snapshots/2222222222222222222222222222222222222222/Fake-Q8_0.gguf",
   "sha256": "@SHA_Q8@", "nas_rel": "files/2222222222222222222222222222222222222222/Fake-Q8_0.gguf",
   "verified": null}
 ],
 "refs": {"main": "2222222222222222222222222222222222222222"},
 "trees": {"2222222222222222222222222222222222222222.json": "{\"tree\": []}"},
 "modes": {"refs/main": 420},
 "updated": "2026-12-15T12:00:00+00:00"
}`

// criaManifest is a format-2 one: cria's own, an MLX repository whole.
const criaManifest = `{
 "format": 2,
 "repo": "models--mlx-community--Fake-4bit",
 "files": [
  {"rev": "2222222222222222222222222222222222222222", "path": "model.safetensors", "size": 4000, "sha256": "@SHA_MLX@",
   "blob": "@SHA_MLX@", "nas_rel": "files/2222222222222222222222222222222222222222/model.safetensors",
   "verified": "2026-12-15T12:00:00Z"}
 ],
 "refs": {"main": "2222222222222222222222222222222222222222"}
}`

// backupWorld is a backup folder on disk beside a cache root the test disk calls
// another volume, and the app that lists them.
type backupWorld struct {
	dir   string
	cache string
	app   *app
	out   *bytes.Buffer
	err   *bytes.Buffer
}

func newBackupWorld(t *testing.T, cached *hubcache.Cache) *backupWorld {
	t.Helper()
	root := t.TempDir()
	world := &backupWorld{dir: filepath.Join(root, "share"), cache: filepath.Join(root, "hub")}
	for _, dir := range []string{world.dir, world.cache} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tree := &config.Tree{Root: "/home/u/.config/cria", Settings: config.Settings{BackupDir: world.dir}}
	world.app, world.out, world.err = newTestApp(tree, &fakeServers{})
	world.app.cacheRoot = func() (string, error) { return world.cache, nil }
	world.app.readCache = func(string) (*hubcache.Cache, error) { return cached, nil }
	world.app.backupDisk = backup.Disk{
		Volume: func(path string) (uint64, error) {
			if rel, err := filepath.Rel(world.cache, path); err == nil && !strings.HasPrefix(rel, "..") {
				return 1, nil
			}
			return 2, nil
		},
		Free: func(string) (int64, error) { return 3 << 40, nil },
	}
	return world
}

// keep writes one finished copy of the given size and returns its SHA-256.
func (w *backupWorld) keep(t *testing.T, repo, location string, size int) string {
	t.Helper()
	data := bytes.Repeat([]byte(location+"|"), size)[:size]
	path := filepath.Join(w.dir, repo, filepath.FromSlash(location))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// manifest writes a repository's manifest, its placeholders filled in.
func (w *backupWorld) manifest(t *testing.T, repo, text string, fill map[string]string) {
	t.Helper()
	for placeholder, value := range fill {
		text = strings.ReplaceAll(text, placeholder, value)
	}
	path := filepath.Join(w.dir, repo, "manifest.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// listedCache is the cache beside the folder: the Q2 quant at the newer
// revision, which the folder holds verified, and a quant only the cache has.
func listedCache() *hubcache.Cache {
	q2 := hubcache.File{Name: "Fake-UD-Q2_K_XL.gguf", Bytes: 3000, Revisions: []string{listRevNew}}
	q4 := hubcache.File{Name: "Fake-Q4_K_M.gguf", Bytes: 2000, Revisions: []string{listRevNew}}
	return &hubcache.Cache{Repos: []hubcache.Repo{{
		ID: "unsloth/Fake-GGUF", Type: hubcache.RepoModel, Kind: hubcache.KindGGUF, Revision: listRevNew,
		Revisions: []string{listRevNew},
		Items: []hubcache.Item{
			{Label: "Q4_K_M", Files: []hubcache.File{q4}, Bytes: 2000, Complete: true},
			{Label: "UD-Q2_K_XL", Files: []hubcache.File{q2}, Bytes: 3000, Complete: true},
		},
		Files: []hubcache.File{q4, q2}, Bytes: 5000, Complete: true,
	}}}
}

// Over a format-1 manifest as the script writes it and a format-2 one, the
// listing names every item with its size, where it is and when it was verified;
// the older copy and the incomplete one are listed as such, and an unreadable
// repository is listed with its reason while the others still are.
func TestBackupListsEveryItemAndWhereItIs(t *testing.T) {
	world := newBackupWorld(t, listedCache())
	script := "models--unsloth--Fake-GGUF"
	q2 := world.keep(t, script, "files/"+listRevOld+"/Fake-UD-Q2_K_XL.gguf", 3000)
	q8 := world.keep(t, script, "files/"+listRevNew+"/Fake-Q8_0.gguf", 5000)
	world.manifest(t, script, scriptManifest, map[string]string{"@SHA_Q2@": q2, "@SHA_Q8@": q8})
	cria := "models--mlx-community--Fake-4bit"
	mlx := world.keep(t, cria, "files/"+listRevNew+"/model.safetensors", 4000)
	world.manifest(t, cria, criaManifest, map[string]string{"@SHA_MLX@": mlx})
	world.manifest(t, "models--org--Lost-GGUF", "not json", nil)

	before := folderState(t, world.dir)
	code := world.app.run([]string{"backup"}, "dev")
	if code != exitOK {
		t.Fatalf("cria backup exited %d, want 0; stderr %q", code, world.err.String())
	}

	lines := strings.Split(strings.TrimRight(world.out.String(), "\n"), "\n")
	if want := "backup folder " + world.dir + ": 11.7 KiB held, 3.0 TiB free"; lines[0] != want {
		t.Errorf("the header reads %q, want %q", lines[0], want)
	}
	var rows [][]string
	for _, line := range lines[1:] {
		rows = append(rows, strings.Fields(line))
	}
	want := [][]string{
		{"mlx-community/Fake-4bit", "3.9", "KiB", "backup", "verified", "2026-12-15"},
		{"org/Lost-GGUF", "-", "backup", "unreadable:"},
		{"unsloth/Fake-GGUF:Q4_K_M", "2.0", "KiB", "cache", "no", "verified", "copy", "in", "the", "backup"},
		{"unsloth/Fake-GGUF:Q8_0", "4.9", "KiB", "backup", "incomplete:", "Fake-Q8_0.gguf:", "it", "was", "never", "read", "back"},
		{"unsloth/Fake-GGUF:UD-Q2_K_XL", "2.9", "KiB", "both", "verified", "2026-12-15"},
		{"unsloth/Fake-GGUF:UD-Q2_K_XL", "2.9", "KiB", "backup", "older", "copy", "11111111,", "verified", "2026-12-14"},
	}
	if len(rows) != len(want) {
		t.Fatalf("the listing has %d item lines, want %d:\n%s", len(rows), len(want), world.out.String())
	}
	for i := range want {
		got := rows[i]
		if len(got) > len(want[i]) {
			got = got[:len(want[i])]
		}
		if !reflect.DeepEqual(got, want[i]) {
			t.Errorf("line %d reads %q, want it to start %q", i+1, rows[i], want[i])
		}
	}

	if after := folderState(t, world.dir); !reflect.DeepEqual(before, after) {
		t.Errorf("cria backup changed the folder:\nbefore %v\nafter  %v", before, after)
	}
}

// Without backup_dir, with a folder that is not there, and with one on the
// cache's own disk, cria backup exits 1 and says which.
func TestBackupRefusesAFolderItCannotUse(t *testing.T) {
	for _, test := range []struct {
		name string
		dir  func(world *backupWorld) string
		says string
	}{
		{name: "backup_dir unset", dir: func(*backupWorld) string { return "" }, says: "backup_dir is not set in /home/u/.config/cria/config.toml"},
		{name: "a folder that is missing", dir: func(w *backupWorld) string { return filepath.Join(w.dir, "gone") }, says: "not mounted"},
		{name: "a file where the folder should be", dir: func(w *backupWorld) string {
			path := filepath.Join(w.dir, "a-file")
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			return path
		}, says: "not mounted"},
		{name: "a folder on the cache's volume", dir: func(w *backupWorld) string {
			path := filepath.Join(w.cache, "backup")
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
			return path
		}, says: "on the cache's own disk"},
	} {
		t.Run(test.name, func(t *testing.T) {
			world := newBackupWorld(t, &hubcache.Cache{})
			tree := &config.Tree{Root: "/home/u/.config/cria", Settings: config.Settings{BackupDir: test.dir(world)}}
			world.app.tree = func() (*config.Tree, error) { return tree, nil }

			if code := world.app.run([]string{"backup"}, "dev"); code != exitFailure {
				t.Errorf("cria backup exited %d, want 1", code)
			}
			if !strings.Contains(world.err.String(), test.says) {
				t.Errorf("cria backup said %q, want it to say %q", world.err.String(), test.says)
			}
			if world.out.Len() != 0 {
				t.Errorf("a refused backup printed a listing: %q", world.out.String())
			}
		})
	}
}

// A verb the subcommand does not have is a command line cria cannot route.
func TestBackupRefusesAnUnknownVerb(t *testing.T) {
	world := newBackupWorld(t, &hubcache.Cache{})
	if code := world.app.run([]string{"backup", "frobnicate"}, "dev"); code != exitUsage {
		t.Errorf("cria backup frobnicate exited %d, want 2", code)
	}
	if !strings.Contains(world.err.String(), backupSynopsis) {
		t.Errorf("the refusal %q does not name the usage", world.err.String())
	}
}

// folderState is every path under a folder with its mode, time and content.
func folderState(t *testing.T, root string) map[string]string {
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
			sum := sha256.Sum256(data)
			fact += " " + hex.EncodeToString(sum[:])
		}
		state[path] = fact
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// A repository whose first backup has not finished a file yet is a line of its
// own, with what it occupies, so the header's total and the lines agree.
func TestBackupListsARepositoryWithNoFinishedCopy(t *testing.T) {
	world := newBackupWorld(t, &hubcache.Cache{})
	started := "models--org--Started-GGUF"
	world.keep(t, started, "partial/"+listRevNew+"/Started-Q4_K_M.gguf", 2048)
	world.manifest(t, started, `{"format": 1, "repo": "models--org--Started-GGUF", "files": [], "refs": {}}`, nil)

	if code := world.app.run([]string{"backup"}, "dev"); code != exitOK {
		t.Fatalf("cria backup exited %d, want 0; stderr %q", code, world.err.String())
	}
	lines := strings.Split(strings.TrimRight(world.out.String(), "\n"), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "2.0 KiB held") {
		t.Fatalf("the listing reads %q, want the header and one line", lines)
	}
	if got := strings.Fields(lines[1]); !reflect.DeepEqual(got, []string{"org/Started-GGUF", "2.0", "KiB", "backup", "no", "finished", "copies"}) {
		t.Errorf("the line reads %q", lines[1])
	}
}

// "both" is the one rule the views use too: the cache's current revision names
// the unit whole, at the revision the folder holds verified. An incomplete
// cached unit — here a series one shard of which has landed — is two lines, one
// per place.
func TestBackupSaysBothOnlyForACompleteCachedUnit(t *testing.T) {
	cached := listedCache()
	shard := hubcache.File{Name: "Fake-UD-Q2_K_XL-00001-of-00002.gguf", Bytes: 3000, Revisions: []string{listRevNew}}
	cached.Repos[0].Items[1].Files, cached.Repos[0].Items[1].Complete = []hubcache.File{shard}, false
	world := newBackupWorld(t, cached)
	script := "models--unsloth--Fake-GGUF"
	q2 := world.keep(t, script, "files/"+listRevOld+"/Fake-UD-Q2_K_XL.gguf", 3000)
	q8 := world.keep(t, script, "files/"+listRevNew+"/Fake-Q8_0.gguf", 5000)
	world.manifest(t, script, scriptManifest, map[string]string{"@SHA_Q2@": q2, "@SHA_Q8@": q8})

	if code := world.app.run([]string{"backup"}, "dev"); code != exitOK {
		t.Fatalf("cria backup exited %d; stderr %q", code, world.err.String())
	}
	var q2Lines []string
	for _, line := range strings.Split(world.out.String(), "\n") {
		if strings.HasPrefix(line, "unsloth/Fake-GGUF:UD-Q2_K_XL ") {
			q2Lines = append(q2Lines, strings.Join(strings.Fields(line), " "))
		}
	}
	want := []string{
		"unsloth/Fake-GGUF:UD-Q2_K_XL 2.9 KiB cache incomplete in the cache",
		"unsloth/Fake-GGUF:UD-Q2_K_XL 2.9 KiB backup verified 2026-12-15",
		"unsloth/Fake-GGUF:UD-Q2_K_XL 2.9 KiB backup older copy 11111111, verified 2026-12-14",
	}
	if !reflect.DeepEqual(q2Lines, want) {
		t.Errorf("the UD-Q2_K_XL lines read\n%q\nwant\n%q", q2Lines, want)
	}
}
