package tui

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"cria/internal/config"
	"cria/internal/serve"
)

// A box where no server's table sets the context window or the slots keeps no
// column for them, whatever else a table holds.
func TestABoxWithoutTheMetaColumnsIsDrawnWithoutThem(t *testing.T) {
	flat, picked := liveStatus(serve.PhaseRunning), liveStatus(serve.PhaseStarting)
	flat.Meta = map[string]any{"max_output_tokens": json.Number("32768"), "reasoning": true, "note": "kept for the reader"}
	picked.EntryID, picked.Port, picked.Selection = "gemma", 8081, config.Selection{"quant": "q6"}

	lines := box(serve.StatusListing{Servers: []serve.Status{flat, picked, routerStatus(serve.PhaseRunning)}}, nil, defaultPrefs())
	want := []string{
		"qwen    running   llama   unsloth/Qwen3-30B-A3B-GGUF:UD-Q4_K_XL            pid 4242  :8080   up 3m12s  20.0 GiB  42.5% cpu  200 OK",
		"gemma   starting  llama   unsloth/Qwen3-30B-A3B-GGUF:UD-Q4_K_XL  quant=q6  pid 4242  :8081   up 3m12s  20.0 GiB  42.5% cpu  200 OK",
		"router  running   router                                                   pid 7788  :11437  up 1m0s             ",
	}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("the box is\n%q\nwant\n%q", lines, want)
	}
}

// An exited server's row is a crash report and the stopped line names an entry:
// neither says what a server takes, since there is none.
func TestADeadServersRowCarriesNoMeta(t *testing.T) {
	dead := liveStatus(serve.PhaseExited)
	dead.Selection = config.Selection{"quant": "q6"}
	dead.Meta = map[string]any{"context_window": json.Number("131072"), "slots": json.Number("2")}

	lines := box(serve.StatusListing{Servers: []serve.Status{dead}}, nil, defaultPrefs())
	want := []string{
		"qwen  exited  llama  unsloth/Qwen3-30B-A3B-GGUF:UD-Q4_K_XL  quant=q6  pid 4242 is gone  launched 2026-08-18 14:57:30",
		"log /home/u/.local/state/cria/logs/qwen-20260818-145730.log",
	}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("the crash report is\n%q\nwant\n%q", lines, want)
	}

	stopped := box(serve.StatusListing{}, nil, prefs{Backend: config.BackendLlama, LastStarted: "qwen"})
	if want := []string{"qwen  stopped  started last; nothing is running now"}; !reflect.DeepEqual(stopped, want) {
		t.Errorf("the stopped line is %q, want %q", stopped, want)
	}
}

// serving is a live server whose record's table holds what a test gives it, numbers
// spelled as a record read back has them.
func serving(id string, table map[string]any) serve.Status {
	status := liveStatus(serve.PhaseRunning)
	status.EntryID, status.Meta = id, table
	return status
}

