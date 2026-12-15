package format

import "fmt"

// A bench is drawn twice — by `cria bench` on a terminal and by the TUI's bench
// pane — and the words are the same in both, so they are spelled here once:
// the tables' headers and cells, and the progress lines. What a number means is
// serve's; this is only how it is written down.

// BenchMissing is what a bench table shows in a cell that has nothing measured
// behind it. The row keeps its place, and the reason follows under the table.
const BenchMissing = "—"

// BenchWarmup is the progress of the one unmeasured request before a bench.
const BenchWarmup = "warming up (unmeasured)"

// BenchTaskHeader and BenchSizeHeader are the two tables' headers. The sweep's
// decode is the story's at that prompt size — how the rate falls with depth —
// and the tasks' is the rate a client sees (docs/specs/SERVE.md), so the two
// decode columns are named apart.
func BenchTaskHeader() []string { return []string{"task", "decode t/s", "tokens"} }

func BenchSizeHeader() []string {
	return []string{"size", "tokens", "prefill t/s", "ttft", "decode at depth t/s"}
}

// BenchTaskRate is a task kind's decode cell: its median, with the range of the
// samples behind it once there is more than one.
func BenchTaskRate(median, lowest, highest float64, rated int) string {
	if rated == 0 {
		return BenchMissing
	}
	if rated == 1 {
		return fmt.Sprintf("%.1f", median)
	}
	return fmt.Sprintf("%.1f (%.1f–%.1f)", median, lowest, highest)
}

// BenchTaskTokens is a task kind's tokens cell: the mean its samples wrote, or
// nothing when no sample came back.
func BenchTaskTokens(mean float64, samples int) string {
	if samples == 0 {
		return BenchMissing
	}
	return fmt.Sprintf("%.0f", mean)
}

// BenchLeftOut says how many of a kind's samples are not in its rate, and why.
func BenchLeftOut(kind string, left, samples int, why string) string {
	return fmt.Sprintf("the %s task left %d of its %d samples out of its rate: %s", kind, left, samples, why)
}

// BenchTaskStep is where the tasks have got to: the kind, the prompt and the
// round.
func BenchTaskStep(kind string, prompt, prompts, round, rounds int) string {
	return fmt.Sprintf("%s, prompt %d/%d, round %d/%d", kind, prompt, prompts, round, rounds)
}

// BenchSizeStep is where the sweep has got to: the size and the run.
func BenchSizeStep(size, nth, sizes, run, runs int) string {
	return fmt.Sprintf("%d tokens (size %d/%d), run %d/%d", size, nth, sizes, run, runs)
}
