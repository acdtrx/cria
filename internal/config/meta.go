package config

import (
	"fmt"
	"maps"
	"math"
	"strconv"
)

// The meta table: facts about the model an entry serves, for whoever uses it
// (docs/specs/CONFIG.md, The meta table). It is flat, so that JSON can always spell
// it: it leaves cria in a state record, written once the server is up, and in what
// `cria remote` answers about the whole host, and neither is a place to find out
// that it cannot be.

// The defined keys the status box reads from a record's table by name.
const (
	MetaContextWindow = "context_window"
	MetaSlots         = "slots"
)

// metaKeys are the keys of the table cria defines: the type and the meaning a
// reader outside cria may rely on where the key is there. Each is checked alone,
// against neither another of them nor args.
var metaKeys = schema{
	{
		name:  MetaContextWindow,
		kind:  kindInteger,
		rules: "above 0; the most tokens one conversation may hold, prompt and answer together: its share of the context the server splits over its slots, not the whole of it",
		check: checkAboveZero,
	},
	{
		name:  "max_output_tokens",
		kind:  kindInteger,
		rules: "above 0; the most tokens one answer may be asked for",
		check: checkAboveZero,
	},
	{
		name:  MetaSlots,
		kind:  kindInteger,
		rules: "above 0; how many conversations the server answers at once",
		check: checkAboveZero,
	},
	{
		name:  "reasoning",
		kind:  kindBoolean,
		rules: "the model reasons before it answers",
	},
	{
		name:  "reasoning_levels",
		kind:  kindStringList,
		rules: "the efforts a request may name, spelled as the server takes them; when absent or empty, a request cannot choose one",
	},
	{
		name:  "vision",
		kind:  kindBoolean,
		rules: "the model takes images",
	},
}

// MetaKeys names the keys cria defines, in the order it shows them.
func MetaKeys() []string {
	names := make([]string, len(metaKeys))
	for i, k := range metaKeys {
		names[i] = k.name
	}
	return names
}

func checkAboveZero(value any) error {
	if number := value.(int64); number < 1 {
		return fmt.Errorf("want an integer above 0, got %d", number)
	}
	return nil
}

// checkMeta holds every value of a meta table to the shapes it may take: a key
// cria defines to its own type, and any other to a plain value or a list of them.
func checkMeta(value any) error {
	table := value.(map[string]any)
	for _, name := range sortedNames(table) {
		if defined := metaKeys.lookup(name); defined != nil {
			if err := defined.accepts(table[name]); err != nil {
				return fmt.Errorf("%q: %w", name, err)
			}
			continue
		}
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
// meta table may hold. `inf` and `nan` are floats to TOML and nothing to JSON.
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

// quotedMetaKeys is what an option sets in its meta table, as a refusal names
// it: a TOML key is any string, and one that is empty or holds a control
// character would otherwise vanish from the message or break the line it is on.
func quotedMetaKeys(option ChoiceOption) []string {
	names := sortedNames(option.Meta)
	for i, name := range names {
		names[i] = strconv.Quote(name)
	}
	return names
}

// laidOver is the meta table a launch carries: the entry's, with the picked
// option's value replacing the entry's whole under the same key. It writes to
// neither of the two: the entry is resolved again under other picks.
func laidOver(meta, option map[string]any) map[string]any {
	if len(option) == 0 {
		return meta
	}
	merged := make(map[string]any, len(meta)+len(option))
	maps.Copy(merged, meta)
	maps.Copy(merged, option)
	return merged
}
