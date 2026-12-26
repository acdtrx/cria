package remote

import (
	"errors"
	"io/fs"
	"maps"

	"cria/internal/config"
	"cria/internal/hubcache"
	"cria/internal/picks"
)

// The entries document: what the config tree declares, and how much of it is in
// the cache (docs/specs/REMOTE.md, GET /v1/entries). No list in it is ever null.
type entriesDocument struct {
	Entries []entryDocument       `json:"entries"`
	Broken  []brokenEntryDocument `json:"broken"`
}

type entryDocument struct {
	ID      string           `json:"id"`
	Name    string           `json:"name"`
	Backend string           `json:"backend"`
	Repo    string           `json:"repo"`
	Quant   string           `json:"quant"`
	Host    string           `json:"host"`
	Port    int              `json:"port"`
	Args    []string         `json:"args"`
	Program string           `json:"program"`
	Client  map[string]any   `json:"client"`
	Choices []choiceDocument `json:"choices"`
	Models  []modelDocument  `json:"models"`
}

type choiceDocument struct {
	Name    string           `json:"name"`
	Default string           `json:"default"`
	Pick    string           `json:"pick"`
	Options []optionDocument `json:"options"`
}

type optionDocument struct {
	Name    string         `json:"name"`
	Repo    string         `json:"repo"`
	Quant   string         `json:"quant"`
	Args    []string       `json:"args"`
	Program string         `json:"program"`
	Client  map[string]any `json:"client"`
}

type modelDocument struct {
	Repo   string `json:"repo"`
	Quant  string `json:"quant"`
	Cached bool   `json:"cached"`
	Bytes  int64  `json:"bytes"`
}

type brokenEntryDocument struct {
	Entry string `json:"entry"`
	Path  string `json:"path"`
	Error string `json:"error"`
}

// entries reads the tree, the picks and the cache. A cache that cannot be read
// fails the answer: every row of it says whether a model is there, and "no" for
// all of them would be a plausible lie.
func (l *listener) entries() (any, error) {
	tree, err := l.tree()
	if err != nil {
		return nil, err
	}
	cache, err := l.Cache()
	if err != nil {
		return nil, err
	}
	// A store cria cannot read answers with the config defaults, which are then
	// what a start naming nothing takes.
	stored, _ := l.Picks()

	document := entriesDocument{
		Entries: make([]entryDocument, 0, len(tree.Entries)),
		Broken:  make([]brokenEntryDocument, 0, len(tree.Broken)),
	}
	for _, entry := range tree.Entries {
		described, err := entryOf(entry, stored[entry.ID], cache)
		if err != nil {
			return nil, err
		}
		document.Entries = append(document.Entries, described)
	}
	for _, broken := range tree.Broken {
		document.Broken = append(document.Broken, brokenEntryDocument{Entry: broken.ID, Path: broken.Path, Error: broken.Err.Error()})
	}
	return document, nil
}

// tree reads the config tree. One that cria refused is the author's to fix, and
// its error names the file and the key; one the filesystem would not hand over
// is a failure of this host's.
func (l *listener) tree() (*config.Tree, error) {
	tree, err := l.Tree()
	var unreadable *fs.PathError
	if err != nil && !errors.As(err, &unreadable) {
		return nil, refusal{configBroken, err.Error()}
	}
	return tree, err
}

func entryOf(entry config.Entry, stored config.Selection, cache *hubcache.Cache) (entryDocument, error) {
	picked, err := picks.Merge(entry, stored, nil)
	if err != nil {
		return entryDocument{}, err
	}
	models, err := modelsOf(entry, cache)
	if err != nil {
		return entryDocument{}, err
	}
	document := entryDocument{
		ID:      entry.ID,
		Name:    entry.Name,
		Backend: string(entry.Backend),
		Repo:    entry.Repo,
		Quant:   entry.Quant,
		Host:    entry.Host,
		Port:    entry.Port,
		Args:    orEmpty(entry.Args),
		Program: entry.Program,
		Client:  orEmptyTable(entry.Client),
		Choices: make([]choiceDocument, 0, len(entry.Choices)),
		Models:  models,
	}
	defaults := config.DefaultSelection(entry)
	for _, choice := range entry.Choices {
		described := choiceDocument{
			Name:    choice.Name,
			Default: defaults[choice.Name],
			Pick:    picked[choice.Name],
			Options: make([]optionDocument, 0, len(choice.Options)),
		}
		for _, option := range choice.Options {
			described.Options = append(described.Options, optionDocument{
				Name: option.Name, Repo: option.Repo, Quant: option.Quant, Args: orEmpty(option.Args), Program: option.Program, Client: orEmptyTable(option.Client),
			})
		}
		document.Choices = append(document.Choices, described)
	}
	return document, nil
}

// modelsOf is every model some combination of an entry's options resolves to,
// each once, in the order the file declares them. Only the choices that replace
// a repo or a quant are combined; the tree lets one choice replace each, so the
// combinations stay few however many choices an entry has.
func modelsOf(entry config.Entry, cache *hubcache.Cache) ([]modelDocument, error) {
	selections := []config.Selection{config.DefaultSelection(entry)}
	for _, choice := range entry.Choices {
		if !replacesModel(choice) {
			continue
		}
		var combined []config.Selection
		for _, selection := range selections {
			for _, option := range choice.Options {
				next := maps.Clone(selection)
				next[choice.Name] = option.Name
				combined = append(combined, next)
			}
		}
		selections = combined
	}

	models := make([]modelDocument, 0, len(selections))
	seen := map[[2]string]bool{}
	for _, selection := range selections {
		launch, err := config.Resolve(entry, selection)
		if err != nil {
			return nil, err
		}
		model := [2]string{launch.Repo, launch.Quant}
		if seen[model] {
			continue
		}
		seen[model] = true
		// The size is of the files a status lists, not what a presence counts: that
		// is a download's progress, with whatever else the repo is receiving in it.
		var bytes int64
		for _, file := range modelFiles(cache, launch.Repo, launch.Quant).Files {
			bytes += file.Bytes
		}
		models = append(models, modelDocument{Repo: launch.Repo, Quant: launch.Quant, Cached: presenceOf(cache, entry, launch).Cached, Bytes: bytes})
	}
	return models, nil
}

// presenceOf is how much of the model one launch of an entry serves is in the
// cache: what `cached` says of it, and what decides whether a start may go ahead.
func presenceOf(cache *hubcache.Cache, entry config.Entry, launch config.Launch) hubcache.Presence {
	return cache.Presence(config.Entry{ID: entry.ID, Backend: entry.Backend, Repo: launch.Repo, Quant: launch.Quant})
}

// replacesModel reports whether picking along a choice can change what is served.
func replacesModel(choice config.Choice) bool {
	for _, option := range choice.Options {
		if option.Repo != "" || option.Quant != "" {
			return true
		}
	}
	return false
}
