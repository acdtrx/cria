package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"cria/internal/config"
	"cria/internal/engine"
	"cria/internal/picks"
	"cria/internal/serve"
	"cria/internal/tools"
)

// The two requests that change what this host runs (docs/specs/REMOTE.md, POST
// /v1/start and POST /v1/stop).

// changeLimit is as much of a request body as is read: an id and one name per
// choice.
const changeLimit = 16 << 10

// change is one start or stop as it was asked for.
type change struct {
	id    string
	picks config.Selection

	// note is what the host is told on the change's own line and the caller cannot
	// see from the answer.
	note string
}

type startedDocument struct {
	Entry      string           `json:"entry"`
	Picks      config.Selection `json:"picks"`
	Port       int              `json:"port"`
	LaunchedAt time.Time        `json:"launched_at"`
}

type stoppedDocument struct {
	Entry  string `json:"entry"`
	Killed bool   `json:"killed"` // it outlasted the stop's grace
}

// changing is an endpoint that changes what this host runs: its body read, its
// turn waited for, and one line written of what came of it.
func (l *listener) changing(verb, done string, keys []string, act func(*change) (any, error)) answerer {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		asked, err := readChange(w, r, keys)
		if err != nil {
			l.log.Printf("%s %s: %s", now(), verb, refusalOf(err).code)
			return nil, err
		}

		wrote := func(outcome string) {
			l.log.Printf("%s %s %s: %s%s", now(), verb, l.quoted(asked.id), outcome, asked.note)
		}
		document, err := l.inTurn(r.Context(), func() (any, error) {
			document, err := act(&asked)
			// Written before the turn is given up, so the lines stand in the order
			// the changes were made.
			if err != nil {
				wrote(string(refusalOf(err).code))
			} else {
				wrote(done)
			}
			return document, err
		})
		if errors.Is(err, errDropped) {
			wrote("dropped, no longer wanted when its turn came")
		}
		return document, err
	}
}

// quoted is an id as a line on the output carries it. The caller chose it, so it
// cannot forge a second line, and one with this host's token in it is not
// written.
func (l *listener) quoted(id string) string {
	if strings.Contains(id, l.Token) {
		return "(an id with the token in it)"
	}
	return fmt.Sprintf("%q", id)
}

// errDropped is a request that nobody wanted any more by the time it could be
// served. Whoever is still there to read it is told that nothing was done.
var errDropped = refusal{refused, "the request was dropped before its turn came, and nothing was done: its client had gone, or this listener was told to stop"}

// inTurn runs one changing request at a time, in the order they arrived. One
// whose context ends while it waits is dropped: a coordinator that gave up must
// not get a model started later. Once it has its turn nothing cuts it off, since
// a start or a stop left halfway is what no caller could make sense of.
func (l *listener) inTurn(ctx context.Context, act func() (any, error)) (any, error) {
	select {
	case l.turn <- struct{}{}:
	default:
		l.waiting()
		select {
		case l.turn <- struct{}{}:
		case <-ctx.Done():
			return nil, errDropped
		}
	}
	defer func() { <-l.turn }()
	if ctx.Err() != nil {
		return nil, errDropped
	}
	return act()
}

// readChange reads a request's body: a JSON object with an id, and no key but
// those this endpoint names, spelled as it names them.
func readChange(w http.ResponseWriter, r *http.Request, keys []string) (change, error) {
	bad := func(format string, args ...any) (change, error) {
		return change{}, refusal{badRequest, fmt.Sprintf(format, args...)}
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, changeLimit))
	if err != nil {
		return bad("the request's body could not be read: %v", err)
	}
	// net/http goes on watching the connection for the client's going away, and
	// reads the end of the time given to send the request as exactly that. The
	// request has been sent, and its turn may be longer coming.
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})

	sent, err := members(body)
	if err != nil {
		return bad("the request's body cannot be read as a JSON object: %v", err)
	}
	for _, key := range slices.Sorted(maps.Keys(sent)) {
		if !slices.Contains(keys, key) {
			return bad("the request's body has the key %q, which is not one of %s", key, strings.Join(keys, ", "))
		}
	}

	var asked change
	if id := sent["id"]; id != nil {
		if err := json.Unmarshal(id, &asked.id); err != nil {
			return bad("`id` is not a string")
		}
	}
	if asked.id == "" {
		return bad("the request's body names no entry; send its `id`")
	}
	if picked := sent["picks"]; picked != nil && string(picked) != "null" {
		if asked.picks, err = readPicks(picked); err != nil {
			return bad("`picks` is not an object of choice names to option names: %v", err)
		}
	}
	return asked, nil
}

// readPicks reads one option name per choice. A null is not a name, and Go would
// take it for an empty one.
func readPicks(sent json.RawMessage) (config.Selection, error) {
	named, err := members(sent)
	if err != nil {
		return nil, err
	}
	picked := make(config.Selection, len(named))
	for choice, value := range named {
		var option *string
		if err := json.Unmarshal(value, &option); err != nil || option == nil {
			return nil, fmt.Errorf("the option of %q is not a string", choice)
		}
		picked[choice] = *option
	}
	return picked, nil
}

