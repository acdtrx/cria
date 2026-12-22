package config

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// The client table: what a program using this model has to know, which cria
// carries and never reads (docs/specs/CONFIG.md, The client table). It leaves
// cria as JSON — in a state record, and in what `cria remote` answers — and there
// is no refusing it by then: a record is written once its server is up. So
// loading a file is where a table that would not encode is dealt with. One nested
// too deep is refused, and a value JSON has no spelling for becomes text.

// clientDepth is how many levels a client table may nest, itself the first and
// every table and list inside it one more. TOML sets no limit and JSON encoders
// do; this one is far past what a table of facts needs and far short of theirs.
const clientDepth = 32

// checkClientDepth refuses a client table nested past clientDepth.
func checkClientDepth(value any) error {
	if nestsPast(value, clientDepth) {
		return fmt.Errorf("nested deeper than %d levels; keep the table to that", clientDepth)
	}
	return nil
}

// nestsPast reports whether a value holds more than levels tables and lists one
// inside the other. It goes no deeper than it has to, whatever the file holds.
func nestsPast(value any, levels int) bool {
	var held []any
	switch value := value.(type) {
	case map[string]any:
		held = slices.Collect(maps.Values(value))
	case []any:
		held = value
	default:
		return false
	}
	return levels == 0 || slices.ContainsFunc(held, func(inner any) bool { return nestsPast(inner, levels-1) })
}

// clientTable reads one client table out of a checked file; nil when the file
// sets none.
func clientTable(table map[string]any) map[string]any {
	client, ok := table["client"].(map[string]any)
	if !ok {
		return nil
	}
	return carried(client).(map[string]any)
}

// quotedClientKeys is what an option sets in its client table, as a refusal names
// it: a TOML key is any string, and one that is empty or holds a control
// character would otherwise vanish from the message or break the line it is on.
func quotedClientKeys(option ChoiceOption) []string {
	names := sortedNames(option.Client)
	for i, name := range names {
		names[i] = strconv.Quote(name)
	}
	return names
}

// carried is one TOML value as JSON can hold it: a date or a time as text in its
// RFC 3339 spelling, whatever way the file spelled it, `inf` and `nan` as TOML
// spells them, and everything else as it is.
func carried(value any) any {
	switch value := value.(type) {
	case map[string]any:
		table := make(map[string]any, len(value))
		for name, held := range value {
			table[name] = carried(held)
		}
		return table
	case []any:
		list := make([]any, len(value))
		for i, held := range value {
			list[i] = carried(held)
		}
		return list
	case time.Time:
		return value.Format(time.RFC3339Nano)
	case toml.LocalDateTime, toml.LocalDate, toml.LocalTime:
		return fmt.Sprint(value)
	case float64:
		switch {
		case math.IsNaN(value):
			return "nan"
		case math.IsInf(value, 1):
			return "inf"
		case math.IsInf(value, -1):
			return "-inf"
		}
	}
	return value
}

// laidOver is the client table a launch carries: the entry's, with the picked
// option's value replacing the entry's whole under the same key. It writes to
// neither of the two: the entry is resolved again under other picks.
func laidOver(client, option map[string]any) map[string]any {
	if len(option) == 0 {
		return client
	}
	merged := make(map[string]any, len(client)+len(option))
	maps.Copy(merged, client)
	maps.Copy(merged, option)
	return merged
}
