package config

import (
	"fmt"
	"slices"
	"strings"
)

// Selection is one pick per choice: choice name → option name. It is the whole
// input a launch varies on, and it is settled before it gets here — deciding
// which pick wins, an explicit one over a stored one over the config default,
// belongs to the caller that holds all three (docs/specs/SERVE.md).
type Selection map[string]string

// Launch is what an entry actually runs under one selection: the repo and quant
// after the picked options replaced them, the args the levels merged to, the
// program the entry or a picked option names in place of the backend's own, and the client table with
// the picked options' tables laid over the entry's. cria reads none of those args —
// it pairs each flag with the tokens after it, so a level can replace a flag the
// level under it set, and passes every token on as written — and no key of that
// table (docs/specs/CONFIG.md).
type Launch struct {
	Repo    string
	Quant   string
	Args    []string
	Program string // empty: the backend's own program serves it
	Client  map[string]any
}

// DefaultSelection is the entry's config default: each choice's first option
// (docs/specs/CONFIG.md). A flat entry has nothing to pick, so its selection is
// empty — empty rather than nil, so a caller can layer stored and explicit picks
// straight over it.
//
// Every choice has an option to take: an axis with nothing to pick from never
// loads (schema.go, checkAtLeastOneOption).
func DefaultSelection(entry Entry) Selection {
	selection := make(Selection, len(entry.Choices))
	for _, choice := range entry.Choices {
		selection[choice.Name] = choice.Options[0].Name
	}
	return selection
}

// Resolve reads an entry through one selection and yields the facts a launch is
// composed from. The selection must name every one of the entry's choices and
// nothing else: by the time a start asks, the picks are settled, so a choice left
// unpicked is a caller that skipped its own merge, not a gap for this function to
// fill.
//
// Every refusal names what is valid, because it is printed to whoever typed the
// pick — on the command line or in the picker.
func Resolve(entry Entry, selection Selection) (Launch, error) {
	return ResolveUnder(entry, selection, entry.EngineArgs)
}

// ResolveUnder is Resolve with the engine level named by the caller: the args
// every model that engine serves starts from, which the entry's own args
// override.
//
// An entry is resolved under its own engine's file everywhere a server is
// launched for it, and that is what Resolve does. The one caller that names
// another level is the router, whose engine level is the preset's `[*]` section
// rather than a merged prefix: it composes each included entry with no engine
// args at all, and lets upstream apply the defaults it wrote once
// (docs/specs/CONFIG.md, internal/engine).
func ResolveUnder(entry Entry, selection Selection, engineArgs []string) (Launch, error) {
	if err := refuseUnknownPicks(entry, selection); err != nil {
		return Launch{}, err
	}

	launch := Launch{Repo: entry.Repo, Quant: entry.Quant, Program: entry.Program, Client: entry.Client}
	// The picked options are one level between them: two axes may not set the
	// same flag, the same client key or the program (load.go, refuseCollisions), so
	// nothing here has to decide which of two picks wins.
	var picked []string
	for _, choice := range entry.Choices {
		option, err := pickedOption(entry, choice, selection)
		if err != nil {
			return Launch{}, err
		}
		// Only one axis may replace the quant, and only one the repo (load.go,
		// resolveChoices), so the order these are applied in decides nothing.
		if option.Repo != "" {
			launch.Repo = option.Repo
		}
		if option.Quant != "" {
			launch.Quant = option.Quant
		}
		if option.Program != "" {
			launch.Program = option.Program
		}
		picked = append(picked, option.Args...)
		launch.Client = laidOver(launch.Client, option.Client)
	}
	launch.Args = mergeArgs(engineArgs, entry.Args, picked)
	return launch, nil
}

// PickError is a selection an entry cannot be launched under: a pick naming no
// choice or option of it, or a choice nothing was picked for. It names what
// could have been picked.
type PickError struct{ reason string }

func (e *PickError) Error() string { return e.reason }

func pickErrorf(format string, args ...any) *PickError {
	return &PickError{fmt.Sprintf(format, args...)}
}

// refuseUnknownPicks answers a selection naming something the entry does not
// have. It runs before any pick is read so that a misspelled choice is reported
// as the misspelling it is: read in file order first, the same selection would
// come back as the real choice being unpicked, sending the author to look at the
// wrong half of the mistake.
func refuseUnknownPicks(entry Entry, selection Selection) error {
	var unknown []string
	for name := range selection {
		if !slices.ContainsFunc(entry.Choices, func(choice Choice) bool { return choice.Name == name }) {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	// A map has no order, so a selection with more than one mistake in it always
	// reports the same one.
	slices.Sort(unknown)

	if len(entry.Choices) == 0 {
		return pickErrorf("entry %s has no choices, so there is nothing to pick; drop %s from the selection",
			entry.ID, strings.Join(unknown, ", "))
	}
	return pickErrorf("entry %s has no choice named %q; its choices are: %s",
		entry.ID, unknown[0], entry.choiceNames())
}

// pickedOption reads one choice's pick out of the selection.
func pickedOption(entry Entry, choice Choice, selection Selection) (ChoiceOption, error) {
	name, picked := selection[choice.Name]
	if !picked {
		return ChoiceOption{}, pickErrorf("entry %s: nothing picked for choice %q; its options are: %s",
			entry.ID, choice.Name, choice.optionNames())
	}
	for _, option := range choice.Options {
		if option.Name == name {
			return option, nil
		}
	}
	return ChoiceOption{}, pickErrorf("entry %s: choice %q has no option named %q; its options are: %s",
		entry.ID, choice.Name, name, choice.optionNames())
}

// choiceNames lists an entry's axes for a refusal, in file order — the order the
// author wrote them and the order everything else shows them in.
func (e Entry) choiceNames() string {
	names := make([]string, len(e.Choices))
	for i, choice := range e.Choices {
		names[i] = choice.Name
	}
	return strings.Join(names, ", ")
}

// optionNames lists a choice's picks for a refusal, in file order; the first one
// is the config default.
func (c Choice) optionNames() string {
	names := make([]string, len(c.Options))
	for i, option := range c.Options {
		names[i] = option.Name
	}
	return strings.Join(names, ", ")
}
