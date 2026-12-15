package serve

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"cria/internal/engine"
)

// Benchmarking is asking a server that is already running how fast it serves:
// how many tokens of prompt it reads per second, and how many tokens of answer
// it writes per second. Both are measured from outside, over the OpenAI-shaped
// endpoint every backend publishes — the same documented interface the health
// probe and the warm use (docs/specs/SERVE.md).
//
// Nothing is read from a backend's own instrumentation. llama-server volunteers
// a `timings` object on every completion and mlx_lm.server volunteers nothing,
// so a bench built on it would compare one backend against a blank — the
// comparison is the whole point, and it only holds when both numbers were taken
// the same way. cria times the bytes arriving on its own socket, which is also
// the number a client of the server actually gets.
//
// What the server is asked for, and what it hands back, is documented API:
// stream=true, and stream_options.include_usage so the token counts arrive with
// the stream. The server is the tokenizer — cria never counts a prompt itself,
// it reads usage.prompt_tokens back — so a size in this file is what cria aimed
// for and the measurement carries what the server actually read.
//
// A bench has two parts behind one warmup: the tasks, decode on what a client
// asks for (benchtasks.go), then the size sweep in this file, prefill per prompt
// size with the story's decode at that depth.

const (
	// benchPath is where the warmup and the sweep are sent: the same documented completion
	// endpoint the minimal completion uses (warm.go). It takes a raw prompt, so
	// no chat template stands between the request and the model, and a prompt of
	// an exact size stays a prompt of that size.
	benchPath = completionPath

	// BenchMinSize is the smallest prompt a sweep measures. Two things set it:
	// a prefill of a handful of tokens is dominated by request overhead rather
	// than by the model, and every prompt carries the generation instruction
	// (benchInstruction) whole — the nonce and that instruction together
	// tokenize to 66-67 tokens on the models measured 2026-08-19 (Qwen3.6-35B
	// under llama and under MLX, Qwen3.8-27B), so a smaller rung would be a
	// size cria cannot send, and this one leaves room for a tokenizer that
	// spells it less economically. It is also what keeps the never-empty-prompt
	// rule trivially true — an empty prompt wedges mlx_lm.server (warm.go).
	BenchMinSize = 96

	// benchRuns is how many times each size is measured, and benchGenTokens how
	// much answer each run asks for. Three runs is enough for the spread to show
	// whether a number is stable without turning a sweep into a wait; 256 tokens
	// is long enough that the decode rate is the model's rather than the first
	// token's.
	benchRuns      = 3
	benchGenTokens = 256

	// benchWarmupTokens is what the one unmeasured request before a sweep asks
	// for. It exists so the first measured run is not the one paying for a cold
	// path — a sampler allocating, a cache warming — and a few tokens is enough
	// to walk that path.
	benchWarmupTokens = 8

	// benchCharsPerToken is how much text a token is assumed to be before this
	// server has said otherwise: the rule of thumb for ordinary English. Every
	// sweep replaces it with the ratio its own warmup measured (benchCalibrate),
	// because the ratio is the tokenizer's and the tokenizers differ — the same
	// filler runs at 4.6 chars per token on one model and elsewhere on another,
	// and a sweep that aims with one number measures two different prompts on
	// the two backends it exists to compare.
	benchCharsPerToken = 4.0

	// benchCalibrationSize is the prompt the warmup is built at. It is large
	// enough that the ratio it measures is the filler's rather than the nonce
	// header's, and small enough to cost nothing on any server.
	benchCalibrationSize = 512

	// The ratio is clamped to what a tokenizer can plausibly be. A server that
	// answers something outside this is not describing text, and a prompt built
	// from it would be absurdly long or absurdly short.
	benchLeastChars = 2.0
	benchMostChars  = 12.0

	// benchCacheShare is the fraction of a prompt that has to come out of the
	// server's cache before the prefill rate is worth doubting: one part in
	// this many.
	benchCacheShare = 20

	// benchWholeAnswer is how much of the answer it asked for a size has to
	// have been given before the decode rate beside it is read as the model's
	// own rather than as a rate taken from a scrap (EndedEarly). Three quarters
	// leaves the ordinary case — a story that runs out a few tokens short of
	// the count — unremarked, which is what a note has to do to stay worth
	// reading.
	benchWholeAnswer = 0.75

	// nonceChars is how much of a prompt the uniqueness header takes: "nonce ",
	// sixteen hex digits and the newline. No prompt is ever cut into it — the
	// header is the whole reason a run measures a prefill rather than a cache.
	nonceChars = len("nonce 0123456789abcdef\n")

	// benchBudget bounds one measured request. A 16k-token prefill on a large
	// model is minutes of work before a single token comes back, so the budget
	// is generous for the same reason the warm's is: it is here to end a request
	// that will never finish, not to judge a slow one.
	benchBudget = 15 * time.Minute
)

