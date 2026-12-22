package remote

import (
	"errors"
	"net/http"
)

// code is what a refusal means, as a coordinator reads it. The set is the
// contract (docs/specs/REMOTE.md, Requests and refusals).
type code string

const (
	unauthorized     code = "unauthorized"
	notFound         code = "not_found"
	methodNotAllowed code = "method_not_allowed"
	configBroken     code = "config_broken"
	internal         code = "internal"
)

// statusOf is the HTTP status each code answers under.
var statusOf = map[code]int{
	unauthorized:     http.StatusUnauthorized,
	notFound:         http.StatusNotFound,
	methodNotAllowed: http.StatusMethodNotAllowed,
	configBroken:     http.StatusConflict,
	internal:         http.StatusInternalServerError,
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
	var refused refusal
	if errors.As(err, &refused) {
		return refused
	}
	return refusal{internal, err.Error()}
}