// A live row says what its launch was declared to take, after the picks, in every
// live phase. A server that declares one of the two, or neither, keeps the columns
// of the ones beside it aligned.
func TestALiveRowCarriesTheContextWindowAndTheSlots(t *testing.T) {
	both := serving("qwen", map[string]any{"context_window": json.Number("131072"), "slots": json.Number("2")})
	both.Selection = config.Selection{"quant": "q6"}
	one := serving("gemma", map[string]any{"context_window": json.Number("8192"), "slots": json.Number("1")})
	one.Phase = serve.PhaseStarting

	for name, test := range map[string]struct {
		servers []serve.Status
		want    []string
	}{
		"both": {[]serve.Status{both}, []string{
			"qwen  running  llama  unsloth/Qwen3-30B-A3B-GGUF:UD-Q4_K_XL  quant=q6  131k ctx  2 slots  pid 4242  :8080  up 3m12s  20.0 GiB  42.5% cpu  200 OK",
		}},
		"the window alone": {[]serve.Status{serving("qwen", map[string]any{"context_window": json.Number("131072")})}, []string{
			"qwen  running  llama  unsloth/Qwen3-30B-A3B-GGUF:UD-Q4_K_XL  131k ctx  pid 4242  :8080  up 3m12s  20.0 GiB  42.5% cpu  200 OK",
		}},
		"the slots alone": {[]serve.Status{serving("qwen", map[string]any{"slots": json.Number("2")})}, []string{
			"qwen  running  llama  unsloth/Qwen3-30B-A3B-GGUF:UD-Q4_K_XL  2 slots  pid 4242  :8080  up 3m12s  20.0 GiB  42.5% cpu  200 OK",
		}},
		"beside one with neither, and the router": {[]serve.Status{both, one, serving("plain", nil), routerStatus(serve.PhaseRunning)}, []string{
			"qwen    running   llama   unsloth/Qwen3-30B-A3B-GGUF:UD-Q4_K_XL  quant=q6  131k ctx  2 slots  pid 4242  :8080   up 3m12s  20.0 GiB  42.5% cpu  200 OK",
			"gemma   starting  llama   unsloth/Qwen3-30B-A3B-GGUF:UD-Q4_K_XL            8k ctx    1 slot   pid 4242  :8080   up 3m12s  20.0 GiB  42.5% cpu  200 OK",
			"plain   running   llama   unsloth/Qwen3-30B-A3B-GGUF:UD-Q4_K_XL                               pid 4242  :8080   up 3m12s  20.0 GiB  42.5% cpu  200 OK",
			"router  running   router                                                                      pid 7788  :11437  up 1m0s             ",
		}},
	} {
		if lines := box(serve.StatusListing{Servers: test.servers}, nil, defaultPrefs()); !reflect.DeepEqual(lines, test.want) {
			t.Errorf("%s: the box is\n%s\nwant\n%s", name, strings.Join(lines, "\n"), strings.Join(test.want, "\n"))
		}
	}
}

// The window is in thousands rounded down, whatever it is a multiple of, and in
// full below a thousand.
func TestTheContextWindowIsShownInThousands(t *testing.T) {
	for tokens, want := range map[string]string{
		"512": "512 ctx", "999": "999 ctx", "1000": "1k ctx", "1999": "1k ctx",
		"128000": "128k ctx", "131072": "131k ctx", "262144": "262k ctx", "1048576": "1048k ctx",
	} {
		if got := contextWindow(serve.Record{Meta: map[string]any{"context_window": json.Number(tokens)}}); got != want {
			t.Errorf("a window of %s reads %q, want %q", tokens, got, want)
		}
	}
}

// A number below 1, or past what cria can hold, is no window and no slot count, whoever
// wrote it into the record: the box is drawn as for a table that sets neither.
func TestABoxShowsNoWindowOrSlotsOutOfRange(t *testing.T) {
	want := box(serve.StatusListing{Servers: []serve.Status{serving("qwen", nil)}}, nil, defaultPrefs())
	for _, number := range []string{"0", "-5", "99999999999999999999"} {
		table := map[string]any{"context_window": json.Number(number), "slots": json.Number(number)}
		if lines := box(serve.StatusListing{Servers: []serve.Status{serving("qwen", table)}}, nil, defaultPrefs()); !reflect.DeepEqual(lines, want) {
			t.Errorf("with both at %s the box is\n%q\nwant\n%q", number, lines, want)
		}
	}
}

// describedFrame is the choices fixture with a meta table on its entry, and options
// of the first axis that replace some of its keys.
func describedFrame(t *testing.T) model {
	t.Helper()
	frame, world, _ := testFrameOn(t, newTestHost(&fakeServers{}))
	tree := choicesTree()
	qwen := &tree.Entries[2]
	qwen.Meta = map[string]any{
		"context_window": int64(131072), "max_output_tokens": int64(32768), "slots": int64(2),
		"reasoning": true, "reasoning_levels": []any{"low", "medium", "high"}, "vision": false,
		"note": "for a reader",
	}
	quants := qwen.Choices[0].Options
	quants[1].Meta = map[string]any{"context_window": int64(262144), "slots": int64(2), "effort": "unread"}
	quants[2].Meta = map[string]any{"reasoning_levels": []any{}}
	world.tree, world.cache = tree, cachedQwen()
	return load(t, frame).reselect(1)
}

// metaBlock is the pane's lines from the args to the cached word: the block, and
// what it stands between.
func metaBlock(t *testing.T, frame model) (plainly, drawn string) {
	t.Helper()
	drawn = strings.Join(frame.detailLines(200, 40), "\n")
	plainly = plain(drawn)
	from, to := strings.Index(plainly, "         --parallel"), strings.Index(plainly, "\ncached")
	if from < 0 || to < from {
		t.Fatalf("the pane has no args before its cached word:\n%s", plainly)
	}
	return plainly[from:to], drawn
}