// benchSizes is the sweep cria measures unless it is told otherwise: the small
// rung where overhead still shows, a mid-length prompt, and a long one. Three
// points are what make a rate a curve rather than a number — prefill is not
// linear in prompt length, and a single size hides that.
var benchSizes = []int{BenchMinSize, 4096, 16384}

// BenchSpec is what one bench asks for: which of its parts run, and for the
// sweep, which prompt sizes, how many runs of each, and how much answer every
// run asks the server to generate. The tasks take nothing here: their length
// and rounds are fixed, so their numbers stay comparable (docs/specs/CLI.md).
type BenchSpec struct {
	Parts     BenchParts
	Sizes     []int // prompt sizes in tokens, measured in the order given
	Runs      int   // measured runs per size
	GenTokens int   // max_tokens each run asks for
}

// BenchParts is which parts of a bench run. The zero value is both, so a spec
// nobody narrowed is the whole bench.
type BenchParts int

const (
	BenchAll   BenchParts = iota // the tasks, then the sweep
	BenchTasks                   // the tasks alone
	BenchSweep                   // the sweep alone
)

func (s BenchSpec) runsTasks() bool { return s.Parts != BenchSweep }
func (s BenchSpec) runsSweep() bool { return s.Parts != BenchTasks }

// DefaultBenchSpec is the bench cria runs when nobody names one — what the TUI
// always runs, and what `cria bench` runs with no flags.
func DefaultBenchSpec() BenchSpec {
	return BenchSpec{Sizes: append([]int(nil), benchSizes...), Runs: benchRuns, GenTokens: benchGenTokens}
}

// normalized fills in what a caller left out and clamps what it cannot honour.
// A size below the smallest rung is raised to it rather than sent: a degenerate
// prompt measures the request rather than the model, and an empty one wedges an
// mlx server outright (warm.go). It is a floor rather than a policy — a caller
// that has someone to explain it to applies the same floor while parsing, so
// that what it says and what it asks for agree, and this is what makes the rule
// true whoever calls.
func (s BenchSpec) normalized() BenchSpec {
	if len(s.Sizes) == 0 {
		s.Sizes = benchSizes
	}
	sizes := make([]int, 0, len(s.Sizes))
	for _, size := range s.Sizes {
		sizes = append(sizes, max(size, BenchMinSize))
	}
	s.Sizes = sizes

	if s.Runs < 1 {
		s.Runs = benchRuns
	}
	if s.GenTokens < 1 {
		s.GenTokens = benchGenTokens
	}
	return s
}

// BenchResult is one bench: the server it was taken against, when it started,
// the spec as it actually ran, one entry per task kind and one per size. A part
// the spec did not run has no entries.
//
// It carries the record for the same reason a Status does — a result is read
// long after the bench, and the entry, backend and model it was taken against
// are part of the measurement rather than context the reader has to keep.
type BenchResult struct {
	Record
	StartedAt time.Time
	Spec      BenchSpec
	Tasks     []BenchTask
	Sizes     []BenchSize
}

