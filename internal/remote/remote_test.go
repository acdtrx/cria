package remote

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cria/internal/engine"
)

// Every path answers 401 without this host's token, those that do not exist and
// the methods they do not take included. The line written about it names the
// method and the path only when the contract does, and never what was sent.
func TestEveryPathIsRefusedWithoutTheToken(t *testing.T) {
	other := strings.Repeat("f", 64)
	for name, authorization := range map[string]string{
		"no token":             "",
		"another token":        "Bearer " + other,
		"the scheme alone":     "Bearer",
		"the token alone":      testToken,
		"another scheme":       "Basic " + testToken,
		"the token and more":   "Bearer " + testToken + "0",
		"the token's start":    "Bearer " + testToken[:63],
		"the token upper case": "Bearer " + strings.ToUpper(testToken),
	} {
		for path, named := range map[string]bool{"/v1/status": true, "/v1/entries": true, "/v1/start": true, "/v1/stop": true, "/": false, "/v2/anything": false} {
			for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodOptions} {
				t.Run(name+" "+method+" "+path, func(t *testing.T) {
					h := newTestHost(t)
					request := httptest.NewRequest(method, path+"?token="+testToken, nil)
					if authorization != "" {
						request.Header.Set("Authorization", authorization)
					}

					status, document := h.send(request)

					if status != http.StatusUnauthorized || document["error"] != "unauthorized" {
						t.Errorf("answered %d %v, want 401 unauthorized", status, document)
					}
					line := h.out.String()
					if strings.Count(line, "\n") != 1 || !strings.Contains(line, request.RemoteAddr) {
						t.Errorf("the listener wrote %q, want one line with the address", line)
					}
					if strings.Contains(line, method) != (method != http.MethodOptions) {
						t.Errorf("the listener wrote %q of a %s, want the method in it only when the contract uses it", line, method)
					}
					if strings.Contains(line, " "+path+" ") != named {
						t.Errorf("the listener wrote %q of %s, want the path in it only when the contract names it", line, path)
					}
					for _, secret := range []string{testToken, other, "token="} {
						if strings.Contains(line, secret) {
							t.Errorf("the listener wrote what was sent: %q", line)
						}
					}
				})
			}
		}
	}
}

// An escaped `?` puts a token sent as a query inside the path itself. Neither is
// written.
func TestATokenEscapedIntoThePathIsNotWritten(t *testing.T) {
	for _, path := range []string{"/v1/status%3Ftoken=" + testToken, "/v1/status/" + testToken, "/" + testToken} {
		h := newTestHost(t)

		status, _ := h.send(httptest.NewRequest(http.MethodGet, path, nil))

		if status != http.StatusUnauthorized {
			t.Errorf("GET %s answered %d, want 401", path, status)
		}
		line := h.out.String()
		if strings.Count(line, "\n") != 1 || strings.Contains(line, testToken) || strings.Contains(line, "token=") || strings.Contains(line, "/v1/") {
			t.Errorf("the listener wrote %q, want one line without the token or the path", line)
		}
	}
}

// Any word is a method to net/http, this host's token included.
func TestATokenSentAsTheMethodIsNotWritten(t *testing.T) {
	h := newTestHost(t)

	status, _ := h.send(httptest.NewRequest(testToken, "/v1/status", nil))

	if status != http.StatusUnauthorized {
		t.Errorf("answered %d, want 401", status)
	}
	if line := h.out.String(); strings.Count(line, "\n") != 1 || strings.Contains(line, testToken) || !strings.Contains(line, "/v1/status") {
		t.Errorf("the listener wrote %q, want one line with the path and without the method", line)
	}
}

// Reads are not logged: a coordinator polls them.
func TestAnAnsweredRequestIsNotLogged(t *testing.T) {
	h := newTestHost(t)

	for _, path := range []string{"/v1/status", "/v1/entries", "/nowhere"} {
		h.ask(http.MethodGet, path)
	}

	if h.out.String() != "" {
		t.Errorf("the listener wrote %q, want nothing", h.out)
	}
}

func TestAPathTheContractDoesNotNameIsNotFound(t *testing.T) {
	h := newTestHost(t)
	for _, path := range []string{"/", "/v1", "/v1/", "/v1/status/", "/v1//status", "/v1/servers", "/v2/status"} {
		if status, document := h.ask(http.MethodGet, path); status != http.StatusNotFound || document["error"] != "not_found" {
			t.Errorf("GET %s answered %d %v, want 404 not_found", path, status, document)
		}
	}
}

func TestAnotherMethodIsNotAllowed(t *testing.T) {
	h := newTestHost(t)
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodHead, http.MethodPut, http.MethodDelete, http.MethodOptions} {
		for path, taken := range map[string]string{
			"/v1/status": http.MethodGet, "/v1/entries": http.MethodGet, "/v1/start": http.MethodPost, "/v1/stop": http.MethodPost,
		} {
			if method == taken {
				continue
			}
			if status, document := h.ask(method, path); status != http.StatusMethodNotAllowed || document["error"] != "method_not_allowed" {
				t.Errorf("%s %s answered %d %v, want 405 method_not_allowed", method, path, status, document)
			}
		}
	}
}