// The pane carries every key cria defines, as the file spells it, under the args and
// in the definitions' order; a key cria does not define is not there.
func TestTheDetailPaneCarriesTheDefinedMetaKeys(t *testing.T) {
	block, _ := metaBlock(t, describedFrame(t))

	want := "         --parallel 2\n" +
		"meta     context_window 131072\n" +
		"         max_output_tokens 32768\n" +
		"         slots 2\n" +
		"         reasoning true\n" +
		"         reasoning_levels low, medium, high\n" +
		"         vision false"
	if block != want {
		t.Errorf("the pane reads\n%s\nwant\n%s", block, want)
	}
}

// An entry that sets some of the keys has a line for those, and one that sets none
// has no block.
func TestTheDetailPaneHasNoLineForAKeyTheTableDoesNotSet(t *testing.T) {
	for want, table := range map[string]map[string]any{
		"         --parallel 2\nmeta     slots 4": {"slots": int64(4), "note": "for a reader"},
		"         --parallel 2":                   {"note": "for a reader"},
	} {
		frame := describedFrame(t)
		frame.tree.Entries[2].Meta = table
		if block, _ := metaBlock(t, frame); block != want {
			t.Errorf("under %v the pane reads\n%s\nwant\n%s", table, block, want)
		}
	}
}

// A value too long for the pane goes on under the value column, whole.
func TestALongMetaValueWrapsInANarrowPane(t *testing.T) {
	frame := describedFrame(t)
	frame.tree.Entries[2].Meta = map[string]any{
		"reasoning_levels": []any{"minimal", "low", "medium", "high", "maximum"}, "vision": true,
	}
	const width = 40
	drawn := plain(strings.Join(frame.detailLines(width, 60), "\n"))
	want := "\nmeta     reasoning_levels minimal, low,\n" +
		"         medium, high, maximum\n" +
		"         vision true\n"
	if !strings.Contains(drawn, want) {
		t.Errorf("a pane %d cells wide reads\n%s\nwant in it\n%s", width, drawn, want)
	}
}

// Picking an option that sets a key moves the pane at the keypress, and the value is
// on the pick's ink, one the entry states too included.
func TestTheMetaBlockFollowsAPickAtTheKeypress(t *testing.T) {
	frame, _ := press(t, describedFrame(t), typed('p'))
	if _, drawn := metaBlock(t, frame); !strings.Contains(drawn, quietStyle.Render("context_window")+" "+factStyle.Render("131072")) {
		t.Errorf("the entry's own window is not drawn as a fact:\n%s", drawn)
	}

	frame, _ = press(t, frame, right)
	block, drawn := metaBlock(t, frame)
	if !strings.Contains(block, "context_window 262144\n") {
		t.Errorf("the pane does not follow the pick:\n%s", block)
	}
	for _, line := range []string{
		quietStyle.Render("context_window") + " " + pickedFactStyle.Render("262144"),
		quietStyle.Render("slots") + " " + pickedFactStyle.Render("2"),
		quietStyle.Render("max_output_tokens") + " " + factStyle.Render("32768"),
	} {
		if !strings.Contains(drawn, line) {
			t.Errorf("the pane does not draw %q in its own ink:\n%s", plain(line), drawn)
		}
	}

	frame, _ = press(t, frame, right)
	if block, _ := metaBlock(t, frame); !strings.Contains(block, "context_window 131072\n") || !strings.Contains(block, "reasoning_levels none\n") {
		t.Errorf("the pane under a pick that empties the levels reads\n%s", block)
	}
}

// A block that makes the entry outgrow its pane costs it facts, never the command.
func TestTheMetaBlockLeavesTheCommandThroughASqueeze(t *testing.T) {
	squeezed := plain(strings.Join(describedFrame(t).detailLines(200, 14), "\n"))
	if !strings.Contains(squeezed, "meta     context_window 131072") || !strings.Contains(squeezed, "…") ||
		!strings.Contains(squeezed, "-hf unsloth/Qwen3-30B-A3B-GGUF:UD-Q4_K_XL") {
		t.Errorf("the squeezed pane reads\n%s\nwant the command under facts cut short", squeezed)
	}
}