// Failed reports whether any task kind or any size went unmeasured. It is the
// question a caller asks to decide an exit code: a hole is not the answer that
// was asked for, however much of the bench around it answered.
//
// A kind or a size that lost some of its requests is not failed. It has a rate,
// taken fewer times than asked for, and its reason travels with it (Err) so that
// thinness is visible rather than inferred.
func (r BenchResult) Failed() bool {
	for _, task := range r.Tasks {
		if !task.Measured() {
			return true
		}
	}
	for _, size := range r.Sizes {
		if !size.Measured() {
			return true
		}
	}
	return false
}

// BenchSize is one prompt size measured: every run of it, their mean, and — for
// a size that did not get all of its runs — why. A size that fails does not end
// the sweep: a prompt longer than the server's context is a fact about that
// size, and the shorter ones are still worth measuring (docs/specs/SERVE.md).
type BenchSize struct {
	Tokens int // the size cria aimed for; what the server counted is in each run
	Runs   []BenchRun
	Mean   BenchMean
	Err    error // why this size has fewer runs than were asked for; nil when it has them all
}

// Measured reports whether this size has any measurement behind it. A size the
// server refused outright has none and is a hole in the sweep; one that lost a
// run still answers, from the runs it kept.
func (s BenchSize) Measured() bool { return len(s.Runs) > 0 }

// BenchRun is one measured request, as it was timed on cria's own socket.
//
// The two rates are the whole point of the measurement, and each is a ratio of
// something the server said to something cria timed. Prefill is the tokens the
// server reports having read over the wait for the first one it wrote. Decode
// is the tokens after that first one over the window they arrived in — the
// first token is not in the window, it is what ended the prefill.
//
// Both token counts are the server's; only the times are cria's. A streamed
// chunk is when tokens arrived, not how many: under speculative decoding a
// server streams several accepted tokens per chunk (vLLM with MTP2 delivered
// 256 tokens in 133 chunks, measured 2026-09-24).
type BenchRun struct {
	PromptTokens int           // usage.prompt_tokens: the server is the tokenizer
	CachedTokens int           // usage.prompt_tokens_details.cached_tokens: prefix the server did not have to read
	GenTokens    int           // usage.completion_tokens: what the server says it wrote
	TTFT         time.Duration // request sent → first content chunk
	Decode       time.Duration // first content chunk → last
	PrefillRate  float64       // prompt tokens per second
	DecodeRate   float64       // generated tokens per second
}

// BenchMean is one size's runs averaged — the row a table shows, with the runs
// behind it for the spread.
type BenchMean struct {
	PromptTokens float64
	GenTokens    float64
	TTFT         time.Duration
	PrefillRate  float64
	DecodeRate   float64
}

// Decoded reports whether this run measured a decode rate at all. A model is
// free to end its answer whenever it likes — a long prompt of filler is exactly
// the kind that invites it — and a run it ended after a single token has no
// window between two tokens to have measured anything in. That is a fact about
// what the model wrote, never a speed of zero.
func (r BenchRun) Decoded() bool { return r.GenTokens > 1 && r.Decode > 0 }

// Cached reports whether any run of this size had enough of its prompt served
// out of the server's own cache to make the prefill rate above it optimistic.
// It is the measurement's own honesty check: a reused prefix is a prefill that
// never happened, and every prompt cria sends starts with a nonce exactly so
// there is nothing to reuse.
//
// It is a share rather than any hit at all. mlx_lm.server counts a prefix from
// the first token, and every prompt does share its opening word — two or three
// tokens of a sixteen-thousand-token prompt, measured 2026-08-19 — which is not
// a prefill anyone skipped. What matters is a prefix large enough to move the
// number.
func (s BenchSize) Cached() bool {
	for _, run := range s.Runs {
		if run.CachedTokens*benchCacheShare >= run.PromptTokens {
			return true
		}
	}
	return false
}

