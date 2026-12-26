package serve

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/tools"
)

// Validating an entry means starting it where something else may already be
// serving: the server holding the target's port is stopped, the target is
// proved, and the displaced server is put back from what cria wrote down about
// it. This file holds the mechanisms that protocol is composed of — which
// server would be displaced, whether it may be displaced right now, the stop
// that keeps what puts it back, that restore, and the one completion that proves
// a server serves.
//
// The port is the whole scope of a displacement. The one server that may be
// stopped is the live record holding the target's port, and the target entry
// carries that knowledge on its own: a caller needs to know nothing about what
// else runs on the host, and a server on another port cannot be touched at all.

const (
	// slotsTimeout bounds the one look the gate takes. A server worth asking is
	// busy answering somebody else, so it is given more patience than a display
	// probe (health.go) — and still only one look, because a gate that waits is
	// a refusal that arrives late.
	slotsTimeout = 2 * time.Second
)

// Displacement is what stands between a target entry and the port it launches
// on: the one server a validation may stop, or the processes it has to refuse
// over.
//
// The two answers are the two a port attribution gives (port.go), read in the
// vocabulary of a swap. A live record is a server cria started, so it can be
// stopped and started again from what it recorded. A process cria did not start
// has no record to restore from, which is what makes it a refusal rather than a
// displacement.
type Displacement struct {
	Port    int      // the port the target launches on
	Holder  *Record  // the live record serving there; nil when no entry's server is
	Router  *Record  // this host's router, when it serves there: no entry puts it back
	Foreign []Holder // the processes serving there that cria did not start; empty when none are
}

// Free reports whether the target's port is nobody's: there is nothing to
// displace, and nothing to put back afterwards.
func (d Displacement) Free() bool { return d.Holder == nil && d.Router == nil && len(d.Foreign) == 0 }

// Displaced answers what starting one entry would displace.
//
// The port is the entry's own resolved port — the value a start composes with
// (docs/specs/CONFIG.md) — and no pick can move it: an option replaces a
// quantization, a repo, flags or the program, never the address a server binds. So
// the entry alone says which server a validation displaces, whatever combination of
// it is being validated.
//
// An entry that holds its own port is answered like any other: the record found
// there is the one to stop and the one to restore, whether or not it belongs to
// the target.
func (m *Manager) Displaced(entry config.Entry) (Displacement, error) {
	use, err := m.PortUse(entry.Port)
	if err != nil {
		return Displacement{}, err
	}

	displaced := Displacement{Port: entry.Port, Foreign: use.Holders}
	if use.Managed != nil {
		displaced.Holder = &use.Managed.Record
	}
	if use.Router != nil {
		displaced.Router = &use.Router.Record
	}
	return displaced, nil
}

// Displace stops the server one record names and hands back what it takes to
// put it there again.
//
// The stop is the ordinary one: SIGTERM, the grace period, and the record file
// removed once the process is gone (stop.go). That removal is why this exists —
// the record cria has to restore from is a value taken before the stop, with its
// picks copied out of the caller's map rather than shared with it, so what goes
// back is the combination that was running and not whatever anyone wrote into
// that map since. killed is the stop's own answer (Stop).
func (m *Manager) Displace(holder Record) (held Record, killed bool, err error) {
	held = holder
	held.Selection = picksOf(holder.Selection)
	if killed, err = m.Stop(holder); err != nil {
		return Record{}, killed, err
	}
	return held, killed, nil
}

// Restore starts a held record again: the entry the config tree declares under
// that name today, launched under the picks the record was composed with
// (Replay). Self-validation is not a special case — the record found on the
// port is replayed the same way whether or not it belongs to the target.
//
// The four things that can stand in the way each come back naming which one it
// was: the entry is no longer in the tree, its picks no longer resolve, the
// program that serves it is not one cria may use, or the start itself failed. The
// caller is the one that has to say what is serving now, and it composes that
// around this.
//
// A script can exit while its own start waits for the port, which that start reports
// as a record that reads exited. Nothing was put back then, so it is a failure here.
func (m *Manager) Restore(tree *config.Tree, held Record, report tools.Report) (Record, error) {
	record, err := m.replay(tree, held, report)
	if err == nil {
		err = m.refuseExited(record)
	}
	if err != nil {
		return Record{}, fmt.Errorf("cannot put %s back on port %d: %w", held.EntryID, held.Port, err)
	}
	return record, nil
}

// refuseExited is why a script just started is not running, or nil when nothing says it
// is not: a `ps` that fails is asked again for as long as a fresh pid's identity is
// (captureIdentity), and one that never answers takes nothing back from the start.
func (m *Manager) refuseExited(record Record) error {
	served, err := engine.For(record.Backend)
	if err != nil || served.SpawnedIsServer() {
		return err
	}
	for deadline := time.Now().Add(m.settle); ; time.Sleep(m.settlePoll) {
		live, err := m.Live(record)
		switch {
		case err == nil && !live:
			return fmt.Errorf("its script exited during the start (log: %s)", record.LogPath)
		case err == nil, !time.Now().Before(deadline):
			return nil
		}
	}
}

// replay starts what a held record names, asking its program first what every
// start asks (CheckTool).
func (m *Manager) replay(tree *config.Tree, held Record, report tools.Report) (Record, error) {
	entry, selection, err := Replay(tree, held)
	if err != nil {
		return Record{}, err
	}
	launch, err := config.Resolve(entry, selection)
	if err != nil {
		return Record{}, err
	}
	if err := CheckTool(entry, launch, report); err != nil {
		return Record{}, err
	}
	return m.Start(entry, selection, report)
}

