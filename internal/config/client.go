package config

import (
	"fmt"
	"maps"
	"math"
	"strconv"
)

// The client table: what a program using this model has to know, which cria
// carries and never reads (docs/specs/CONFIG.md, The client table). It is flat, so
// that JSON can always spell it: it leaves cria in a state record, written once the
// server is up, and in what `cria remote` answers about the whole host, and neither
// is a place to find out that it cannot be.

// checkClient holds every value of a client table to the shapes it may take: a
// plain value, or a list of them. Its keys are not cria's to judge.
func checkClient(value any) error {
	table := value.(map[string]any)
	for _, name := range sortedNames(table) {
		list, isList := table[name].([]any)
		if !isList {
			if got, plain := plainValue(table[name]); !plain {
				return fmt.Errorf("%q: want string, integer, float, boolean or a list of those, got %s", name, got)
			}
			continue
		}
		for i, element := range list {
			if got, plain := plainValue(element); !plain {
				return fmt.Errorf("%q: element %d: want string, integer, float or boolean, got %s", name, i, got)
			}
		}
	}
	return nil
}

// plainValue names a value the way a refusal does, and reports whether it is one a
// client table may hold. `inf` and `nan` are floats to TOML and nothing to JSON.
func plainValue(value any) (got string, plain bool) {
	switch value := value.(type) {
	case string, int64, bool:
		return tomlType(value), true
	case float64:
		switch {
		case math.IsNaN(value):
			return "nan", false
		case math.IsInf(value, 0):
			return "inf", false
		}
		return tomlType(value), true
	}
	return tomlType(value), false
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