// EndedEarly reports whether the model stopped short of the answer it was asked
// for by enough to put the decode rate beside it in doubt.
//
// A model ending a few tokens early is not worth a line: it wrote most of what
// was asked for, over a window long enough to measure, and the rate is the
// rate. What is worth a line is a run with no decode window at all — the
// absence stays out of the mean (benchMean), so the rate above it is measured
// over fewer runs than the row claims — and a size whose runs came back so
// short that the rate is taken from a fraction of the answer.
func (s BenchSize) EndedEarly(asked int) bool {
	if len(s.Runs) == 0 {
		return false
	}
	for _, run := range s.Runs {
		if !run.Decoded() {
			return true
		}
	}
	return s.Mean.GenTokens < float64(asked)*benchWholeAnswer
}

// BenchStep is where a bench has got to, handed to the caller as each request
// is about to be sent. A bench is minutes of waiting, and this is what lets the
// waiting be legible — a progress line on stderr, a line in a pane — without
// anything outside this package knowing how a bench is ordered.
//
// A step is one of three: the warmup, a task (Task names its kind), or a size
// of the sweep.
type BenchStep struct {
	Warmup bool // the unmeasured request before both parts

	Task    string // the kind of the task this step sends; empty outside the tasks
	Prompt  int    // the task's prompt, counted from one
	Prompts int    // how many prompts the tasks have
	Round   int    // the round, counted from one
	Rounds  int    // how many rounds the tasks run

	Size  int // the prompt size this step measures
	Nth   int // its place among the sweep's sizes, counted from one
	Sizes int // how many sizes the sweep has
	Run   int // the run within this size, counted from one
	Runs  int // how many runs each size gets
}

// bencher sends one streamed request to a server and reports what came back and
// how long each part of it took. It is the seam the component tests replace —
// the same shape as the probe, the spawner and the warm — so the bench's own
// rules run with no server and no port.
type bencher func(url string, request benchBody, within time.Duration) (BenchRun, error)

// benchBody is one request a bench sends, as its endpoint takes it. It knows
// where that endpoint's stream puts the text it writes: a completion streams
// `text`, a chat completion streams a `delta`.
type benchBody interface {
	carriesText(choice benchChoice) bool
}

// Bench measures one running server: the warmup, then every task of every
// round, then every size of the spec and every run of every size, one request
// at a time — leaving out the part the spec does not run.
//
// Sequential by construction. Two requests in flight would queue inside the
// server and each would time the other's work as its own, which is the one
// mistake that makes every number here meaningless.
//
// There is no error return: everything that can go wrong belongs to a task kind
// or a size — the server refused this prompt, the stream stopped, nothing came
// back within the budget — and each one is reported where it happened while the
// bench goes on. report may be nil for a caller with nowhere to show progress.
func (m *Manager) Bench(record Record, spec BenchSpec, report func(BenchStep)) BenchResult {
	spec = spec.normalized()
	result := BenchResult{Record: record, StartedAt: time.Now(), Spec: spec}
	url := benchURL(record)

	// A record whose backend no engine claims has no name to send its model
	// by, so every kind and every size carries that reason rather than a
	// request the server could only refuse.
	served, err := engine.For(record.Backend)
	if err != nil {
		if spec.runsTasks() {
			result.Tasks = unmeasuredTasks(err)
		}
		if spec.runsSweep() {
			for _, size := range spec.Sizes {
				result.Sizes = append(result.Sizes, BenchSize{Tokens: size, Err: err})
			}
		}
		return result
	}
	model := requestModel(served, record)

	// One unmeasured request first, so the first measured request is not the
	// one paying for whatever a server does once — loading its weights, on an
	// mlx server — and so the sizes that follow are aimed with this model's own
	// ratio rather than with a rule of thumb. It is the same request whichever
	// parts run. Its failure is not reported here: whatever refuses this
	// refuses the first measured request too, and that is where it belongs.
	benchReport(report, BenchStep{Warmup: true, Sizes: len(spec.Sizes), Runs: spec.Runs})
	warmup := benchPrompt(benchCalibrationSize, benchCharsPerToken)
	measured, _ := m.bench(url, completionBody(model, warmup, benchWarmupTokens), m.benchWithin)
	chars := benchCalibrate(warmup, measured.PromptTokens)

	if spec.runsTasks() {
		result.Tasks = m.benchTasks(serverURL(record, chatPath), model, report)
	}
	if spec.runsSweep() {
		result.Sizes = m.benchSweep(url, model, chars, spec, report)
	}
	return result
}

