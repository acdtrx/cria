package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"cria/internal/format"
	"cria/internal/serve"
)

// The bench pane is this session's measurements: every sweep that has finished
// since cria was opened, oldest first, and the one still running at the bottom
// of them. It is a pane rather than a screen — it hangs over whichever view is
// behind it and one key takes it away again (docs/specs/TUI.md).
//
// The log lives as long as the program does and no longer. A benchmark is a
// reading of this machine at this moment — another server on the host, a
// thermal state, a cache — and a file of them read back next week would invite
// exactly the comparison the numbers do not support. What the pane is for is
// comparing two servers on one afternoon, which is a session.
//
// Nothing here decides how a server is measured: the tasks, the sweep, its
// sizes and every number in the tables are serve's (internal/serve/bench.go),
// and the words the tables are written in are shared with `cria bench`
// (internal/format). What is here is which server a keypress means, and how
// the answer is drawn.

// The messages a bench answers with.
type (
	// benchStepMsg is one step of a running sweep, read off the channel the
	// sweep reports through. more is false when the channel closed, which is
	// what stops the reader arming itself again.
	benchStepMsg struct {
		step serve.BenchStep
		more bool
	}
	// benchedMsg is a finished sweep, with everything it measured.
	benchedMsg struct{ result serve.BenchResult }
)

// benchStepBuffer is how many steps the sweep may run ahead of the frame. The
// sweep sends from its own goroutine and the frame reads with a command, so a
// frame busy redrawing never holds a measurement up.
const benchStepBuffer = 16

// benchRun is the sweep in flight: which server it is measuring, where it has
// got to, and the channel it reports through. One at a time — two sweeps
// against one host would each be timing the other's work.
type benchRun struct {
	entryID string
	step    serve.BenchStep
	stepped bool // a step has arrived, so there is progress to draw
	steps   chan serve.BenchStep
}

// openBench is b: show the session's benchmarks.
//
// Unlike the tools report, opening this asks the host nothing. Everything the
// pane draws has already been measured; the only thing that costs a server
// anything is ⏎.
func (m model) openBench() (tea.Model, tea.Cmd) {
	m.benchOpen = true
	m.alert = alert{}
	return m.syncEscScope(), nil
}

// pressInBench is the keyboard while the pane is up: start a bench, close it,
// or quit. The keys underneath are deliberately not live — the pane is read,
// and the one thing acted from it is its own.
func (m model) pressInBench(pressed tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(pressed, m.keys.quit):
		return m, tea.Quit
	case key.Matches(pressed, m.keys.leaveBench):
		// A sweep that is running keeps running: it is minutes of work, it is
		// not the pane's, and its result lands in the log either way.
		m.benchOpen = false
		return m.syncEscScope(), nil
	case key.Matches(pressed, m.keys.runBench):
		return m.askWhichToBench()
	}
	return m, nil
}

// askWhichToBench is ⏎ in the pane. Its two refusals are the reason the key
// stays on the bar with nothing to measure: the pane exists to start benches,
// and a bar without ⏎ in it would leave the empty pane looking inert. What it
// cannot do, it says.
func (m model) askWhichToBench() (tea.Model, tea.Cmd) {
	if m.benching != nil {
		m.alert = alert{text: "a bench is already running", bad: true}
		return m.syncEscScope(), nil
	}
	if len(m.pickable(pickBench)) == 0 {
		m.alert = alert{text: "nothing is running to benchmark; start a server first", bad: true}
		return m.syncEscScope(), nil
	}
	// One live server is the whole answer and it is measured; several ask which
	// (pick.go). The sweep itself is never chosen here: the pane runs the
	// default sweep and only the default sweep — one keypress is the whole point
	// of it, and choosing sizes is what `cria bench` and its flags are for.
	return m.aim(pickBench)
}

