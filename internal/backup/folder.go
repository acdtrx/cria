package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"cria/internal/format"
	"cria/internal/hubcache"
)

// readRepo reads one repository folder: its manifest, whether the files the
// manifest records are there, and what that makes each of its items. kept is
// false for a folder that holds nothing of a backup — no manifest and no
// finished copies — which is not a repository cria has anything to say about.
//
// Whatever goes wrong inside the folder — a manifest that cannot be read, a
// subfolder that cannot be listed, a file the share will not stat — is the
// repository's Err: one bad folder costs only itself (docs/specs/BACKUP.md).
func readRepo(dir, name string, repoType hubcache.RepoType, id string) (Repo, bool) {
	repo := Repo{Dir: dir, ID: id, Type: repoType, Kind: hubcache.KindOther}

	m, fromPrev, err := loadManifest(dir, name)
	if errors.Is(err, errNoManifest) {
		return Repo{}, false
	}
	bytes, sizeErr := diskBytes(dir)
	repo.Bytes = bytes
	switch {
	case err != nil:
		repo.Err = err
		return repo, true
	case sizeErr != nil:
		repo.Err = sizeErr
		return repo, true
	}
	repo.FromPrev = fromPrev

	records, err := checkRecords(dir, m.records)
	if err != nil {
		repo.Err = err
		return repo, true
	}
	repo.Items, repo.Kind = items(dir, m.main(), records)
	return repo, true
}

// errNoManifest is a folder with neither a manifest nor finished copies.
var errNoManifest = errors.New("no manifest")

// loadManifest reads the repository's manifest, falling back to its second copy
// when the first cannot be read. A folder that holds finished copies and no
// readable manifest is reported, never treated as empty: the manifest is the
// only record of what those files are (docs/specs/BACKUP.md).
func loadManifest(dir, name string) (*manifest, bool, error) {
	first, firstErr := readManifestFile(filepath.Join(dir, manifestName), name)
	if firstErr == nil {
		return first, false, nil
	}
	prev, prevErr := readManifestFile(filepath.Join(dir, manifestPrevName), name)
	if prevErr == nil {
		return prev, true, nil
	}

	missing := errors.Is(firstErr, fs.ErrNotExist) && errors.Is(prevErr, fs.ErrNotExist)
	if missing {
		_, err := os.Lstat(filepath.Join(dir, filesDir))
		switch {
		case err == nil:
			return nil, false, fmt.Errorf("it holds %s/ and no %s", filesDir, manifestName)
		case !errors.Is(err, fs.ErrNotExist):
			return nil, false, fmt.Errorf("cannot look at %s/: %w", filesDir, err)
		}
		return nil, false, errNoManifest
	}
	return nil, false, fmt.Errorf("%s: %v; %s: %v", manifestName, unreadable(firstErr), manifestPrevName, unreadable(prevErr))
}