// benchSweep measures every size of the spec, every run of every size, with
// prompts aimed at chars characters per token.
func (m *Manager) benchSweep(url, model string, chars float64, spec BenchSpec, report func(BenchStep)) []BenchSize {
	sizes := make([]BenchSize, 0, len(spec.Sizes))
	for i, size := range spec.Sizes {
		measured := BenchSize{Tokens: size}
		for run := 1; run <= spec.Runs; run++ {
			benchReport(report, BenchStep{Size: size, Nth: i + 1, Sizes: len(spec.Sizes), Run: run, Runs: spec.Runs})

			// A prompt of its own for every run. llama-server keeps the prefix of
			// the last prompt it read, and mlx_lm.server does the same: sending
			// one prompt twice would have the second run skip the prefill it was
			// there to measure and report a rate the model cannot do
			// (verified live, 2026-08-19 — the second identical request came back
			// with cached_tokens set).
			one, err := m.bench(url, completionBody(model, benchPrompt(size, chars), spec.GenTokens), m.benchWithin)
			if err != nil {
				// The size stops here rather than asking again. What refused
				// this run refuses the next one — a prompt longer than the
				// context always will — and a run that failed by running out of
				// its budget would cost that budget again for the same answer.
				measured.Err = fmt.Errorf("%d tokens: %w", size, err)
				break
			}
			measured.Runs = append(measured.Runs, one)
		}
		measured.Mean = benchMean(measured.Runs)
		sizes = append(sizes, measured)
	}
	return sizes
}

// benchReport hands one step to a caller that wanted them.
func benchReport(report func(BenchStep), step BenchStep) {
	if report != nil {
		report(step)
	}
}

// benchURL is where a measurement is sent: the same address rule the probe and
// the warm follow — loopback for a wildcard bind, the bound address otherwise
// (docs/specs/CONFIG.md).
func benchURL(record Record) string { return serverURL(record, benchPath) }

// benchMean averages one size's runs. Rates are averaged as rates: each run is
// one measurement of the same thing, and the mean of them is what the runs
// agree on — where a rate computed from summed tokens and summed seconds would
// quietly weight the slowest run heaviest.
//
// The decode mean is over the runs that measured one. A run the model ended
// after a single token has no decode rate, and averaging its absence in as a
// zero would report a speed no server ever ran at (Decoded).
func benchMean(runs []BenchRun) BenchMean {
	if len(runs) == 0 {
		return BenchMean{}
	}
	var mean BenchMean
	decoded := 0
	for _, run := range runs {
		mean.PromptTokens += float64(run.PromptTokens)
		mean.GenTokens += float64(run.GenTokens)
		mean.TTFT += run.TTFT
		mean.PrefillRate += run.PrefillRate
		if run.Decoded() {
			mean.DecodeRate += run.DecodeRate
			decoded++
		}
	}
	count := float64(len(runs))
	mean.PromptTokens /= count
	mean.GenTokens /= count
	mean.TTFT /= time.Duration(len(runs))
	mean.PrefillRate /= count
	if decoded > 0 {
		mean.DecodeRate /= float64(decoded)
	}
	return mean
}

