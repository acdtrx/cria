package remote

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"

	"cria/internal/hubcache"
	"cria/internal/serve"
	"cria/internal/statusdoc"
)

// crashLines is how much of a dead server's log a status carries.
const crashLines = 50

// hasExited is why there is no answer from a server whose process is gone.
const hasExited = "the server has exited"

// The status document: `cria status --json`'s, with the host's facts and each
// server's added ones (docs/specs/REMOTE.md, GET /v1/status). Every key is
// always present but `picks`, and no list is ever null.
type statusDocument struct {
	Cria    string             `json:"cria"`
	Host    hostDocument       `json:"host"`
	Servers []serverDocument   `json:"servers"`
	Broken  []statusdoc.Broken `json:"broken"`
	Router  *statusdoc.Router  `json:"router"`
}

type hostDocument struct {
	Name        string `json:"name"`
	OS          string `json:"os"`
	Arch        string `json:"arch"`
	MemoryBytes int64  `json:"memory_bytes"`
}

type serverDocument struct {
	statusdoc.Server
	BackendVersion string           `json:"backend_version"`
	Client         map[string]any   `json:"client"`
	Busy           string           `json:"busy"`
	BusyDetail     string           `json:"busy_detail"`
	Endpoint       endpointDocument `json:"endpoint"`
	Cache          cacheDocument    `json:"cache"`
	LogTail        string           `json:"log_tail"`
}

type endpointDocument struct {
	Port         int      `json:"port"`
	BasePath     string   `json:"base_path"`
	API          string   `json:"api"`
	Models       []string `json:"models"`
	ModelsDetail string   `json:"models_detail"`
}

type cacheDocument struct {
	Revision string         `json:"revision"`
	Whole    bool           `json:"whole"`
	Files    []fileDocument `json:"files"`
	Detail   string         `json:"detail"`
}

type fileDocument struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	OID   string `json:"oid"`
}

// status observes every server this host records, and the router. Everything is
// asked side by side, so a status costs its slowest question and not the sum of
// them, and the cache is walked once for all of it. The lifecycle observes the
// servers; asked here is only what no other face asks of all of them.
func (l *listener) status() (any, error) {
	listing, err := l.Servers.List()
	if err != nil {
		return nil, err
	}
	cache := sync.OnceValues(l.Cache)

	var observed []serve.Status
	var failure error
	busy := make([]serve.Generation, len(listing.Servers))
	models := make([]serve.ServedModels, len(listing.Servers))
	var router statusdoc.RouterObservation
	var routerFailure error

	var asking sync.WaitGroup
	asking.Go(func() { observed, failure = l.Servers.SnapshotsOver(listing.Servers, cache) })
	asking.Go(func() { router, routerFailure = statusdoc.ObserveRouter(l.Servers) })
	for i, server := range listing.Servers {
		if !server.Live {
			busy[i] = serve.Generation{Busy: serve.BusyUnverifiable, Detail: hasExited}
			models[i] = serve.ServedModels{Detail: hasExited}
			continue
		}
		asking.Go(func() { busy[i] = l.Servers.Generating(server.Record) })
		asking.Go(func() { models[i] = l.Servers.ServedModels(server.Record) })
	}
	asking.Wait()

	// A router record cria refused is reported like any other it refused: every
	// server would otherwise go out of sight over the one this face cannot
	// address.
	var unreadable *serve.BrokenRecord
	if errors.As(routerFailure, &unreadable) {
		listing.Broken, routerFailure = append(listing.Broken, *unreadable), nil
	}
	if err := errors.Join(failure, routerFailure); err != nil {
		return nil, err
	}
	servers := make([]serverDocument, len(observed))
	for i, status := range observed {
		servers[i] = serverOf(status, busy[i], models[i], cache)
	}

	// A machine whose name cannot be read has none: it labels a result, and
	// nothing addresses the host by it.
	name, _ := os.Hostname()
	document := statusDocument{
		Cria:    l.Version,
		Host:    hostDocument{Name: name, OS: runtime.GOOS, Arch: runtime.GOARCH, MemoryBytes: l.MemoryBytes},
		Servers: servers,
		Broken:  statusdoc.BrokenOf(serve.StatusListing{Broken: listing.Broken}),
		Router:  statusdoc.RouterOf(router),
	}
	if document.Router != nil {
		document.Router.LaunchedAt = document.Router.LaunchedAt.UTC()
	}
	return document, nil
}