// readManifestFile reads and parses one of the two manifest files. A manifest
// that is a link is not one cria wrote, and is not followed.
func readManifestFile(path, name string) (*manifest, error) {
	info, err := os.Lstat(path)
	switch {
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular():
		return nil, errors.New("it is not a plain file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseManifest(data, name)
}

// unreadable says why a manifest file did not answer, briefly.
func unreadable(err error) string {
	if errors.Is(err, fs.ErrNotExist) {
		return "missing"
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err.Error()
	}
	return err.Error()
}

// checkRecords turns the manifest's records into what a reader is told: each
// with the reason it does not count as a copy, if it does not. A file several
// records point at is looked at once.
func checkRecords(dir string, found []record) ([]keptRecord, error) {
	sizes := map[string]int64{}
	present := map[string]bool{}
	linked := map[string]bool{}
	kept := make([]keptRecord, 0, len(found))
	for at, r := range found {
		if _, looked := present[r.location]; !looked && r.malformed == "" {
			path, err := underRepo(dir, r.location)
			var info fs.FileInfo
			if err == nil {
				info, err = os.Lstat(path)
			}
			switch {
			case err == nil && info.Mode().IsRegular():
				present[r.location], sizes[r.location] = true, info.Size()
			case errors.Is(err, errThroughLink):
				present[r.location], linked[r.location] = false, true
			case err == nil, errors.Is(err, fs.ErrNotExist):
				present[r.location] = false
			default:
				return nil, fmt.Errorf("cannot look at %s: %w", filepath.Join(dir, r.location), err)
			}
		}
		kept = append(kept, keptRecord{rev: r.rev, at: at, Record: Record{
			Path:     r.path,
			Size:     r.size,
			SHA256:   r.sha256,
			Location: r.location,
			Blob:     r.blob,
			Verified: r.verified,
			Problem:  problem(r, present[r.location], linked[r.location], sizes[r.location]),
		}})
	}
	return kept, nil
}

// keptRecord is a record, the revision it belongs to, and where it stands in
// the manifest's files list.
type keptRecord struct {
	rev string
	at  int
	Record
}

// problem is why a record does not count as a copy (docs/specs/BACKUP.md): its
// file is not there, has another size, or was never read back — or the record
// itself is not one a writer would produce, or says the bytes it holds were
// already damaged when they were copied.
func problem(r record, present, linked bool, size int64) string {
	switch {
	case r.malformed != "":
		return "its " + r.malformed + " is not one a backup writes"
	case r.damaged:
		return "damaged: the cache file it was copied from did not match its own hash"
	case linked:
		return "its file " + errThroughLink.Error()
	case !present:
		return "its file is missing"
	case size != r.size:
		return fmt.Sprintf("its file is %s, the record says %s", format.Bytes(size), format.Bytes(r.size))
	case r.verified.IsZero():
		return "it was never read back"
	}
	return ""
}

// items groups a repository's records into the units the cache view selects:
// one per quant when the paths hold GGUF files — the same names read by the
// same rule the cache's are — and otherwise the repository whole. Files of a
// GGUF repository that belong to no quant (a README, the repo's config) sit in
// no item: they are restored with nothing and deleted with the repository
// whole.
func items(dir, main string, records []keptRecord) ([]Item, hubcache.Kind) {
	paths := make([]string, len(records))
	for i, r := range records {
		paths[i] = r.Path
	}
	if hubcache.KindOf(paths, "") == hubcache.KindGGUF {
		byLabel := map[string][]keptRecord{}
		for _, r := range records {
			if label, ok := hubcache.GGUFItem(r.Path); ok {
				byLabel[label] = append(byLabel[label], r)
			}
		}
		labels := make([]string, 0, len(byLabel))
		for label := range byLabel {
			labels = append(labels, label)
		}
		sort.Strings(labels)
		grouped := make([]Item, 0, len(labels))
		for _, label := range labels {
			grouped = append(grouped, item(label, main, byLabel[label]))
		}
		return grouped, hubcache.KindGGUF
	}

	if len(records) == 0 {
		return nil, hubcache.KindOther
	}
	whole := item("", main, records)
	return []Item{whole}, wholeKind(dir, whole.Current)
}

// wholeKind is what a repository that holds no GGUF file is, judged off its
// current copy the way the walk judges a cached one: its config.json says
// whether it is an MLX quantization.
func wholeKind(dir string, current Copy) hubcache.Kind {
	names := make([]string, len(current.Records))
	config := ""
	for i, r := range current.Records {
		names[i] = r.Path
		if r.Path == "config.json" && r.Counts() {
			config = filepath.Join(dir, filepath.FromSlash(r.Location))
		}
	}
	return hubcache.KindOf(names, config)
}

// item is one unit's records split into its copies, one per revision, and the
// current one picked by the spec's rule: the revision the manifest's refs/main
// names when it holds the item, else the most recently verified revision that
// does (docs/specs/BACKUP.md, What a row is). The rest are older copies.
//
// Two revisions verified at the same second are normal, not rare: a record
// whose content was already in the folder takes the stamp of the record it
// points at. The tie goes to the revision written later in the manifest's files
// list — both writers append, so later is newer.
func item(label, main string, records []keptRecord) Item {
	byRev := map[string][]Record{}
	written := map[string]int{}
	for _, r := range records {
		byRev[r.rev] = append(byRev[r.rev], r.Record)
		written[r.rev] = max(written[r.rev], r.at)
	}
	copies := make([]Copy, 0, len(byRev))
	for rev, held := range byRev {
		copies = append(copies, newCopy(rev, held))
	}
	sort.Slice(copies, func(i, j int) bool {
		if copies[i].Revision == main || copies[j].Revision == main {
			return copies[i].Revision == main
		}
		newestI, newestJ := lastVerified(copies[i]), lastVerified(copies[j])
		if !newestI.Equal(newestJ) {
			return newestI.After(newestJ)
		}
		return written[copies[i].Revision] > written[copies[j].Revision]
	})
	return Item{Label: label, Current: copies[0], Older: copies[1:]}
}

// newCopy is one revision's records of an item.
func newCopy(rev string, records []Record) Copy {
	sort.Slice(records, func(i, j int) bool { return records[i].Path < records[j].Path })
	held := Copy{Revision: rev, Records: records, Complete: true}

	located := map[string]bool{}
	names := make([]string, len(records))
	for i, r := range records {
		names[i] = r.Path
		if r.Location != "" && !located[r.Location] {
			located[r.Location] = true
			held.Bytes += r.Size
		}
		if !r.Counts() {
			held.Complete = false
		}
	}
	held.Complete = held.Complete && hubcache.SeriesComplete(names)

	if !slices.ContainsFunc(records, func(r Record) bool { return r.Verified.IsZero() }) {
		held.Verified = records[0].Verified
		for _, r := range records {
			if r.Verified.Before(held.Verified) {
				held.Verified = r.Verified
			}
		}
	}
	return held
}

// lastVerified is the most recent verification among a copy's records: how the
// copies of an item are ordered when refs/main holds none of them.
func lastVerified(held Copy) time.Time {
	var at time.Time
	for _, r := range held.Records {
		if r.Verified.After(at) {
			at = r.Verified
		}
	}
	return at
}

// diskBytes is what a repository folder occupies under files/ and partial/ —
// the finished copies and the ones in progress — every regular file once, the
// number du would report for them.
func diskBytes(dir string) (int64, error) {
	var total int64
	for _, sub := range []string{filesDir, partialDir} {
		err := filepath.WalkDir(filepath.Join(dir, sub), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) && path == filepath.Join(dir, sub) {
					return filepath.SkipDir
				}
				return err
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			total += info.Size()
			return nil
		})
		if err != nil {
			return 0, fmt.Errorf("cannot measure %s: %w", strings.TrimSuffix(dir, "/"), err)
		}
	}
	return total, nil
}
