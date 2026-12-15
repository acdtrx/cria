package hubcache

import (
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