// startBench runs one sweep against the server the key landed on.
//
// It is two commands rather than one. The sweep is minutes of blocking work in
// a goroutine of its own, and the frame has to keep redrawing while it runs —
// so the sweep reports its steps through a channel, and a second command reads
// one step and arms itself for the next. That is what puts progress on screen
// without the sweep ever touching the model.
func (m model) startBench(record serve.Record) (tea.Model, tea.Cmd) {
	steps := make(chan serve.BenchStep, benchStepBuffer)
	m.benching = &benchRun{entryID: record.EntryID, steps: steps}
	m.alert = alert{}

	servers := m.host.servers
	sweep := func() tea.Msg {
		result := servers.Bench(record, serve.DefaultBenchSpec(), func(step serve.BenchStep) { steps <- step })
		close(steps)
		return benchedMsg{result: result}
	}
	return m, tea.Batch(sweep, readBenchStep(steps))
}

// readBenchStep waits for the sweep's next step. A closed channel is the sweep
// having nothing left to say, and it is answered with more:false rather than
// with silence, so the frame stops waiting on a channel nobody will write to.
func readBenchStep(steps chan serve.BenchStep) tea.Cmd {
	return func() tea.Msg {
		step, open := <-steps
		return benchStepMsg{step: step, more: open}
	}
}

// benchStepped takes one step of the running sweep and arms the next read.
func (m model) benchStepped(msg benchStepMsg) (model, tea.Cmd) {
	if m.benching == nil || !msg.more {
		return m, nil
	}
	running := *m.benching
	running.step, running.stepped = msg.step, true
	m.benching = &running
	return m, readBenchStep(m.benching.steps)
}

// benched takes a finished sweep: it joins the log, newest last, and stops
// being what the pane draws as running.
//
// It says nothing under the status box while the pane is open — the result is
// right there, and a line repeating it would be one more true thing to read
// (docs/specs/TUI.md). With the pane closed it is exactly what the boxes cannot
// show: the sweep the user walked away from has finished.
func (m model) benched(msg benchedMsg) (model, tea.Cmd) {
	m.benching = nil
	m.benchLog = append(append([]serve.BenchResult{}, m.benchLog...), msg.result)
	if m.benchOpen {
		return m, nil
	}

	// The notice is one row, cut where it runs out, so what to do next comes
	// before the list: a cut lands in the names, never in "b shows why".
	holes := benchHoles(msg.result)
	switch {
	case len(holes) > 0 && len(holes) == len(msg.result.Tasks)+len(msg.result.Sizes):
		m.alert = alert{text: fmt.Sprintf("benchmarked %s: nothing could be measured; b shows why", msg.result.EntryID), bad: true}
		return m.syncEscScope(), nil
	case len(holes) > 0:
		m.alert = alert{
			text: fmt.Sprintf("benchmarked %s, b shows why: could not measure %s", msg.result.EntryID, strings.Join(holes, ", ")),
			bad:  true,
		}
		return m.syncEscScope(), nil
	}
	m.alert = alert{text: fmt.Sprintf("benchmarked %s; b shows the numbers", msg.result.EntryID)}
	return m.syncEscScope(), nil
}

// benchHoles names what one bench came back with no measurement for — the task
// kinds with no rate and the sizes with no run, in the order they were
// measured — rather than the rows that only lost some of theirs.
func benchHoles(result serve.BenchResult) []string {
	var holes []string
	for _, task := range result.Tasks {
		if !task.Measured() {
			holes = append(holes, task.Kind)
		}
	}
	for _, size := range result.Sizes {
		if !size.Measured() {
			holes = append(holes, fmt.Sprintf("%d tokens", size.Tokens))
		}
	}
	return holes
}

