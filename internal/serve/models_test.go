package serve

import (
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// The ids a client may name are read off the server's own listing, and a server
// that has none to give says why.
func TestServedModelsAreTheServersOwnListing(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
		want   []string
		detail string // what the reason has to say; empty when there are ids
	}{
		{name: "a listing", status: 200, body: `{"object":"list","data":[{"id":"org/Qwen:Q8_0","meta":{}},{"id":"alias"}]}`, want: []string{"org/Qwen:Q8_0", "alias"}},
		{name: "a server still loading", status: 503, body: `{"error":{"message":"Loading model"}}`, detail: "503 Service Unavailable: {\"error\":{\"message\":\"Loading model\"}}"},
		{name: "a listing of nothing", status: 200, body: `{"data":[]}`, detail: "listed no models"},
		{name: "something else entirely", status: 200, body: `<html>`, detail: "cannot read as a model listing"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var asked string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked = r.Method + " " + r.URL.Path
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()

			got := newManager(t, &fakeHost{}).ServedModels(recordAt(t, llamaEntry(), server.URL))

			if asked != "GET /v1/models" {
				t.Errorf("the server was asked %q, want GET /v1/models", asked)
			}
			if !slices.Equal(got.IDs, test.want) {
				t.Errorf("the ids are %q, want %q", got.IDs, test.want)
			}
			if (test.detail == "") != (got.Detail == "") || !strings.Contains(got.Detail, test.detail) {
				t.Errorf("the detail is %q, want it to say %q", got.Detail, test.detail)
			}
		})
	}
}

func TestServedModelsOfAPortNothingListensOnSaysSo(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	record := recordAt(t, llamaEntry(), "http://"+listener.Addr().String())
	listener.Close()

	got := newManager(t, &fakeHost{}).ServedModels(record)
	if len(got.IDs) != 0 || !strings.Contains(got.Detail, "connection refused") {
		t.Errorf("a closed port listed %q (%q), want nothing and the refusal", got.IDs, got.Detail)
	}
}
