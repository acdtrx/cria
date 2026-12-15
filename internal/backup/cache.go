package backup

import (
	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/hubcache"
)

// The questions the cache side asks of the folder. A cached unit and a backed-up
// one are the same thing when they are the same repository, the same label and
// the same revision, and every file the cache holds of it is recorded there at
// its size: a path's content at a revision is fixed by the revision, so nothing
// has to be hashed to know two copies hold the same bytes.

// CopyOf is the folder's complete, verified copy of one cached unit — a quant,
// or a repository that is one unit — at the revision the cache holds it current
// in. It is what marks a cache row backed up, what makes a listing say "both",
// and what says a delete in the cache leaves a copy behind (docs/specs/CACHE.md):
// one rule for all of them. The cache must hold the unit complete, as only a
// complete item is backed up (docs/specs/BACKUP.md); a unit whose files are
// current in different revisions has no such copy either, as the cache does not
// hold it whole at any one of them.
func (f *Folder) CopyOf(repo *hubcache.Repo, label string) (Copy, bool) {
	if f == nil {
		return Copy{}, false
	}
	files, complete, found := repo.Unit(label)
	if !found || !complete || len(files) == 0 {
		return Copy{}, false
	}
	revision, whole := repo.CurrentRevision(files)
	if !whole {
		return Copy{}, false
	}
	return f.CopyAt(repo.ID, repo.Type, label, revision, files)
}

// CopyAt is the folder's complete, verified copy of a unit at one revision that
// holds every one of the given files at its size.
func (f *Folder) CopyAt(id string, repoType hubcache.RepoType, label, revision string, files []hubcache.File) (Copy, bool) {
	if f == nil {
		return Copy{}, false
	}
	held, found := f.Repo(id, repoType)
	if !found || held.Err != nil {
		return Copy{}, false
	}
	unit, found := held.Item(label)
	if !found {
		return Copy{}, false
	}
	for _, kept := range unit.Copies() {
		if kept.Revision == revision && kept.Complete && holdsAll(kept, files) {
			return kept, true
		}
	}
	return Copy{}, false
}

// holdsAll reports whether a copy records every one of the cached files, under
// its name and at its size.
func holdsAll(kept Copy, files []hubcache.File) bool {
	recorded := map[string]int64{}
	for _, r := range kept.Records {
		recorded[r.Path] = r.Size
	}
	for _, file := range files {
		if size, ok := recorded[file.Name]; !ok || size != file.Bytes {
			return false
		}
	}
	return true
}

// Holds answers, for one config entry, whether the folder has a complete,
// verified copy of the model starting it would serve — the entry list's
// "restore first" mark (docs/specs/TUI.md). The rule for what the entry's model
// is follows the cache's own presence rule: the engine says whether its
// reference takes a quant, and a GGUF repository named without one is served by
// whichever quant the server picks, so any whole one answers.
func (f *Folder) Holds(entry config.Entry) bool {
	if f == nil {
		return false
	}
	repo, found := f.Repo(entry.Repo, hubcache.RepoModel)
	if !found || repo.Err != nil {
		return false
	}
	served, err := engine.For(entry.Backend)
	if err != nil {
		// A backend no engine claims names no model cria can resolve.
		return false
	}
	if served.TakesQuant() && (entry.Quant != "" || repo.Kind == hubcache.KindGGUF) {
		if entry.Quant == "" {
			for _, unit := range repo.Items {
				if unit.Current.Complete {
					return true
				}
			}
			return false
		}
		labels := make([]string, len(repo.Items))
		for i := range repo.Items {
			labels[i] = repo.Items[i].Label
		}
		match, found := hubcache.MatchQuant(labels, entry.Quant)
		return found && repo.Items[match].Current.Complete
	}
	whole, found := repo.Item("")
	return found && whole.Current.Complete
}