// Prove asks a running server for one real completion — the answer no health
// signal stands in for.
//
// A green /health is a model that loaded, and a model that loaded can still die
// on its first request: a speculative batch that does not fit, a buffer the
// machine cannot allocate. So proof is an answer, and nothing less: the minimal
// completion the warm sends (warm.go), carrying the record's own model
// reference, for every backend there is. This is fit-proofing rather than the
// lazy-load warming Warm gates on the backend — what the two share is the
// request, never that gate.
//
// A failure carries the evidence a caller has to report: the server's own
// refusal, quoted as it gave it, or the transport failure under it.
func (m *Manager) Prove(record Record) error {
	served, err := engine.For(record.Backend)
	if err != nil {
		return err
	}
	if err := m.complete(completionURL(record), requestModel(served, record), m.completionWithin); err != nil {
		return fmt.Errorf("%s did not answer a completion: %w", record.EntryID, err)
	}
	return nil
}

// Busy is what cria could tell about a server's work at one moment.
type Busy string

const (
	BusyIdle         Busy = "idle"         // every slot the server published is free
	BusyGenerating   Busy = "generating"   // at least one slot is answering a request
	BusyUnverifiable Busy = "unverifiable" // there was no signal to read, which is not the same as idle
)

// Generation is one look at whether a server is answering somebody right now,
// and what stood in the way when it could not be told.
//
// Unverifiable is a third answer rather than a cautious idle. Whoever is about
// to stop a server has to know the difference between "nobody is waiting on it"
// and "cria cannot see who is": only one of those is a fact about the server,
// and only the caller knows what the other one is worth.
type Generation struct {
	Busy   Busy
	Detail string // why there was nothing to read; empty when there was
}

// slotsReader asks one server which of its slots are working. It is the seam
// the component tests replace — the same shape as the probe, the warm and the
// bench — so the gate's rules run with no server and no port.
type slotsReader func(url string) Generation

// Generating reports whether the server one record names is mid-generation —
// the question that decides whether stopping it would cut somebody off.
//
// The signal is per-slot is_processing, never the number of open connections: a
// caller about to displace a server is holding an idle keep-alive socket to it,
// and counting connections would answer with the caller's own ghost.
//
// An engine that publishes no such signal is not asked at all: deriving one
// from something adjacent would hand back a guess spelled like a measurement.
// The refusal names the program whose signal is missing, because that is what
// whoever reads it has to go and check. A script entry's program is its author's, and
// what runs behind it cria does not know, so it is the entry that is named.
//
// The address rule is the one the probe and the warm follow — loopback for a
// wildcard bind, the bound address otherwise (docs/specs/CONFIG.md); only the
// path is the engine's.
func (m *Manager) Generating(record Record) Generation {
	served, err := engine.For(record.Backend)
	if err != nil {
		return unverifiable(err.Error())
	}
	path, published := served.SlotsPath()
	if !published {
		silent := string(served.Program())
		if silent == "" {
			silent = fmt.Sprintf("a %s entry", record.Backend)
		}
		return unverifiable(silent + " publishes no per-slot signal, so cria cannot tell whether it is generating")
	}
	return m.slots(serverURL(record, path))
}

// slot is the one thing cria reads of a llama-server slot. The endpoint
// publishes far more per slot — context sizes, token counts, sampler settings —
// and it is the server's payload to grow: unknown fields are ignored rather
// than refused, because this reads a single flag out of somebody else's API
// (CODING-RULES §4).
type slot struct {
	IsProcessing bool `json:"is_processing"`
}

// newHTTPSlots builds the real reader: one GET, no retry. Everything that can
// stand between it and the flag — a build that does not publish the endpoint, a
// server that is not answering, a payload cria cannot read — comes back as the
// same answer, and that answer is never idle.
func newHTTPSlots() slotsReader {
	client := &http.Client{Timeout: slotsTimeout}
	return func(url string) Generation {
		response, err := client.Get(url)
		if err != nil {
			return unverifiable(fmt.Sprintf("%s: %s", url, requestFailure(err, slotsTimeout)))
		}
		defer response.Body.Close()

		// A server whose slot endpoint is not enabled refuses this in the shape
		// it refuses anything, and what it says there is the reason the signal is
		// missing — quoted as the server gave it (warm.go, refusal).
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return unverifiable(fmt.Sprintf("%s answered %s%s", url, response.Status, refusal(response.Body)))
		}

		var slots []slot
		if err := json.NewDecoder(response.Body).Decode(&slots); err != nil {
			return unverifiable(fmt.Sprintf("%s answered something cria cannot read as a slot listing: %v", url, err))
		}
		// A listing with nothing in it carries no flag either way. Reading it as
		// idle would be an answer with no evidence under it, which is the one
		// shape this gate must not take.
		if len(slots) == 0 {
			return unverifiable(fmt.Sprintf("%s listed no slots at all", url))
		}

		for _, published := range slots {
			if published.IsProcessing {
				return Generation{Busy: BusyGenerating}
			}
		}
		return Generation{Busy: BusyIdle}
	}
}

// unverifiable is the answer to everything that stands between the gate and the
// signal, carrying what happened so a caller can name it.
func unverifiable(detail string) Generation {
	return Generation{Busy: BusyUnverifiable, Detail: detail}
}
