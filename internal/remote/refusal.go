package remote

import (
	"errors"
	"net/http"
)

// code is what a refusal means, as a coordinator reads it. The set is the
// contract (docs/specs/REMOTE.md, Requests and refusals).
type code string

const (
	unauthorized      code = "unauthorized"
	notFound          code = "not_found"
	methodNotAllowed  code = "method_not_allowed"
	badRequest        code = "bad_request"
	configBroken      code = "config_broken"
	unknownEntry      code = "unknown_entry"
	entryBroken       code = "entry_broken"
	unknownChoice     code = "unknown_choice"
	toolMissing       code = "tool_missing"
	notCached         code = "not_cached"
	alreadyRunning    code = "already_running"
	runningOtherPicks code = "running_other_picks"
	portBusy          code = "port_busy"
	portForeign       code = "port_foreign"
	notRunning        code = "not_running"
	refused           code = "refused"
	internal          code = "internal"
)

// statusOf is the HTTP status each code answers under.
var statusOf = map[code]int{
	unauthorized:      http.StatusUnauthorized,
	notFound:          http.StatusNotFound,
	methodNotAllowed:  http.StatusMethodNotAllowed,
	badRequest:        http.StatusBadRequest,
	configBroken:      http.StatusConflict,
	unknownEntry:      http.StatusNotFound,
	entryBroken:       http.StatusConflict,
	unknownChoice:     http.StatusBadRequest,
	toolMissing:       http.StatusConflict,
	notCached:         http.StatusConflict,
	alreadyRunning:    http.StatusConflict,
	runningOtherPicks: http.StatusConflict,
	portBusy:          http.StatusConflict,
	portForeign:       http.StatusConflict,
	notRunning:        http.StatusConflict,
	refused:           http.StatusConflict,
	internal:          http.StatusInternalServerError,
}

// refusal is a request this host did not answer: the code for a program, and
// the detail for a person.
type refusal struct {
	code   code
	detail string
}

func (r refusal) Error() string { return r.detail }

func (r refusal) document() any {
	return struct {
		Error  code   `json:"error"`
		Detail string `json:"detail"`
	}{r.code, r.detail}
}

// refusalOf is a failure as a refusal: its own code when it carries one, and
// internal for anything cria should have been able to do.
func refusalOf(err error) refusal {
	var own refusal
	if errors.As(err, &own) {
		return own
	}
	return refusal{internal, err.Error()}
}
