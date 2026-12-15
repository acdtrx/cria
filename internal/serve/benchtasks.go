package serve

import (
	"errors"
	"fmt"
	"slices"
)

// The tasks are the bench's headline decode numbers: what a server writes for
// the requests a client actually sends, through the endpoint a client sends
// them to (docs/specs/SERVE.md). Under drafting, how fast a server writes
// depends on what it writes and on how it is asked, so the sweep's raw story is
// a floor rather than the rate a client sees.

const (
	// TaskTokens is how much answer every task asks for, and TaskRounds how
	// many times every prompt is sent. Both are fixed rather than flags so that
	// two benches, on two builds or two draft depths, are always the same work.
	TaskTokens = 600
	TaskRounds = 2

	// taskSeed is the one sampling field a task sends. It makes one server
	// write the same text for a prompt every time, so two draft depths are
	// compared on the same tokens and the spread of the rounds is timing noise.
	// Temperature and the rest are the entry's, in the config tree.
	taskSeed = 1234
)

// The kinds of task, as the table rows and the JSON document name them.
const (
	TaskCode  = "code"
	TaskProse = "prose"
)

// taskPrompt is one task: its kind, and the user message it sends.
type taskPrompt struct {
	kind, text string
}

// taskPrompts are the four tasks, in the order they are sent. They are verbatim
// the smoke prompts the benches and qwen4-metal projects have measured with
// (qwen4-metal's scripts/engine-bench.py), so cria's numbers continue that
// history: a word changed here is a different text and a break in it.
var taskPrompts = []taskPrompt{
	{TaskCode, "Write a Python function that parses an ISO-8601 datetime string " +
		"(with optional fractional seconds and timezone offset) without using " +
		"datetime.fromisoformat. Include a few test cases."},
	{TaskProse, "Explain to a curious teenager how a heat pump can move heat from a " +
		"cold place to a warm one. Use a friendly, vivid style."},
	{TaskCode, "Write a small Go HTTP server with two endpoints, /health and /echo, " +
		"graceful shutdown on SIGINT, and request logging middleware."},
	{TaskProse, "Write a short essay on how the printing press changed the way " +
		"ideas spread in Europe."},
}

// BenchTask is one kind of task measured: every sample of its prompts, the
// median decode rate of the samples that have one with the lowest and highest
// beside it, the tokens written, and — for a kind that lost requests — why.
type BenchTask struct {
	Kind      string
	Asked     int // samples the kind was to have: its prompts times the rounds
	Samples   []BenchSample
	Median    float64 // decode tokens per second, over the samples with a rate
	Lowest    float64
	Highest   float64
	GenTokens float64 // the mean of every sample's usage.completion_tokens
	Err       error   // why the kind has fewer samples than were asked for, or none with a rate; nil otherwise
}

// BenchSample is one task request measured: which prompt, which round, and the
// run as it was timed.
type BenchSample struct {
	Prompt int // the prompt, counted from one in the order the tasks are sent
	Round  int // counted from one
	BenchRun
}

// Measured reports whether this kind has a rate at all. A task produces nothing
// but a rate, so a kind whose requests all failed and a kind whose every answer
// came back without one are the same hole (docs/specs/SERVE.md).
func (t BenchTask) Measured() bool {
	return slices.ContainsFunc(t.Samples, func(sample BenchSample) bool { return sample.Decoded() })
}

// LeftOut is how many samples came back with no rate, and so are not in the
// median. They are not zeros, and the output says how many there were and why
// (LeftOutWhy).
func (t BenchTask) LeftOut() int {
	single, oneChunk := t.unrated()
	return single + oneChunk
}

// LeftOutWhy is why the samples LeftOut counts have no rate, as a clause. A
// rate is the tokens after the first over the time from the first to the last,
// so there are two ways to have none: an answer of a single token, and an
// answer of several that arrived in one chunk, which leaves no time between
// them.
func (t BenchTask) LeftOutWhy() string {
	single, oneChunk := t.unrated()
	switch {
	case oneChunk == 0:
		return "an answer of a single token has no rate"
	case single == 0:
		return "an answer that arrived in one chunk has no time between its tokens to measure a rate over"
	}
	return "an answer of a single token, or one that arrived in one chunk, has no time between tokens to measure a rate over"
}

// noRate is the reason of a kind whose every sample came back without a rate,
// in the same two ways LeftOutWhy tells apart.
func (t BenchTask) noRate() error {
	single, oneChunk := t.unrated()
	switch {
	case oneChunk == 0:
		return fmt.Errorf("%s: no answer was longer than a single token, and a single token has no rate", t.Kind)
	case single == 0:
		return fmt.Errorf("%s: every answer arrived in one chunk, so there is no time between its tokens to measure a rate over", t.Kind)
	}
	return fmt.Errorf("%s: every answer was a single token or arrived in one chunk, so there is no time between tokens to measure a rate over", t.Kind)
}

// unrated counts the samples with no rate, by why: a single token, or several
// tokens that arrived in one chunk.
func (t BenchTask) unrated() (single, oneChunk int) {
	for _, sample := range t.Samples {
		switch {
		case sample.Decoded():
		case sample.GenTokens <= 1:
			single++
		default:
			oneChunk++
		}
	}
	return single, oneChunk
}