// benchPanel draws the pane: every finished sweep in the order they were taken,
// then the one still running.
//
// The newest is at the bottom, so a pane too short to hold everything keeps its
// tail: what was just measured is what the user is looking for, and the sweep
// from ten minutes ago is the one that can scroll off. A tail that would start
// inside the newest entry keeps that entry's head line on top, and loses lines
// from under it instead: the tables are only read with the server and the time
// they belong to.
func (m model) benchPanel(width, rows int) string {
	inner := width - 4

	var lines []string
	newest := 0 // where the newest entry's head line is
	if len(m.benchLog) == 0 && m.benching == nil {
		lines = append(lines, quietStyle.Render("no benches yet — ⏎ starts one"))
	}
	for i, result := range m.benchLog {
		if i > 0 {
			lines = append(lines, "")
		}
		newest = len(lines)
		lines = append(lines, benchLines(result, inner)...)
	}
	if m.benching != nil {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		newest = len(lines)
		lines = append(lines, benchRunningLines(*m.benching)...)
	}

	if capacity := rows - 2; capacity > 0 && len(lines) > capacity {
		start := len(lines) - capacity
		if start > newest {
			lines = append([]string{lines[newest]}, lines[start+1:]...)
		} else {
			lines = lines[start:]
		}
	}
	return pane(paneTitle(benchScope), width, sizeLines(lines, rows-2))
}

// benchLines is one finished bench: what was measured, when, and its tables —
// the tasks above the sizes, as they ran — each with what its cells cannot say
// under it.
func benchLines(result serve.BenchResult, inner int) []string {
	head := strings.Join([]string{
		factStyle.Render(result.EntryID),
		quietStyle.Render(string(result.Backend)),
		factStyle.Render(format.HubReference(result.Repo, result.Quant)),
		quietStyle.Render(result.StartedAt.Format(time.TimeOnly)),
	}, factSeparator)

	lines := []string{head}
	if len(result.Tasks) > 0 {
		lines = append(lines, taskLines(result.Tasks, inner)...)
	}
	if len(result.Sizes) > 0 {
		lines = append(lines, sweepLines(result, inner)...)
	}
	return lines
}

// taskLines is the task table, and under it why a kind has no rate or lost
// requests, and how many of its samples had no rate.
func taskLines(tasks []serve.BenchTask, inner int) []string {
	rows := [][]string{format.BenchTaskHeader()}
	for _, task := range tasks {
		rows = append(rows, []string{
			task.Kind,
			format.BenchTaskRate(task.Median, task.Lowest, task.Highest, len(task.Samples)-task.LeftOut()),
			format.BenchTaskTokens(task.GenTokens, len(task.Samples)),
		})
	}

	lines := benchGrid(rows)
	for _, task := range tasks {
		// A kind with no rate is a hole in the bench; one that lost a prompt
		// still answers, and its reason is why the row is thinner.
		if task.Err != nil {
			style := noticeStyle
			if !task.Measured() {
				style = alarmStyle
			}
			for _, reason := range reasons(task.Err) {
				lines = append(lines, wrapped(reason.Error(), inner, style)...)
			}
		}
		// A sample with no rate is not a zero: it stays out of the median, and
		// the count says how much thinner the median is than the row suggests.
		if left := task.LeftOut(); left > 0 {
			lines = append(lines, wrapped(format.BenchLeftOut(task.Kind, left, len(task.Samples), task.LeftOutWhy()), inner, noticeStyle)...)
		}
	}
	return lines
}

// reasons is each reason a kind carries, one per failed prompt and one for a
// kind with no rate. A kind's reasons are joined (internal/serve), and wrapping
// the joined text as one would run them into a paragraph: each is drawn on
// lines of its own, as the CLI prints them.
func reasons(err error) []error {
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return []error{err}
	}
	var each []error
	for _, one := range joined.Unwrap() {
		each = append(each, reasons(one)...)
	}
	return each
}

