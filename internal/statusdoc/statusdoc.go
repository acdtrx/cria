// Package statusdoc is the JSON a host's servers are reported in: the document
// `cria status --json` prints, and the one `cria remote` answers a status with
// after adding its own keys (docs/specs/SERVE.md, docs/specs/REMOTE.md). It is
// the one place a snapshot is spelled as that document, so the two faces cannot
// drift apart.
package statusdoc

import (
	"time"

	"cria/internal/serve"
)

// The `cria status --json` document is a projection, not a marshalled snapshot.
// A record also carries the process identity `ps` handed back at launch — cria's
// own bookkeeping, meaningless to a script and unstable in shape — and a
// document built by marshalling the snapshot struct would publish it and would
// change every time the internals do.
//
// So the field names below are the machine contract (docs/specs/CLI.md): every
// one of them is always present, so a script never has to tell "absent" from
// "zero", and none of them is dropped when empty.
//
// `picks` is the one field that is absent rather than empty, because absent is
// what it means: a flat entry has no combination at all, where `{}` would read
// as an entry with axes and nothing picked on them — a state that cannot exist.
// The record spells it the same way (docs/specs/SERVE.md).
//
// `router` is the one field whose value may be null, and null is what it means:
// this host has no router record at all. A router is one per host rather than a
// list, so an empty list would deny the shape, and a zeroed object would read as
// a router with pid 0 (docs/specs/SERVE.md, The router).
type Document struct {
	Servers []Server `json:"servers"`
	Broken  []Broken `json:"broken"`
	Router  *Router  `json:"router"` // null when cria holds no record of a router here
}

type Server struct {
	Entry         string            `json:"entry"`
	Backend       string            `json:"backend"`
	Repo          string            `json:"repo"`
	Quant         string            `json:"quant"`
	Picks         map[string]string `json:"picks,omitempty"` // choice → picked option; absent for a flat entry
	Host          string            `json:"host"`
	Port          int               `json:"port"`
	PID           int               `json:"pid"`
	Phase         string            `json:"phase"`
	UptimeSeconds float64           `json:"uptime_seconds"`
	RSSBytes      int64             `json:"rss_bytes"`
	CPUPercent    float64           `json:"cpu_percent"`
	Health        Health            `json:"health"`
	Progress      Progress          `json:"progress"`
	Command       []string          `json:"command"`
	Log           string            `json:"log"`
	LaunchedAt    time.Time         `json:"launched_at"`
}

