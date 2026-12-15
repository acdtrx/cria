package cli

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"strings"

	"cria/internal/backup"
	"cria/internal/format"
	"cria/internal/hubcache"
)

// backupSynopsis is the command line this subcommand refuses back at.
const backupSynopsis = "cria backup"

// configFile is where the tree-wide settings live, named only to say where
// backup_dir is set (docs/specs/CONFIG.md).
const configFile = "config.toml"

// backup runs a bare `cria backup`: whether the backup folder is usable, and one
// line per item — in the cache, in the backup or in both — with its size and when
// its copy was verified; older copies and incomplete ones are listed as such
// (docs/specs/CLI.md). It reports and changes nothing.
//
// The exit code is about the folder, by `cria list`'s rule: a folder that could
// be read exits zero however little it holds, and one repository whose manifest
// cannot be read is listed with its reason rather than costing the listing its
// code. backup_dir unset or a folder that is not usable exits 1, naming which.
func (a *app) backup(args []string) int {
	if len(args) > 0 {
		return a.usage("backup: no such verb %q; usage: %s", args[0], backupSynopsis)
	}

	tree, err := a.tree()
	if err != nil {
		return a.fail("backup: %v", err)
	}
	dir := tree.Settings.BackupDir
	if dir == "" {
		return a.fail("backup: backup_dir is not set in %s; set it to the absolute path of a folder on another disk (`cria docs` lists the key)",
			filepath.Join(tree.Root, configFile))
	}
	root, err := a.cacheRoot()
	if err != nil {
		return a.fail("backup: %v", err)
	}

	folder, err := backup.Read(context.Background(), dir, root, a.backupDisk)
	var unusable *backup.UnusableError
	if errors.As(err, &unusable) {
		return a.fail("backup: %v; %s", unusable, unusable.Remedy())
	}
	if err != nil {
		return a.fail("backup: %v", err)
	}

	// The cache is the other half of "where is it", and an unreadable one costs
	// the listing only that half: what the folder holds is still the answer.
	cache, err := a.readCache(root)
	if err != nil {
		a.note("cannot read the hub cache, so nothing is listed as in it: %v", err)
		cache = &hubcache.Cache{Root: root}
	}

	a.printf("backup folder %s: %s held, %s free\n", folder.Dir, format.Bytes(folder.Bytes), format.Bytes(folder.Free))
	for _, line := range aligned(backupRows(folder, cache)) {
		a.printf("%s\n", line)
	}
	return exitOK
}

// backupRows is the listing: every repository either place holds, in id order,
// each of its units on its own lines.
func backupRows(folder *backup.Folder, cache *hubcache.Cache) [][]string {
	type place struct {
		cached *hubcache.Repo
		kept   *backup.Repo
	}
	type key struct {
		id       string
		repoType hubcache.RepoType
	}
	places := map[key]*place{}
	at := func(id string, repoType hubcache.RepoType) *place {
		k := key{id, repoType}
		if places[k] == nil {
			places[k] = &place{}
		}
		return places[k]
	}
	for i := range cache.Repos {
		at(cache.Repos[i].ID, cache.Repos[i].Type).cached = &cache.Repos[i]
	}
	for i := range folder.Repos {
		at(folder.Repos[i].ID, folder.Repos[i].Type).kept = &folder.Repos[i]
	}
	keys := make([]key, 0, len(places))
	for k := range places {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].id != keys[j].id {
			return keys[i].id < keys[j].id
		}
		return keys[i].repoType < keys[j].repoType
	})

	var rows [][]string
	for _, k := range keys {
		rows = append(rows, repoRows(folder, places[k].cached, places[k].kept)...)
	}
	return rows
}