// sweepLines is the size table, and under it the reason a size has fewer runs
// than asked for and what makes a rate beside it doubtful.
func sweepLines(result serve.BenchResult, inner int) []string {
	lines := benchTable(result)
	for _, size := range result.Sizes {
		// A size with no measurement at all is a hole in the sweep; one that
		// lost a run still answers, and its reason is why the row is thin.
		if size.Err != nil {
			style := noticeStyle
			if !size.Measured() {
				style = alarmStyle
			}
			lines = append(lines, wrapped(size.Err.Error(), inner, style)...)
		}
		if size.Cached() {
			// A prefix the server already held is a prefill that did not happen,
			// so the rate beside it is not the rate of reading that prompt.
			lines = append(lines, wrapped(fmt.Sprintf(
				"the %d-token size was answered partly out of the server's prompt cache; its prefill rate is optimistic",
				size.Tokens), inner, noticeStyle)...)
		}
		// A model that ends its answer early is not a slow model, but a size
		// whose answers were cut materially short had its decode rate measured
		// over a fraction of them. Which shortfalls are material is serve's
		// (serve.BenchSize.EndedEarly), so pane and CLI say it on the same rule.
		if size.EndedEarly(result.Spec.GenTokens) {
			lines = append(lines, wrapped(fmt.Sprintf(
				"the model ended its answer early on the %d-token size (%.0f of %d tokens on average)",
				size.Tokens, size.Mean.GenTokens, result.Spec.GenTokens), inner, noticeStyle)...)
		}
	}
	return lines
}

// benchTable is the sweep's numbers: the header, then one row per size. A size
// that was not measured keeps its row with the numbers left out — the reason is
// its own line under the table, where there is room for a sentence.
func benchTable(result serve.BenchResult) []string {
	rows := [][]string{format.BenchSizeHeader()}
	for _, size := range result.Sizes {
		if !size.Measured() {
			missing := format.BenchMissing
			rows = append(rows, []string{strconv.Itoa(size.Tokens), missing, missing, missing, missing})
			continue
		}
		decode := format.BenchMissing
		if size.Mean.DecodeRate > 0 {
			decode = fmt.Sprintf("%.1f", size.Mean.DecodeRate)
		}
		rows = append(rows, []string{
			strconv.Itoa(size.Tokens),
			fmt.Sprintf("%.0f", size.Mean.PromptTokens),
			fmt.Sprintf("%.0f", size.Mean.PrefillRate),
			size.Mean.TTFT.Round(time.Millisecond).String(),
			decode,
		})
	}
	return benchGrid(rows)
}

// benchGrid draws one table: the header quiet, the rows as facts, every column
// as wide as its widest cell.
func benchGrid(rows [][]string) []string {
	widths := benchColumns(rows)
	lines := make([]string, 0, len(rows))
	for i, row := range rows {
		style := factStyle
		if i == 0 {
			style = quietStyle
		}
		var cells []string
		for column, text := range row {
			cells = append(cells, style.Render(text)+strings.Repeat(" ", widths[column]-lipgloss.Width(text)))
		}
		lines = append(lines, benchIndent+strings.TrimRight(strings.Join(cells, factSeparator), " "))
	}
	return lines
}

// benchColumns is how wide each column of a table has to be for its widest cell
// — the same grid the status box draws its rows on, so a table is read across
// rather than parsed.
func benchColumns(rows [][]string) []int {
	widths := make([]int, len(rows[0]))
	for _, row := range rows {
		for i, text := range row {
			widths[i] = max(widths[i], lipgloss.Width(text))
		}
	}
	return widths
}

// benchRunningLines is the sweep in flight: which server, and where it has got
// to. A sweep that has not reported yet says so rather than showing a size it
// is not measuring.
func benchRunningLines(running benchRun) []string {
	lines := []string{strings.Join([]string{
		factStyle.Render(running.entryID),
		noticeStyle.Render("benchmarking…"),
	}, factSeparator)}

	switch {
	case !running.stepped:
		return append(lines, benchIndent+quietStyle.Render("starting"))
	case running.step.Warmup:
		return append(lines, benchIndent+quietStyle.Render(format.BenchWarmup))
	case running.step.Task != "":
		step := running.step
		return append(lines, benchIndent+quietStyle.Render(format.BenchTaskStep(step.Task, step.Prompt, step.Prompts, step.Round, step.Rounds)))
	}
	step := running.step
	return append(lines, benchIndent+quietStyle.Render(format.BenchSizeStep(step.Size, step.Nth, step.Sizes, step.Run, step.Runs)))
}

// benchIndent is how far a bench's own lines sit under the server they belong
// to.
const benchIndent = "  "
