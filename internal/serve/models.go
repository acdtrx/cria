package serve

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	// APIPath is the prefix every engine cria manages serves its OpenAI-shaped
	// endpoints under, and modelsPath the documented listing of the models it
	// answers for.
	APIPath    = "/v1"
	modelsPath = APIPath + "/models"

	// modelsTimeout bounds that question. It is asked while somebody waits for a
	// status, as the slots are.
	modelsTimeout = 2 * time.Second

	// modelsLimit is as much of a listing as cria reads: far past any real one,
	// and a ceiling on what a server can make cria hold.
	modelsLimit = 1 << 20
)

// ServedModels is what a server says it serves: the ids a client may name in a
// request, spelled as the server spells them. Detail is why there are none.
type ServedModels struct {
	IDs    []string
	Detail string
}

// modelsReader asks one server which models it lists — the seam the component
// tests replace, like every other request this package makes.
type modelsReader func(url string) ServedModels

// ServedModels asks a running server for the ids it lists. Flags inside an
// entry's args decide them, which cria does not read, so the server is the one
// source for them (docs/specs/REMOTE.md).
func (m *Manager) ServedModels(record Record) ServedModels {
	if m.awaits(record.PID) {
		return ServedModels{Detail: awaitingDetail}
	}
	return m.models(serverURL(record, modelsPath))
}

// newHTTPModels builds the real reader: one GET, no retry. A server that is
// still loading, or refuses, or answers something else has listed nothing, and
// the detail says which.
func newHTTPModels() modelsReader {
	client := &http.Client{Timeout: modelsTimeout}
	return func(url string) ServedModels {
		response, err := client.Get(url)
		if err != nil {
			return ServedModels{Detail: fmt.Sprintf("%s: %s", url, requestFailure(err, modelsTimeout))}
		}
		defer response.Body.Close()

		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return ServedModels{Detail: fmt.Sprintf("%s answered %s%s", url, response.Status, refusal(response.Body))}
		}

		// The payload is the server's to grow, so only the ids are read out of it
		// and the rest is ignored (CODING-RULES §4).
		var listing struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.NewDecoder(io.LimitReader(response.Body, modelsLimit)).Decode(&listing); err != nil {
			return ServedModels{Detail: fmt.Sprintf("%s answered something cria cannot read as a model listing: %v", url, err)}
		}
		var served ServedModels
		for _, model := range listing.Data {
			if model.ID != "" {
				served.IDs = append(served.IDs, model.ID)
			}
		}
		if len(served.IDs) == 0 {
			served.Detail = fmt.Sprintf("%s listed no models at all", url)
		}
		return served
	}
}
