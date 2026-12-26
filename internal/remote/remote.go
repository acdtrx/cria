// Package remote is cria's third face: the HTTP listener a coordinator on the
// LAN asks what this host could serve and what it is serving, and has start and
// stop a server (docs/specs/REMOTE.md).
//
// It is a face and not a daemon. It keeps no serving state of its own: every
// answer is read from the config tree, the state records, the cache and the
// servers when it is asked, so killing it costs nobody anything. The one memory
// behind it is the lifecycle's own, of which servers have answered green, which
// is why one Servers answers for the listener's whole life.
//
// Every request is refused without the host's token, before anything about the
// host is read or said, the paths that do not exist included.
package remote

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"cria/internal/config"
	"cria/internal/hubcache"
	"cria/internal/picks"
	"cria/internal/serve"
	"cria/internal/statusdoc"
	"cria/internal/tools"
)

const (
	// headerWithin and requestWithin bound how long a client may take to send its
	// request, idleWithin how long a connection may wait for its next one, and
	// answerWithin how long the client may take to read what it asked for: a
	// megabyte, which is more than either document comes to, over a link that
	// carries a third of a megabit a second. How long an answer takes to work out
	// is not bounded here: everything behind one is.
	headerWithin  = 5 * time.Second
	requestWithin = 10 * time.Second
	idleWithin    = 2 * time.Minute
	answerWithin  = 30 * time.Second

	// headerLimit is as much of a request's headers as is read: a token, a path
	// and what an HTTP client adds.
	headerLimit = 16 << 10

	// FinishWithin is how long the requests in hand are given once the listener
	// was told to stop. Everything behind one is bounded under it, a client that has
	// stopped reading included; the longest is a script entry's start that waits a
	// stop's grace for its port and then as long for the script to end. Whoever stops
	// the listener has to wait as long before killing it.
	FinishWithin = 4 * time.Minute
)

// Servers is the part of the lifecycle the listener reads and drives.
type Servers interface {
	serve.Starter
	Stop(record serve.Record) (killed bool, err error)
	List() (serve.Listing, error)
	SnapshotsOver(servers []serve.Server, cache func() (*hubcache.Cache, error)) ([]serve.Status, error)
	Generating(record serve.Record) serve.Generation
	ServedModels(record serve.Record) serve.ServedModels
	statusdoc.RouterManager
}

// Host is what the listener answers from: this machine, as cria reads it.
type Host struct {
	Version     string // the binary's own, as `cria --version` spells it
	MemoryBytes int64  // 0 where cria cannot read it
	Token       string // what every request has to carry
	Servers     Servers

	// Read at each request that needs them, so an entry edited or a model fetched
	// while the listener runs is seen by the next question.
	Tree  func() (*config.Tree, error)
	Picks func() (picks.Picks, error)
	Cache func() (*hubcache.Cache, error)
	Tools func(config.Settings) tools.Report

	// Out takes one line per start and stop, and one per request refused for its
	// token.
	Out io.Writer
}

// listener answers the requests, over one Host.
type listener struct {
	Host
	token        [sha256.Size]byte
	log          *log.Logger
	answerWithin time.Duration
	turn         chan struct{} // held by the one changing request in hand
	waiting      func()        // told of each changing request that has to wait for its turn
}

// answerer works out one request's document.
type answerer func(http.ResponseWriter, *http.Request) (any, error)

// reading is an endpoint that only reads: its request says nothing but its path.
func reading(document func() (any, error)) answerer {
	return func(http.ResponseWriter, *http.Request) (any, error) { return document() }
}

// Handler is the listener's whole surface as an http.Handler.
func Handler(host Host) http.Handler {
	return &listener{
		Host:         host,
		token:        sha256.Sum256([]byte(host.Token)),
		log:          log.New(host.Out, "", 0),
		answerWithin: answerWithin,
		turn:         make(chan struct{}, 1),
		waiting:      func() {},
	}
}