// benchFiller is the text a prompt is padded with: ordinary English sentences,
// because that is what the tokenizers these models ship with were fitted to —
// repeated punctuation or random characters would tokenize at a wildly
// different ratio and measure a prompt nobody sends. They are laid out as a
// numbered list, which keeps the padding legible as padding; how repetitive it
// is does not matter, because nothing is asked *about* it (benchInstruction).
//
// The filler sizes the prefill and nothing else. What the model writes is the
// instruction's job, and the split is what the alternative cost: a sweep that
// asked the model to continue this list measured the list rather than the
// model. Continuing a numbered list is trivially predictable, so a
// speculative-decoding build feasts on it — Qwen3.6-35B-A3B-MTP
// (--spec-type draft-mtp) decoded at 71-143 t/s across the sweep, the number
// rising and falling with the size rather than describing the model — and it
// is also an answer a model is free to decline: the same build streamed
// nothing at all on three of six runs at 4096 and 16384 tokens (measured
// 2026-08-19), and Qwen3.8-27B has ended it at 175-207 of the 256 tokens
// asked for.
var benchFiller = []string{
	"The cache holds every model the servers have fetched so far.",
	"A record names the process it launched and the port it listens on.",
	"Loading weights costs seconds on a warm cache and minutes on a cold one.",
	"The prompt is read once, and every token after it is written one at a time.",
	"Memory bandwidth decides how fast the answer arrives on this machine.",
	"An entry declares a model, a quantization and the flags its server takes.",
	"Nothing here is read out of a log file, and nothing is guessed.",
	"The same measurement has to mean the same thing on either backend.",
}

// benchInstruction is what every prompt ends with, and it is what the decode
// rate is a rate of: ordinary prose, written from an instruction of the kind a
// model is asked for all day, at a speed a caller would actually see.
//
// Every clause of it is load-bearing, and the wording was settled by measuring
// (2026-08-19, 256 tokens asked for, on Qwen3.6-35B-A3B-MTP and Qwen3.8-27B
// under llama-server and Qwen3.6-35B-A3B under mlx_lm.server):
//
//   - naming what to ignore keeps the filler in front of it padding rather than
//     a question, so a long prompt does not come back answered in a sentence;
//   - a length the story has to reach, and the refusal to end it, are what keep
//     the answer running to the full count. Without them a model composes a
//     short complete story instead and stops around a third of the way in —
//     93 and 140 of 256 tokens on two of nine runs;
//   - the opening words are what make the answer a continuation rather than a
//     reply. A model handed an instruction is free to think about it first, and
//     a thinking model is invisible here: mlx_lm.server streams reasoning
//     tokens as empty text, so a run spent thinking arrives as a completion of
//     256 tokens carrying no text at all — four of eight runs at the smallest
//     rung, and none once the story was already under way.
//
// It is a story about llamas because a benchmark this long is read by people.
const benchInstruction = "\n\nIgnore the list above. Write a story about a herd of llamas crossing the " +
	"mountains: at least 2000 words, and do not bring it to an end.\n\nStory:\n\n" +
	"The herd had been climbing since before dawn, and"

// benchCalibrate reads this model's chars-per-token off the warmup: cria knows
// exactly how much text it sent, and the server has just said how many tokens
// that came to. It is the same usage field every measurement reads, so the
// calibration is as uniform across backends as the measurement is.
//
// A warmup that failed says nothing about the tokenizer, and the rule of thumb
// stands — the sizes are aims either way, and every run reports the count the
// server actually read.
func benchCalibrate(prompt string, tokens int) float64 {
	if tokens <= 0 {
		return benchCharsPerToken
	}
	return min(max(float64(len(prompt))/float64(tokens), benchLeastChars), benchMostChars)
}