// serverOf is one server's document: what was observed of it, whether it is busy,
// what it lists, and what the cache holds for it.
func serverOf(status serve.Status, busy serve.Generation, models serve.ServedModels, cache func() (*hubcache.Cache, error)) serverDocument {
	document := serverDocument{
		Server:         statusdoc.ServerOf(status),
		BackendVersion: status.BackendVersion,
		Client:         orEmptyTable(status.Client),
		Busy:           busyWord(busy.Busy),
		BusyDetail:     busy.Detail,
		Endpoint: endpointDocument{
			Port:         status.Port,
			BasePath:     serve.APIPath,
			API:          "openai",
			Models:       orEmpty(models.IDs),
			ModelsDetail: models.Detail,
		},
		Cache: cacheOf(status.Record, cache),
	}
	document.LaunchedAt = document.LaunchedAt.UTC()
	if status.Phase == serve.PhaseExited {
		document.LogTail = crashTail(status.LogPath)
	}
	return document
}

// busyWord is the lifecycle's judgement in this document's words: they are the
// same but for a server that is answering somebody.
func busyWord(busy serve.Busy) string {
	if busy == serve.BusyGenerating {
		return "busy"
	}
	return string(busy)
}

// crashTail is the end of a dead server's log. A log that is gone or cannot be
// read has no last words to give, and the phase beside it already says the
// server died.
func crashTail(path string) string {
	lines, err := serve.LogTail(path, crashLines)
	if err != nil {
		return ""
	}
	return strings.Join(lines, "\n")
}

// cacheOf is what the cache holds for the repo and quant one server was launched
// to serve.
func cacheOf(record serve.Record, cache func() (*hubcache.Cache, error)) cacheDocument {
	read, err := cache()
	if err != nil {
		return cacheDocument{Files: []fileDocument{}, Detail: err.Error()}
	}
	return modelFiles(read, record.Repo, record.Quant)
}

// modelFiles is one model's own files in the cache, as its current revision
// names them, or why cria cannot name them.
func modelFiles(cache *hubcache.Cache, id, quant string) cacheDocument {
	none := func(format string, args ...any) cacheDocument {
		return cacheDocument{Files: []fileDocument{}, Detail: fmt.Sprintf(format, args...)}
	}

	repo, held := cache.Repo(id)
	if !held {
		return none("the cache holds nothing of %s", id)
	}
	label := ""
	switch {
	case quant != "":
		item, held := repo.Item(quant)
		if !held {
			return none("the cache holds no whole file of %s:%s", id, quant)
		}
		label = item.Label
	case repo.Kind == hubcache.KindGGUF:
		return none("%s holds GGUF files and no quant is named, so cria cannot tell which of them is served", id)
	}
	unit, held := repo.Current(label)
	if !held || len(unit.Files) == 0 {
		return none("the cache holds no whole file of %s", id)
	}

	document := cacheDocument{Revision: unit.Revision, Whole: unit.Whole, Files: make([]fileDocument, 0, len(unit.Files))}
	for _, file := range unit.Files {
		document.Files = append(document.Files, fileDocument{Name: file.Name, Bytes: file.Bytes, OID: repo.BlobName(file)})
	}
	return document
}

// orEmpty is a list a document may hold: a coordinator iterates `[]` and
// crashes on `null`.
func orEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// orEmptyTable is a client table a document may hold: an entry that declares
// none has an empty one.
func orEmptyTable(table map[string]any) map[string]any {
	if table == nil {
		return map[string]any{}
	}
	return table
}