type Health struct {
	URL    string `json:"url"`
	Green  bool   `json:"green"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

type Progress struct {
	Bytes  int64  `json:"bytes"`
	Total  int64  `json:"total"`
	Known  bool   `json:"known"`
	Reason string `json:"reason"`
}

type Broken struct {
	Entry string `json:"entry"`
	Path  string `json:"path"`
	Error string `json:"error"`
}

// The router's own document. It carries the same server facts an entry's does,
// with the preset it serves from where a model reference stands — a record says
// what its server was started to serve, and the router's answer is a file
// (docs/specs/SERVE.md).
//
// `models` is what the running router said it holds, and `models_detail` is why
// it said nothing — a router still coming up has nothing to answer with yet, and
// that is a fact to report rather than an error. Each model carries the router's
// own word for what it is doing; `phase` is cria's vocabulary for that word and
// is empty where cria's has none, which is normal for half the states a router
// publishes.
type Router struct {
	Entry         string        `json:"entry"`
	Backend       string        `json:"backend"`
	Preset        string        `json:"preset"`
	Host          string        `json:"host"`
	Port          int           `json:"port"`
	PID           int           `json:"pid"`
	Phase         string        `json:"phase"`
	UptimeSeconds float64       `json:"uptime_seconds"`
	RSSBytes      int64         `json:"rss_bytes"`
	CPUPercent    float64       `json:"cpu_percent"`
	Health        Health        `json:"health"`
	Models        []RouterModel `json:"models"`
	ModelsDetail  string        `json:"models_detail"`
	Command       []string      `json:"command"`
	Log           string        `json:"log"`
	LaunchedAt    time.Time     `json:"launched_at"`
}

type RouterModel struct {
	Model   string   `json:"model"`
	Aliases []string `json:"aliases"`
	State   string   `json:"state"`
	Phase   string   `json:"phase"`
}

// Of projects one listing into the document. Both lists are allocated empty
// rather than left nil: `servers: []` is what a script iterates, and
// `servers: null` is what it crashes on.
func Of(listing serve.StatusListing, router RouterObservation) Document {
	document := Document{
		Servers: make([]Server, 0, len(listing.Servers)),
		Broken:  BrokenOf(listing),
		Router:  RouterOf(router),
	}
	for _, status := range listing.Servers {
		document.Servers = append(document.Servers, ServerOf(status))
	}
	return document
}

// ServerOf projects one observed server.
func ServerOf(status serve.Status) Server {
	return Server{
		Entry:         status.EntryID,
		Backend:       string(status.Backend),
		Repo:          status.Repo,
		Quant:         status.Quant,
		Picks:         status.Selection,
		Host:          status.Host,
		Port:          status.Port,
		PID:           status.PID,
		Phase:         string(status.Phase),
		UptimeSeconds: status.Uptime.Round(time.Millisecond).Seconds(),
		RSSBytes:      status.Stats.RSSBytes,
		CPUPercent:    status.Stats.CPUPercent,
		Health:        healthOf(status.Health),
		Progress: Progress{
			Bytes:  status.Progress.Bytes,
			Total:  status.Progress.Total,
			Known:  status.Progress.Known,
			Reason: status.Progress.Reason,
		},
		Command:    status.Command,
		Log:        status.LogPath,
		LaunchedAt: status.LaunchedAt,
	}
}

// BrokenOf projects the records cria refused.
func BrokenOf(listing serve.StatusListing) []Broken {
	broken := make([]Broken, 0, len(listing.Broken))
	for _, record := range listing.Broken {
		broken = append(broken, Broken{
			Entry: record.EntryID,
			Path:  record.Path,
			Error: record.Err.Error(),
		})
	}
	return broken
}

func healthOf(health serve.Health) Health {
	return Health{URL: health.URL, Green: health.Green, Status: health.Status, Detail: health.Detail}
}

// RouterOf projects the router observation, or nothing at all when this host
// holds no router record. The model list is allocated empty for the same
// reason the server list is: a script iterates it, whatever the router answered.
func RouterOf(router RouterObservation) *Router {
	if !router.Found {
		return nil
	}

	status := router.Status
	document := Router{
		Entry:         status.EntryID,
		Backend:       string(status.Backend),
		Preset:        status.Preset,
		Host:          status.Host,
		Port:          status.Port,
		PID:           status.PID,
		Phase:         string(status.Phase),
		UptimeSeconds: status.Uptime.Round(time.Millisecond).Seconds(),
		RSSBytes:      status.Stats.RSSBytes,
		CPUPercent:    status.Stats.CPUPercent,
		Health:        healthOf(status.Health),
		Models:        make([]RouterModel, 0, len(router.Children.Children)),
		ModelsDetail:  router.Children.Detail,
		Command:       status.Command,
		Log:           status.LogPath,
		LaunchedAt:    status.LaunchedAt,
	}
	for _, child := range router.Children.Children {
		aliases := child.Aliases
		if aliases == nil {
			aliases = []string{}
		}
		document.Models = append(document.Models, RouterModel{
			Model:   child.Model,
			Aliases: aliases,
			State:   child.State,
			Phase:   string(child.Phase),
		})
	}
	return &document
}

// RouterObservation is this host's router as a status reports it: the
// supervisor's own observation and what it says it holds. Found is false when
// cria holds no record of a router here — the ordinary state of a host that runs
// one server per entry.
type RouterObservation struct {
	Found    bool
	Status   serve.Status
	Children serve.RouterChildren
}

// RouterManager is the part of the lifecycle an observation of the router needs.
type RouterManager interface {
	RouterServer() (serve.Server, bool, error)
	RouterSnapshot(record serve.Record) (serve.Status, error)
	RouterChildren(record serve.Record) serve.RouterChildren
}

// ObserveRouter takes that observation, in the order `cria router status` takes
// it: the record, then one look at the process and its port, and the
// models only from a router that is still there — an exited record is a crash
// report, and there is nothing to ask it.
func ObserveRouter(manager RouterManager) (RouterObservation, error) {
	server, found, err := manager.RouterServer()
	if err != nil || !found {
		return RouterObservation{}, err
	}
	status, err := manager.RouterSnapshot(server.Record)
	if err != nil {
		return RouterObservation{}, err
	}
	if status.Phase == serve.PhaseExited {
		return RouterObservation{Found: true, Status: status}, nil
	}
	return RouterObservation{Found: true, Status: status, Children: manager.RouterChildren(status.Record)}, nil
}