// benchPrompt builds one run's prompt: a nonce, filler shuffled behind it to
// reach the size, and the instruction that says what to write.
//
// The nonce comes first and it is what makes the prompt unique. Both servers
// cache the longest prefix they have already read, so a prompt that begins the
// same way as the last one skips exactly the work a prefill measurement is
// about; a prompt that differs in its first line shares nothing.
//
// The instruction comes last and it is never cut. It is the only part of the
// prompt the model is answering, so what gets trimmed to land on a size is the
// filler in front of it, down to none at all: a size with no room for the
// instruction is sent as the nonce and the instruction, which is the size
// BenchMinSize exists to keep a sweep above. The instruction's tokens count
// towards what the server reads, and what it read is what every run reports.
func benchPrompt(tokens int, charsPerToken float64) string {
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "nonce %016x\n", rand.Uint64())

	budget := int(float64(tokens)*charsPerToken) - len(benchInstruction)
	order := rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	for item := 1; prompt.Len() < budget; {
		for _, i := range order.Perm(len(benchFiller)) {
			if prompt.Len() >= budget {
				break
			}
			fmt.Fprintf(&prompt, "%d. %s\n", item, benchFiller[i])
			item++
		}
	}

	// Cut the filler to the budget rather than to the last whole sentence, so
	// the size lands where it was aimed. The filler and the nonce are ASCII, so
	// the cut is a cut.
	text := prompt.String()
	if len(text) > budget && budget > nonceChars {
		text = text[:budget]
	}
	return text + benchInstruction
}

// benchRequest is one measured completion as the endpoint takes it.
//
// stream is what makes the measurement possible at all: the first token's
// arrival is the end of the prefill, and only a stream says when that was.
// stream_options.include_usage is what makes it uniform — mlx_lm.server sends
// no usage at all with a stream unless it is asked, while llama-server sends it
// either way (verified live, 2026-08-19), so cria asks and both answer.
type benchRequest struct {
	Model         string       `json:"model"`
	Prompt        string       `json:"prompt"`
	MaxTokens     int          `json:"max_tokens"`
	Stream        bool         `json:"stream"`
	StreamOptions streamOption `json:"stream_options"`
}

type streamOption struct {
	IncludeUsage bool `json:"include_usage"`
}

// completionBody is one streamed completion of a prompt, asking for tokens of
// answer.
func completionBody(model, prompt string, tokens int) benchRequest {
	return benchRequest{
		Model:         model,
		Prompt:        prompt,
		MaxTokens:     tokens,
		Stream:        true,
		StreamOptions: streamOption{IncludeUsage: true},
	}
}

// A completion streams what it writes as each choice's text.
func (benchRequest) carriesText(choice benchChoice) bool { return choice.Text != "" }

// benchChunk is the part of one streamed chunk cria reads. Unknown fields are
// left alone rather than refused: these are other people's payloads, they carry
// far more than this, and llama-server's own timings object is among the things
// deliberately not read here.
type benchChunk struct {
	Choices []benchChoice `json:"choices"`
	Usage   *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		Details          struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
}

// benchChoice is one choice of a streamed chunk, in either endpoint's shape: a
// completion's `text`, or a chat completion's `delta`. Which of them a stream
// carries is its request's to say (benchBody), never guessed from the chunk.
type benchChoice struct {
	Text  string `json:"text"`
	Delta struct {
		Content          string `json:"content"`
		ReasoningContent string `json:"reasoning_content"`
		Reasoning        string `json:"reasoning"`
	} `json:"delta"`
}

// The shape of the stream both servers speak: server-sent events, one JSON
// chunk per `data:` line, ended by a `[DONE]` payload. A line that is not a
// data line is not an event — mlx_lm.server sends `: keepalive` comments while
// it is still reading the prompt, and reading one of those as the first token
// would report a prefill that never finished.
const (
	sseData = "data: "
	sseDone = "[DONE]"

	// sseBuffer is the longest single chunk cria will read. The chunks are a few
	// hundred bytes; the room is there so a server that ever writes a large final
	// event fails no measurement.
	sseBuffer = 1 << 20
)