// `OPTIONS *` never reaches a handler on a server left to its defaults, which
// answers it 200 to anybody.
func TestTheServerItselfAnswersNobodyWithoutTheToken(t *testing.T) {
	h := newTestHost(t)
	address, stop := serving(t, Handler(h.Host))
	defer stop()

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer connection.Close()
	fmt.Fprintf(connection, "OPTIONS * HTTP/1.1\r\nHost: %s\r\n\r\n", address)
	response, err := http.ReadResponse(bufio.NewReader(connection), nil)
	if err != nil {
		t.Fatalf("reading the answer: %v", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("OPTIONS * answered %s, want 401", response.Status)
	}
}

// A script entry's start may wait a grace for its port and another for the script to
// end, and neither the listener nor whoever stops it may cut that short.
func TestTheListenerOutlastsTheLongestChange(t *testing.T) {
	if FinishWithin != 4*time.Minute {
		t.Errorf("the requests in hand are given %s, want four minutes", FinishWithin)
	}
	for _, served := range engine.All() {
		if longest := 2 * served.StopGrace(); longest >= FinishWithin {
			t.Errorf("a %s start may take %s, longer than the %s a request in hand is given", served.ID(), longest, FinishWithin)
		}
	}
}

// Told to stop, the listener takes no new connection, lets the request in hand
// finish, and only then returns.
func TestServeLetsTheRequestInHandFinish(t *testing.T) {
	inHand, release := make(chan struct{}), make(chan struct{})
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	go func() {
		ended <- Serve(ctx, socket, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			close(inHand)
			<-release
			_, _ = w.Write([]byte("finished"))
		}))
	}()

	type answer struct {
		body string
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		response, err := http.Get("http://" + socket.Addr().String())
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		answered <- answer{string(body), err}
	}()

	<-inHand
	stop()
	select {
	case err := <-ended:
		t.Fatalf("the listener ended (%v) with a request in hand", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if got := <-answered; got.err != nil || got.body != "finished" {
		t.Errorf("the request in hand was answered %q (%v), want it finished", got.body, got.err)
	}
	if err := <-ended; err != nil {
		t.Errorf("the listener ended with %v, want nothing to report", err)
	}
}

// A client that has stopped reading its answer is cut off, so a listener told to
// stop still ends, and with nothing to report.
func TestServeEndsWhenAClientHasStoppedReading(t *testing.T) {
	h := newTestHost(t)
	h.Version = strings.Repeat("x", 64<<20) // more than the two sockets hold between them
	handler := Handler(h.Host).(*listener)
	handler.answerWithin = 300 * time.Millisecond
	address, stop := serving(t, handler)

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer connection.Close()
	fmt.Fprintf(connection, "GET /v1/status HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n\r\n", address, testToken)
	if _, err := io.ReadFull(connection, make([]byte, 1)); err != nil {
		t.Fatalf("reading the start of the answer: %v", err)
	}

	began := time.Now()
	stop()
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the listener took %s to end, want the client's time to read and no more", took)
	}
}

// One connection carries many answers, and the time given to read one of them
// is not held against the next.
func TestAConnectionOutlivesTheTimeToReadAnAnswer(t *testing.T) {
	h := newTestHost(t)
	handler := Handler(h.Host).(*listener)
	handler.answerWithin = 100 * time.Millisecond
	address, stop := serving(t, handler)
	defer stop()

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer connection.Close()
	answers := bufio.NewReader(connection)
	for range 2 {
		fmt.Fprintf(connection, "GET /v1/status HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n\r\n", address, testToken)
		response, err := http.ReadResponse(answers, nil)
		if err != nil {
			t.Fatalf("reading the answer: %v", err)
		}
		if _, err := io.Copy(io.Discard, response.Body); err != nil || response.StatusCode != http.StatusOK {
			t.Errorf("answered %s (%v), want a status", response.Status, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// A socket that fails under the listener is its failure, not a silent end.
func TestServeReportsASocketThatFailed(t *testing.T) {
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	socket.Close()

	if err := Serve(context.Background(), socket, http.NotFoundHandler()); !errors.Is(err, net.ErrClosed) {
		t.Errorf("serving on a closed socket answered %v, want that it is closed", err)
	}
}

// serving runs a handler on a local port until stop is called.
func serving(t *testing.T, handler http.Handler) (address string, stop func()) {
	t.Helper()
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- Serve(ctx, socket, handler) }()
	return socket.Addr().String(), func() {
		cancel()
		if err := <-ended; err != nil {
			t.Errorf("the listener ended with %v", err)
		}
	}
}