// members reads one JSON object and nothing after it, key by key: Go's own
// decoding would take `ID` for `id`, and the last of a key sent twice.
func members(text []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(text))
	if opening, err := decoder.Token(); err != nil || opening != json.Delim('{') {
		return nil, errors.New("it is not an object")
	}
	held := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, _ := token.(string) // the decoder takes nothing else for a key
		if _, twice := held[key]; twice {
			return nil, fmt.Errorf("the key %q is there twice", key)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		held[key] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("something follows the object")
	}
	return held, nil
}

// start starts an entry the way every face does, with one condition of its own:
// it never fetches a model.
func (l *listener) start(asked *change) (any, error) {
	tree, err := l.tree()
	if err != nil {
		return nil, err
	}
	entry, err := declared(tree, asked.id)
	if err != nil {
		return nil, err
	}
	// A store cria cannot read leaves the config defaults, as in every face. The
	// coordinator cannot see that they are what it got, so the host is told.
	stored, err := l.Picks()
	if err != nil {
		asked.note = fmt.Sprintf(" (under the config defaults, since the stored picks could not be read: %v)", err)
	}
	selection, err := picks.Merge(entry, stored[entry.ID], asked.picks)
	if err != nil {
		return nil, startRefusal(err, nil)
	}

	record, err := serve.StartEntry(l.Servers, entry, selection,
		func() tools.Report { return l.Tools(tree.Settings) },
		func(launch config.Launch) error { return l.refuseUncached(entry, launch) })
	if err != nil {
		return nil, startRefusal(err, selection)
	}
	return startedDocument{Entry: record.EntryID, Picks: selection, Port: record.Port, LaunchedAt: record.LaunchedAt.UTC()}, nil
}

// declared finds the entry an id names, or says why there is none to start.
func declared(tree *config.Tree, id string) (config.Entry, error) {
	if entry, found := tree.Entry(id); found {
		return entry, nil
	}
	for _, broken := range tree.Broken {
		if broken.ID == id {
			return config.Entry{}, refusal{entryBroken, fmt.Sprintf("%s: %v; fix that file", broken.Path, broken.Err)}
		}
	}
	return config.Entry{}, refusal{unknownEntry, fmt.Sprintf("no file in %s declares an entry %q", tree.Root, id)}
}

// refuseUncached refuses a start whose model is not whole in the cache.
func (l *listener) refuseUncached(entry config.Entry, launch config.Launch) error {
	cache, err := l.Cache()
	if err != nil {
		return err
	}
	if presenceOf(cache, entry, launch).Cached {
		return nil
	}
	model := launch.Repo
	if launch.Quant != "" {
		model += ":" + launch.Quant
	}
	return refusal{notCached, fmt.Sprintf("%s is not whole in this host's cache, and a start from here fetches nothing; `cria start %s` on the host does", model, entry.ID)}
}

// startRefusal is a start's failure under the code a coordinator acts on.
// selection is what the start would have launched under, which is what tells an
// entry that already runs as asked from one that runs as something else.
func startRefusal(err error, selection config.Selection) error {
	var held *serve.StartRefusal
	switch {
	case errors.As(err, new(*config.PickError)):
		return refusal{unknownChoice, err.Error()}
	case errors.As(err, new(*engine.ToolError)):
		return refusal{toolMissing, err.Error()}
	case errors.As(err, new(*serve.BrokenRecord)):
		return refusal{refused, err.Error()}
	case !errors.As(err, &held):
		return err
	case held.Running != nil && maps.Equal(held.Running.Selection, selection):
		return refusal{alreadyRunning, err.Error()}
	case held.Running != nil:
		return refusal{runningOtherPicks, err.Error()}
	case held.Use.Managed != nil:
		return refusal{portBusy, err.Error()}
	case held.Unseen != nil && held.Unseen.EndErr != nil:
		return err // not a refusal: the script may still be there
	case held.Use.Router != nil, held.Unseen != nil:
		return refusal{refused, err.Error()}
	}
	return refusal{portForeign, err.Error()}
}

// stop ends an entry's live server. It asks the records alone: an entry whose
// file is gone can still be stopped, and one that crashed keeps its record.
func (l *listener) stop(asked *change) (any, error) {
	listing, err := l.Servers.List()
	if err != nil {
		return nil, err
	}
	for _, broken := range listing.Broken {
		if broken.EntryID == asked.id {
			return nil, refusal{refused, fmt.Sprintf("%v; delete that file once the pid it names is gone", &broken)}
		}
	}
	for _, server := range listing.Servers {
		if server.EntryID != asked.id || !server.Live {
			continue
		}
		killed, err := l.Servers.Stop(server.Record)
		if err != nil {
			return nil, serve.WithKilledNote(err, server.Record, killed)
		}
		return stoppedDocument{Entry: asked.id, Killed: killed}, nil
	}
	return nil, refusal{notRunning, fmt.Sprintf("%q has no live server on this host", asked.id)}
}