// repoRows is one repository's lines: a line per unit, where the cache holds it
// with a verified copy in the folder the two being one line ("both"), and every
// copy the folder holds besides on a line of its own.
func repoRows(folder *backup.Folder, cached *hubcache.Repo, kept *backup.Repo) [][]string {
	if kept != nil && kept.Err != nil {
		var rows [][]string
		if cached != nil {
			for _, unit := range cacheUnits(cached) {
				rows = append(rows, cacheRow(cached, unit))
			}
		}
		return append(rows, []string{unitRef(kept.ID, kept.Type, ""), "-", "backup", "unreadable: " + kept.Err.Error()})
	}

	labels := map[string]bool{}
	var cachedUnits map[string]cacheUnit
	if cached != nil {
		cachedUnits = map[string]cacheUnit{}
		for _, unit := range cacheUnits(cached) {
			cachedUnits[unit.label] = unit
			labels[unit.label] = true
		}
	}
	var keptItems map[string]*backup.Item
	if kept != nil {
		keptItems = map[string]*backup.Item{}
		for i := range kept.Items {
			keptItems[kept.Items[i].Label] = &kept.Items[i]
			labels[kept.Items[i].Label] = true
		}
	}
	ordered := make([]string, 0, len(labels))
	for label := range labels {
		ordered = append(ordered, label)
	}
	sort.Strings(ordered)

	var rows [][]string
	if kept != nil && len(kept.Items) == 0 {
		// A first backup that has not finished a file yet: a manifest with no
		// records, and what partial/ holds on disk.
		rows = append(rows, []string{unitRef(kept.ID, kept.Type, ""), format.Bytes(kept.Bytes), "backup", "no finished copies"})
	}
	for _, label := range ordered {
		unit, inCache := cachedUnits[label]
		item, inBackup := keptItems[label]

		matched := ""
		if inCache {
			if held, backed := folder.CopyOf(cached, label, unit.files); backed {
				matched = held.Revision
				rows = append(rows, []string{unitRef(cached.ID, cached.Type, label), format.Bytes(unit.bytes), "both", verifiedWords(held)})
			} else {
				rows = append(rows, cacheRow(cached, unit))
			}
		}
		if !inBackup {
			continue
		}
		for i, held := range item.Copies() {
			if held.Revision == matched {
				continue
			}
			note := verifiedWords(held)
			if i > 0 {
				note = "older copy " + shortRevision(held.Revision) + ", " + note
			}
			rows = append(rows, []string{unitRef(kept.ID, kept.Type, label), format.Bytes(held.Bytes), "backup", note})
		}
	}
	return rows
}

// cacheUnit is one thing the cache view selects: a GGUF quant, or a repository
// whole (docs/specs/CACHE.md).
type cacheUnit struct {
	label    string
	files    []hubcache.File
	bytes    int64
	complete bool
}

// cacheUnits lists a cached repository's units the way the cache view does.
func cacheUnits(repo *hubcache.Repo) []cacheUnit {
	if repo.Kind != hubcache.KindGGUF {
		if len(repo.Files) == 0 {
			return nil
		}
		return []cacheUnit{{files: repo.Files, bytes: repo.Bytes, complete: repo.Complete}}
	}
	units := make([]cacheUnit, 0, len(repo.Items))
	for _, item := range repo.Items {
		units = append(units, cacheUnit{label: item.Label, files: item.Files, bytes: item.Bytes, complete: item.Complete})
	}
	return units
}

// cacheRow is a unit the cache holds with no verified copy in the folder.
func cacheRow(repo *hubcache.Repo, unit cacheUnit) []string {
	note := "no verified copy in the backup"
	if !unit.complete {
		note = "incomplete in the cache"
	}
	return []string{unitRef(repo.ID, repo.Type, unit.label), format.Bytes(unit.bytes), "cache", note}
}

// verifiedWords is what a copy's line says about it: when it was verified, or
// why it does not count.
func verifiedWords(held backup.Copy) string {
	if held.Complete {
		return "verified " + held.Verified.Local().Format("2006-01-02")
	}
	for _, r := range held.Records {
		if !r.Counts() {
			return "incomplete: " + r.Path + ": " + r.Problem
		}
	}
	return "incomplete: some of its shards are not in the backup"
}

// unitRef spells a unit the way an entry spells its model — repo:quant — with
// the Hub namespace in front where it is not a model, as the Hub's own URLs
// spell it.
func unitRef(id string, repoType hubcache.RepoType, label string) string {
	if repoType != hubcache.RepoModel {
		id = string(repoType) + "s/" + id
	}
	return format.HubReference(id, label)
}

// shortRevision is a revision at the length people read commits at.
func shortRevision(revision string) string {
	if len(revision) > 8 {
		return revision[:8]
	}
	return strings.TrimSpace(revision)
}
