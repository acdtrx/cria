package hubcache

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

// Each copy knows the revisions that name it, in authority order, and the repo
// knows that order: what a backup records a file under and which revision a
// unit is current in (docs/specs/BACKUP.md).
func TestTheWalkSaysWhichRevisionsNameEachCopy(t *testing.T) {
	q4 := cachedFile{name: "Flash-Q4_K_M.gguf", size: 3000}
	q8 := cachedFile{name: "Flash-Q8_0.gguf", size: 5000}
	tree := newCacheTree(t)
	tree.repo("models--org--Flash-GGUF").
		snapshot("revision-old", q4, q8).
		snapshot("revision-new", q8).
		aged("revision-old", time.Now().Add(-time.Hour)).
		main("revision-new")

	repo := repoOf(t, read(t, tree.Root), "org/Flash-GGUF")

	if want := []string{"revision-new", "revision-old"}; !reflect.DeepEqual(repo.Revisions, want) {
		t.Errorf("the repo's revisions read %v, want %v", repo.Revisions, want)
	}
	for _, test := range []struct {
		quant string
		want  []string
	}{
		{"Q8_0", []string{"revision-new", "revision-old"}},
		{"Q4_K_M", []string{"revision-old"}},
	} {
		item, _ := repo.Item(test.quant)
		if got := item.Files[0].Revisions; !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s is named by %v, want %v", test.quant, got, test.want)
		}
	}
}

// A unit's current revision is refs/main when refs/main holds it, else the
// newest snapshot that does — and it is whole only when that one revision names
// every file of it.
func TestCurrentRevisionFollowsTheCachesOwnRule(t *testing.T) {
	q4 := cachedFile{name: "Flash-Q4_K_M.gguf", size: 3000}
	q8 := cachedFile{name: "Flash-Q8_0.gguf", size: 5000}
	oldShard1 := cachedFile{name: "Big-Q2_K-00001-of-00002.gguf", size: 2000}
	shard2 := cachedFile{name: "Big-Q2_K-00002-of-00002.gguf", size: 2000}
	newShard1 := cachedFile{name: "Big-Q2_K-00001-of-00002.gguf", size: 2100}

	tree := newCacheTree(t)
	// Q4 landed at an older revision and refs/main has moved on to one that
	// only holds Q8: Q4 is still current in the revision it landed in.
	tree.repo("models--org--Flash-GGUF").
		snapshot("revision-old", q4).
		snapshot("revision-new", q8).
		aged("revision-old", time.Now().Add(-time.Hour)).
		main("revision-new")
	// An upgrade interrupted after its first shard: the new revision names one
	// shard, the old one the other.
	tree.repo("models--org--Big-GGUF").
		snapshot("revision-old", oldShard1, shard2).
		snapshot("revision-new", newShard1).
		aged("revision-old", time.Now().Add(-time.Hour)).
		main("revision-new")

	cache := read(t, tree.Root)
	flash := repoOf(t, cache, "org/Flash-GGUF")
	big := repoOf(t, cache, "org/Big-GGUF")

	for _, test := range []struct {
		name      string
		repo      *Repo
		quant     string
		want      string
		wantWhole bool
	}{
		{"refs/main holds it", flash, "Q8_0", "revision-new", true},
		{"refs/main does not hold it", flash, "Q4_K_M", "revision-old", true},
		{"its files are current in two revisions", big, "Q2_K", "revision-new", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			item, ok := test.repo.Item(test.quant)
			if !ok {
				t.Fatalf("no item %s", test.quant)
			}
			got, whole := test.repo.CurrentRevision(item.Files)
			if got != test.want || whole != test.wantWhole {
				t.Errorf("CurrentRevision is (%q, %v), want (%q, %v)", got, whole, test.want, test.wantWhole)
			}
		})
	}
}

// A unit as its current revision names it: the files that revision gives a
// name to. A series re-cut upstream leaves the old shards named only by the old
// snapshot — not part of the unit — and the current set is whole; an update
// interrupted half-way leaves a current set that is not, and says it is spread.
func TestCurrentIsTheUnitItsCurrentRevisionNames(t *testing.T) {
	config := cachedFile{name: "config.json", text: `{"model_type": "qwen3"}`}
	var oldShards, newShards []cachedFile
	for i := 1; i <= 4; i++ {
		oldShards = append(oldShards, cachedFile{name: fmt.Sprintf("model-%05d-of-00004.safetensors", i), size: 1000 + i})
	}
	for i := 1; i <= 2; i++ {
		newShards = append(newShards, cachedFile{name: fmt.Sprintf("model-%05d-of-00002.safetensors", i), size: 2000 + i})
	}
	tree := newCacheTree(t)
	tree.repo("models--org--Resharded").
		snapshot("revision-old", append(oldShards, config)...).
		snapshot("revision-new", append(newShards, config)...).
		aged("revision-old", time.Now().Add(-time.Hour)).
		main("revision-new")
	tree.repo("models--org--Big-GGUF").
		snapshot("revision-old", cachedFile{name: "Big-Q2_K-00001-of-00002.gguf", size: 2000}, cachedFile{name: "Big-Q2_K-00002-of-00002.gguf", size: 2000}).
		snapshot("revision-new", cachedFile{name: "Big-Q2_K-00001-of-00002.gguf", size: 2100}).
		aged("revision-old", time.Now().Add(-time.Hour)).
		main("revision-new")
	cache := read(t, tree.Root)

	resharded, _ := repoOf(t, cache, "org/Resharded").Current("")
	var named []string
	for _, file := range resharded.Files {
		named = append(named, file.Name)
	}
	want := []string{"config.json", "model-00001-of-00002.safetensors", "model-00002-of-00002.safetensors"}
	if resharded.Revision != "revision-new" || !reflect.DeepEqual(named, want) || !resharded.Whole || resharded.Spread {
		t.Errorf("the re-sharded repository is current as %+v (%v), want %v whole at revision-new", resharded, named, want)
	}

	big, _ := repoOf(t, cache, "org/Big-GGUF").Current("Q2_K")
	if big.Revision != "revision-new" || len(big.Files) != 1 || big.Whole || !big.Spread {
		t.Errorf("the half-updated quant is current as %+v, want one shard at revision-new, not whole, spread", big)
	}
}

// An update that fetched a config and not the weights leaves the weights named
// only by the old snapshot: the current revision names part of the unit, which
// is spread, never whole — a backup of it would keep the config alone.
func TestCurrentIsNotWholeWithoutFilesOnlyAnOlderSnapshotNames(t *testing.T) {
	tree := newCacheTree(t)
	tree.repo("models--org--Weights").
		snapshot("revision-old", cachedFile{name: "config.json", text: `{"v": 1}`}, cachedFile{name: "model.safetensors", size: 4000}).
		snapshot("revision-new", cachedFile{name: "config.json", text: `{"v": 2}`}).
		aged("revision-old", time.Now().Add(-time.Hour)).
		main("revision-new")
	repo := repoOf(t, read(t, tree.Root), "org/Weights")
	if !repo.Complete {
		t.Fatalf("the walk reads the repository incomplete; the case needs it complete")
	}
	current, _ := repo.Current("")
	if current.Whole || !current.Spread || current.Revision != "revision-new" {
		t.Errorf("the half-fetched repository is current as %+v, want it spread, not whole", current)
	}
}