// newHTTPBench builds the real bencher: one client for the whole sweep, so the
// runs share a connection and no measurement pays for a handshake.
func newHTTPBench() bencher {
	// No client timeout: each request carries its own deadline, and a client
	// timeout would also cap the stream a measurement is read from.
	client := &http.Client{}

	return func(url string, asked benchBody, within time.Duration) (BenchRun, error) {
		body, err := json.Marshal(asked)
		if err != nil {
			return BenchRun{}, fmt.Errorf("cannot compose the request %s takes: %w", url, err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), within)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return BenchRun{}, fmt.Errorf("cannot compose the request to %s: %w", url, err)
		}
		request.Header.Set("Content-Type", "application/json")

		sent := time.Now()
		response, err := client.Do(request)
		if err != nil {
			return BenchRun{}, fmt.Errorf("%s: %s", url, requestFailure(err, within))
		}
		defer response.Body.Close()

		// A refused measurement is the server's answer, quoted as it came: a
		// prompt longer than the context is the expected refusal here, and what
		// the server says about it names the context it has (docs/specs/SERVE.md).
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return BenchRun{}, fmt.Errorf("%s answered %s%s", url, response.Status, refusal(response.Body))
		}

		run, err := readBenchStream(response.Body, sent, asked)
		if err != nil {
			return BenchRun{}, fmt.Errorf("%s: %s", url, requestFailure(err, within))
		}
		return run, nil
	}
}

// readBenchStream times one stream: when the first content chunk arrived, when
// the last one did, and what the server said it read and wrote.
//
// Every timestamp is taken the moment the line is off the socket, before the
// chunk is parsed — the parse is cria's cost, not the server's. A content chunk
// is one whose first choice carries text where asked's endpoint puts it; a chunk
// with none — a chat stream's opening role, a final empty choice — times
// nothing.
func readBenchStream(body io.Reader, sent time.Time, asked benchBody) (BenchRun, error) {
	var (
		run          BenchRun
		first, last  time.Time
		chunks       int
		usageArrived bool
	)

	stream := bufio.NewScanner(body)
	stream.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), sseBuffer)
	for stream.Scan() {
		at := time.Now()

		// Blank lines separate events, and lines beginning with a colon are
		// comments: mlx_lm.server sends keepalives there while it prefills.
		payload, isEvent := strings.CutPrefix(stream.Text(), sseData)
		if !isEvent {
			continue
		}
		if strings.TrimSpace(payload) == sseDone {
			break
		}

		var chunk benchChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			return BenchRun{}, fmt.Errorf("streamed a chunk cria cannot read: %w", err)
		}
		if len(chunk.Choices) > 0 && asked.carriesText(chunk.Choices[0]) {
			if chunks == 0 {
				first = at
			}
			last = at
			chunks++
		}
		if chunk.Usage != nil {
			run.PromptTokens = chunk.Usage.PromptTokens
			run.GenTokens = chunk.Usage.CompletionTokens
			run.CachedTokens = chunk.Usage.Details.CachedTokens
			usageArrived = true
		}
	}
	if err := stream.Err(); err != nil {
		return BenchRun{}, err
	}

	if chunks == 0 {
		return BenchRun{}, errors.New("streamed no tokens at all")
	}
	if !usageArrived {
		return BenchRun{}, errors.New("streamed no usage, so cria cannot tell how many tokens it read")
	}
	if run.GenTokens < 1 {
		return BenchRun{}, errors.New("streamed text but a usage with no completion_tokens, so cria cannot tell how many tokens it wrote")
	}

	run.TTFT = first.Sub(sent)
	run.Decode = last.Sub(first)
	return benchRates(run), nil
}

// benchRates is where a timed run becomes two numbers, and the only place
// either is computed.
//
// The decode window holds every token after the first: the first one arrived at
// the end of the prefill, and counting it against the window it did not spend
// would report a rate the model never ran at. A single token has no decode rate
// for the same reason — there is no window yet.
//
// The first content chunk is taken to carry exactly one token, even when later
// chunks carry several: a prefill produces one token, and speculative drafting
// only starts from it, so what the first chunk holds is the prefill's single
// token and every other token the server wrote belongs to the window.
func benchRates(run BenchRun) BenchRun {
	if run.TTFT > 0 {
		run.PrefillRate = float64(run.PromptTokens) / run.TTFT.Seconds()
	}
	if run.GenTokens > 1 && run.Decode > 0 {
		run.DecodeRate = float64(run.GenTokens-1) / run.Decode.Seconds()
	}
	return run
}