// taskRequest is one task as the chat endpoint takes it: the model, the prompt
// as the one user message, and the stream with its usage — the same two asks
// that make the sweep's measurement possible (benchRequest). The seed is the
// only sampling field.
type taskRequest struct {
	Model         string        `json:"model"`
	Messages      []taskMessage `json:"messages"`
	MaxTokens     int           `json:"max_tokens"`
	Seed          int           `json:"seed"`
	Stream        bool          `json:"stream"`
	StreamOptions streamOption  `json:"stream_options"`
}

type taskMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// taskBody is the request one task sends.
func taskBody(model, prompt string) taskRequest {
	return taskRequest{
		Model:         model,
		Messages:      []taskMessage{{Role: "user", Content: prompt}},
		MaxTokens:     TaskTokens,
		Seed:          taskSeed,
		Stream:        true,
		StreamOptions: streamOption{IncludeUsage: true},
	}
}

// A chat completion streams what it writes as each choice's delta, and a
// thinking model's reasoning is part of what it writes: llama-server streams it
// as reasoning_content and mlx_lm.server as reasoning, ahead of the answer's
// content. All three are output a client waits through, and usage counts them
// all, so all three are content chunks.
func (taskRequest) carriesText(choice benchChoice) bool {
	return choice.Delta.Content != "" || choice.Delta.ReasoningContent != "" || choice.Delta.Reasoning != ""
}

// benchTasks sends the four prompts in order, then the four again, one request
// at a time, and gathers each kind's samples.
//
// A prompt whose request failed is not sent in the next round: what refused it
// refuses it again, and a request that ran out of its budget would cost that
// budget again for the same answer. The other prompts still run, so a kind
// that lost one prompt keeps the other's rate.
func (m *Manager) benchTasks(url, model string, report func(BenchStep)) []BenchTask {
	samples := map[string][]BenchSample{}
	failures := map[string][]error{}
	refused := make([]bool, len(taskPrompts))

	for round := 1; round <= TaskRounds; round++ {
		for i, task := range taskPrompts {
			if refused[i] {
				continue
			}
			benchReport(report, BenchStep{Task: task.kind, Prompt: i + 1, Prompts: len(taskPrompts), Round: round, Rounds: TaskRounds})

			run, err := m.bench(url, taskBody(model, task.text), m.benchWithin)
			if err != nil {
				refused[i] = true
				failures[task.kind] = append(failures[task.kind],
					fmt.Errorf("%s, prompt %d, round %d: %w", task.kind, i+1, round, err))
				continue
			}
			samples[task.kind] = append(samples[task.kind], BenchSample{Prompt: i + 1, Round: round, BenchRun: run})
		}
	}

	tasks := make([]BenchTask, 0, len(taskKinds()))
	for _, kind := range taskKinds() {
		tasks = append(tasks, benchTaskOf(kind, samples[kind], errors.Join(failures[kind]...)))
	}
	return tasks
}

// unmeasuredTasks is every kind carrying one reason and no sample: the bench
// could not send a single task.
func unmeasuredTasks(err error) []BenchTask {
	tasks := make([]BenchTask, 0, len(taskKinds()))
	for _, kind := range taskKinds() {
		tasks = append(tasks, BenchTask{Kind: kind, Asked: taskAsked(kind), Err: err})
	}
	return tasks
}

// taskKinds is the kinds in the order their first prompt is sent, which is the
// order their rows are read in.
func taskKinds() []string {
	var kinds []string
	for _, task := range taskPrompts {
		if !slices.Contains(kinds, task.kind) {
			kinds = append(kinds, task.kind)
		}
	}
	return kinds
}

// taskAsked is how many samples a kind is sent for: its prompts, every round.
func taskAsked(kind string) int {
	prompts := 0
	for _, task := range taskPrompts {
		if task.kind == kind {
			prompts++
		}
	}
	return prompts * TaskRounds
}

// benchTaskOf is one kind's samples reduced to its row.
//
// The rate is the median of the samples that have one, with the lowest and
// highest beside it (docs/specs/SERVE.md); an even count's median is the mean
// of its middle two. The tokens written are the mean of every sample's, a
// one-token answer included: it is what the server wrote.
func benchTaskOf(kind string, samples []BenchSample, err error) BenchTask {
	task := BenchTask{Kind: kind, Asked: taskAsked(kind), Samples: samples, Err: err}
	if len(samples) == 0 {
		return task
	}

	var rates []float64
	tokens := 0
	for _, sample := range samples {
		tokens += sample.GenTokens
		if sample.Decoded() {
			rates = append(rates, sample.DecodeRate)
		}
	}
	task.GenTokens = float64(tokens) / float64(len(samples))
	if len(rates) == 0 {
		// Every answer came back, and none has a rate: the kind is a hole, and
		// its reason is that rather than a failure.
		task.Err = errors.Join(task.Err, task.noRate())
		return task
	}

	slices.Sort(rates)
	task.Lowest, task.Highest = rates[0], rates[len(rates)-1]
	middle := len(rates) / 2
	task.Median = rates[middle]
	if len(rates)%2 == 0 {
		task.Median = (rates[middle-1] + rates[middle]) / 2
	}
	return task
}