// Serve answers on one socket until ctx ends, then lets the requests in hand
// finish. No server cria started is touched by either.
func Serve(ctx context.Context, socket net.Listener, handler http.Handler) error {
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: headerWithin,
		ReadTimeout:       requestWithin,
		IdleTimeout:       idleWithin,
		MaxHeaderBytes:    headerLimit,
		// A request's context ends with the listener's as well as with its client,
		// so one still waiting its turn is dropped rather than begun.
		BaseContext: func(net.Listener) context.Context { return ctx },
		// net/http would otherwise answer `OPTIONS *` itself, without a token.
		DisableGeneralOptionsHandler: true,
	}
	ended := make(chan error, 1)
	go func() { ended <- server.Serve(socket) }()

	select {
	case err := <-ended:
		return err
	case <-ctx.Done():
	}

	finishing, cancel := context.WithTimeout(context.WithoutCancel(ctx), FinishWithin)
	defer cancel()
	err := server.Shutdown(finishing)
	if err != nil {
		_ = server.Close()
		err = fmt.Errorf("a request was still in hand after %s and was cut off: %w", FinishWithin, err)
	}
	<-ended
	return err
}

// ServeHTTP answers one request: its token first, then its path, then its
// method. The paths are matched as sent. http.ServeMux would redirect an unclean
// one and answer HEAD on every GET, and this contract names neither.
func (l *listener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	endpoints := map[string]struct {
		method string
		answer answerer
	}{
		"/v1/status":  {http.MethodGet, reading(l.status)},
		"/v1/entries": {http.MethodGet, reading(l.entries)},
		"/v1/start":   {http.MethodPost, l.changing("start", "started", []string{"id", "picks"}, l.start)},
		"/v1/stop":    {http.MethodPost, l.changing("stop", "stopped", []string{"id"}, l.stop)},
	}
	endpoint, named := endpoints[r.URL.Path]
	if !l.authorized(r) {
		// Any other method or path is left out: either is the caller's own text, and
		// a token sent the wrong way can be anywhere in it.
		method, path := "another method", "a path that is not here"
		if r.Method == http.MethodGet || r.Method == http.MethodPost {
			method = r.Method
		}
		if named {
			path = r.URL.Path
		}
		l.log.Printf("%s refused %s: %s on %s carried no valid token", now(), r.RemoteAddr, method, path)
		w.Header().Set("WWW-Authenticate", "Bearer")
		l.refuse(w, refusal{unauthorized, "send this host's token as `Authorization: Bearer <token>`; `cria remote token` prints it on the host"})
		return
	}

	switch {
	case !named:
		l.refuse(w, refusal{notFound, fmt.Sprintf("there is no %q here; the paths are %s", r.URL.Path, strings.Join(slices.Sorted(maps.Keys(endpoints)), ", "))})
		return
	case r.Method != endpoint.method:
		w.Header().Set("Allow", endpoint.method)
		l.refuse(w, refusal{methodNotAllowed, fmt.Sprintf("%s takes %s, not %s", r.URL.Path, endpoint.method, r.Method)})
		return
	}

	document, err := endpoint.answer(w, r)
	if err != nil {
		l.refuse(w, refusalOf(err))
		return
	}
	l.answer(w, http.StatusOK, document)
}

// authorized reports whether a request carries this host's token. The digests
// are compared rather than the texts: they are the same length whatever was
// sent, so the comparison takes the same time whatever was sent.
func (l *listener) authorized(r *http.Request) bool {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	sent := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(sent[:], l.token[:]) == 1 && strings.EqualFold(scheme, "Bearer")
}

// refuse answers with one refusal.
func (l *listener) refuse(w http.ResponseWriter, refused refusal) {
	l.answer(w, statusOf[refused.code], refused.document())
}

// answer writes one document. A client that went away before reading it, or that
// takes too long to, is not this host's failure, and there is nobody left to
// tell.
//
// The time to read it is counted from here and not from the request, which is
// all http.Server.WriteTimeout can do: what an answer takes to work out is not
// the client's slowness. So it is sent whole while the deadline stands, and the
// deadline is lifted for whatever the connection carries next.
func (l *listener) answer(w http.ResponseWriter, status int, document any) {
	body, err := json.Marshal(document)
	if err != nil {
		status = statusOf[internal]
		body = []byte(`{"error":"internal","detail":"cria could not encode its answer"}`)
	}
	body = append(body, '\n')
	connection := http.NewResponseController(w)
	_ = connection.SetWriteDeadline(time.Now().Add(l.answerWithin))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
	_ = connection.Flush()
	_ = connection.SetWriteDeadline(time.Time{})
}

// now is the moment a line on the listener's output is stamped with: UTC, as
// every time the listener writes is.
func now() string { return time.Now().UTC().Format(time.RFC3339) }
