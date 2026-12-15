package serve

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// tasksOnly is a bench of the tasks and nothing else.
var tasksOnly = BenchSpec{Parts: BenchTasks}

// chatRequests is what a listener was sent at the chat endpoint, in order.
func chatRequests(listener *benchListener) []map[string]any {
	var chats []map[string]any
	for i, path := range listener.paths {
		if path == chatPath {
			chats = append(chats, listener.bodies[i])
		}
	}
	return chats
}

// messageOf is the one user message a task request carries.
func messageOf(t *testing.T, body map[string]any) string {
	t.Helper()
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) != 1 {
		t.Fatalf("the task sent messages %#v, want exactly one", body["messages"])
	}
	message, ok := messages[0].(map[string]any)
	if !ok || message["role"] != "user" {
		t.Fatalf("the task's message is %#v, want a user message", messages[0])
	}
	content, _ := message["content"].(string)
	return content
}

// taskOf is the result's row for one kind.
func taskOf(t *testing.T, result BenchResult, kind string) BenchTask {
	t.Helper()
	for _, task := range result.Tasks {
		if task.Kind == kind {
			return task
		}
	}
	t.Fatalf("the result has no %s task: %+v", kind, result.Tasks)
	return BenchTask{}
}

// A task is one streamed chat request: the entry's request model, the prompt
// unchanged as the one user message, 600 tokens and the seed — and nothing
// else, no sampling field but the seed (docs/specs/SERVE.md).
func TestATaskIsOneChatRequest(t *testing.T) {
	for _, entry := range []struct {
		name  string
		model string
	}{
		{name: "llama", model: llamaEntry().Repo},
		{name: "splash", model: splashEntry().Repo + ":" + splashEntry().Quant},
	} {
		t.Run(entry.name, func(t *testing.T) {
			listener := newBenchListener(t, benchScript{tokens: 3, prompt: 40, interval: time.Millisecond})
			served := llamaEntry()
			if entry.name == "splash" {
				served = splashEntry()
			}
			manager, record := benchManager(t, listener, served)

			manager.Bench(record, tasksOnly, nil)
			chats := chatRequests(listener)
			if len(chats) != 2*len(taskPrompts) {
				t.Fatalf("the bench sent %d chat requests, want %d", len(chats), 2*len(taskPrompts))
			}

			body := chats[0]
			want := []string{"max_tokens", "messages", "model", "seed", "stream", "stream_options"}
			if got := slices.Sorted(maps.Keys(body)); !slices.Equal(got, want) {
				t.Errorf("the task sent the fields %v, want exactly %v", got, want)
			}
			if body["model"] != entry.model {
				t.Errorf("the task asked for model %#v, want the entry's request model %q", body["model"], entry.model)
			}
			if got := messageOf(t, body); got != taskPrompts[0].text {
				t.Errorf("the task sent %q, want the prompt unchanged: %q", got, taskPrompts[0].text)
			}
			if body["stream"] != true {
				t.Errorf("the task sent stream %#v, want true", body["stream"])
			}
			if options, _ := body["stream_options"].(map[string]any); options["include_usage"] != true {
				t.Errorf("the task sent stream_options %#v, want include_usage true", body["stream_options"])
			}
			if body["max_tokens"] != float64(600) || body["seed"] != float64(1234) {
				t.Errorf("the task asked for max_tokens %#v and seed %#v, want 600 and 1234", body["max_tokens"], body["seed"])
			}
		})
	}
}

// A default bench is the warmup, then the four prompts in order and the four
// again, then the sweep — one request at a time.
func TestADefaultBenchSendsTheWarmupThenTheTasksThenTheSweep(t *testing.T) {
	listener := newBenchListener(t, benchScript{tokens: 3, prompt: 40, interval: time.Millisecond})
	manager, record := benchManager(t, listener, llamaEntry())

	spec := DefaultBenchSpec()
	result := manager.Bench(record, spec, nil)
	if result.Failed() {
		t.Fatalf("the bench reported a hole: tasks %+v, sizes %+v", result.Tasks, result.Sizes)
	}

	tasks := 2 * len(taskPrompts)
	if want := 1 + tasks + len(spec.Sizes)*spec.Runs; len(listener.paths) != want {
		t.Fatalf("the bench sent %d requests, want %d", len(listener.paths), want)
	}
	if listener.paths[0] != completionPath || listener.sent[0].MaxTokens != benchWarmupTokens {
		t.Errorf("the first request went to %s for %d tokens, want the warmup", listener.paths[0], listener.sent[0].MaxTokens)
	}
	for i := range tasks {
		request := 1 + i
		if listener.paths[request] != chatPath {
			t.Fatalf("request %d went to %s, want task %d at %s", request, listener.paths[request], i+1, chatPath)
		}
		if got, want := messageOf(t, listener.bodies[request]), taskPrompts[i%len(taskPrompts)].text; got != want {
			t.Errorf("request %d sent %q, want prompt %d: %q", request, got, i%len(taskPrompts)+1, want)
		}
	}
	for request := 1 + tasks; request < len(listener.paths); request++ {
		if listener.paths[request] != completionPath {
			t.Errorf("request %d went to %s, want the sweep at %s", request, listener.paths[request], completionPath)
		}
	}
	if listener.overlapped.Load() {
		t.Error("two requests were in flight at once; each would time the other's work")
	}

	// The rows are read code first, then prose.
	var kinds []string
	for _, task := range result.Tasks {
		kinds = append(kinds, task.Kind)
	}
	if !slices.Equal(kinds, []string{TaskCode, TaskProse}) {
		t.Errorf("the bench reported the kinds %v, want code then prose", kinds)
	}
}

// The sweep's requests are what they were before the tasks: a raw completion,
// with no seed and no field the tasks added.
func TestTheSweepsRequestsAreWhatTheyWere(t *testing.T) {
	listener := newBenchListener(t, benchScript{tokens: 3, prompt: 40, interval: time.Millisecond})
	manager, record := benchManager(t, listener, llamaEntry())

	manager.Bench(record, DefaultBenchSpec(), nil)
	sweep := 0
	for i, path := range listener.paths {
		if path != completionPath {
			continue
		}
		sweep++
		want := []string{"max_tokens", "model", "prompt", "stream", "stream_options"}
		if got := slices.Sorted(maps.Keys(listener.bodies[i])); !slices.Equal(got, want) {
			t.Errorf("request %d sent the fields %v, want exactly %v", i, got, want)
		}
	}
	if want := 1 + len(DefaultBenchSpec().Sizes)*DefaultBenchSpec().Runs; sweep != want {
		t.Errorf("the bench sent %d completions, want the warmup and the sweep's %d runs", sweep, want-1)
	}
}

// A part the spec does not run sends nothing and reports nothing.
func TestABenchRunsOnlyThePartItWasAskedFor(t *testing.T) {
	listener := newBenchListener(t, benchScript{tokens: 3, prompt: 40, interval: time.Millisecond})
	manager, record := benchManager(t, listener, llamaEntry())
	result := manager.Bench(record, tasksOnly, nil)
	if len(result.Sizes) != 0 || len(result.Tasks) != 2 {
		t.Errorf("the tasks alone reported %d kinds and %d sizes, want 2 and none", len(result.Tasks), len(result.Sizes))
	}
	if want := 1 + 2*len(taskPrompts); len(listener.paths) != want || len(chatRequests(listener)) != want-1 {
		t.Errorf("the tasks alone sent %v, want the warmup and the eight tasks", listener.paths)
	}

	listener = newBenchListener(t, benchScript{tokens: 3, prompt: 40, interval: time.Millisecond})
	manager, record = benchManager(t, listener, llamaEntry())
	result = manager.Bench(record, oneSize(128, 1), nil)
	if len(result.Tasks) != 0 || len(result.Sizes) != 1 {
		t.Errorf("the sweep alone reported %d kinds and %d sizes, want none and 1", len(result.Tasks), len(result.Sizes))
	}
	if len(chatRequests(listener)) != 0 {
		t.Errorf("the sweep alone sent %d task requests", len(chatRequests(listener)))
	}
}

// Progress names the task and the round while the tasks run.
func TestTheTasksReportWhereTheyHaveGot(t *testing.T) {
	listener := newBenchListener(t, benchScript{tokens: 3, prompt: 40, interval: time.Millisecond})
	manager, record := benchManager(t, listener, llamaEntry())

	var steps []BenchStep
	manager.Bench(record, tasksOnly, func(step BenchStep) { steps = append(steps, step) })
	if len(steps) != 1+2*len(taskPrompts) || !steps[0].Warmup {
		t.Fatalf("the tasks reported %+v, want the warmup and eight task steps", steps)
	}
	if want := (BenchStep{Task: TaskCode, Prompt: 1, Prompts: 4, Round: 1, Rounds: 2}); steps[1] != want {
		t.Errorf("the first task step is %+v, want %+v", steps[1], want)
	}
	if want := (BenchStep{Task: TaskProse, Prompt: 4, Prompts: 4, Round: 2, Rounds: 2}); steps[8] != want {
		t.Errorf("the last task step is %+v, want %+v", steps[8], want)
	}
}

// refusingPrompt is a listener that refuses every task request carrying one of
// these prompts and answers everything else.
func refusingPrompt(t *testing.T, refused ...string) *benchListener {
	t.Helper()
	listener := &benchListener{}
	listener.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, body := listener.take(t, r)
		defer listener.inFlight.Add(-1)

		if r.URL.Path == chatPath && slices.Contains(refused, messageOf(t, body)) {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"error":"the sampler blew up"}`)
			return
		}
		script := benchScript{tokens: 4, prompt: 40, interval: 5 * time.Millisecond}
		script.chat = r.URL.Path == chatPath
		script.stream(w)
	}))
	t.Cleanup(listener.Close)
	return listener
}

// A prompt whose first request failed is not sent again in the second round —
// what refused it refuses it again — and the other prompts are. The kind that
// lost it keeps the rate of the prompt it still has, and carries the reason.
func TestAFailedPromptIsNotSentInTheSecondRound(t *testing.T) {
	listener := refusingPrompt(t, taskPrompts[2].text)
	manager, record := benchManager(t, listener, llamaEntry())

	result := manager.Bench(record, tasksOnly, nil)

	var sent []int
	for _, body := range chatRequests(listener) {
		content := messageOf(t, body)
		sent = append(sent, slices.IndexFunc(taskPrompts, func(task taskPrompt) bool { return task.text == content })+1)
	}
	if want := []int{1, 2, 3, 4, 1, 2, 4}; !slices.Equal(sent, want) {
		t.Errorf("the bench sent the prompts %v, want %v", sent, want)
	}

	code := taskOf(t, result, TaskCode)
	if !code.Measured() || len(code.Samples) != 2 {
		t.Fatalf("the code task kept %d samples, want the two of prompt 1", len(code.Samples))
	}
	for _, sample := range code.Samples {
		if sample.Prompt != 1 {
			t.Errorf("the code task kept a sample of prompt %d, want prompt 1's alone", sample.Prompt)
		}
	}
	rates := []float64{code.Samples[0].DecodeRate, code.Samples[1].DecodeRate}
	if want := (rates[0] + rates[1]) / 2; code.Median != want {
		t.Errorf("the code task's median is %.3f, want the median of the samples it kept (%.3f)", code.Median, want)
	}
	if code.Err == nil || !strings.Contains(code.Err.Error(), "the sampler blew up") ||
		!strings.Contains(code.Err.Error(), "code, prompt 3, round 1") {
		t.Errorf("the code task carries %v, want the reason it lost prompt 3", code.Err)
	}
	if code.Asked != 4 {
		t.Errorf("the code task was asked for %d samples, want 4", code.Asked)
	}
	if prose := taskOf(t, result, TaskProse); prose.Err != nil || len(prose.Samples) != 4 {
		t.Errorf("the prose task holds %d samples and %v, want all four", len(prose.Samples), prose.Err)
	}
	if result.Failed() {
		t.Error("a bench whose every kind has a rate reported itself as having a hole")
	}
}

// A kind whose every request failed has no rate and carries the reason; the
// other kind and the sweep are still measured, and the bench reports failed.
func TestAKindWhoseEveryRequestFailedIsAHole(t *testing.T) {
	listener := refusingPrompt(t, taskPrompts[0].text, taskPrompts[2].text)
	manager, record := benchManager(t, listener, llamaEntry())

	result := manager.Bench(record, BenchSpec{Sizes: []int{128}, Runs: 1, GenTokens: 8}, nil)

	code := taskOf(t, result, TaskCode)
	if code.Measured() || code.Median != 0 {
		t.Errorf("the code task reports a rate of %.1f with every request refused", code.Median)
	}
	for _, want := range []string{"code, prompt 1, round 1", "code, prompt 3, round 1", "the sampler blew up"} {
		if code.Err == nil || !strings.Contains(code.Err.Error(), want) {
			t.Errorf("the code task carries %v, want it to carry %q", code.Err, want)
		}
	}
	if prose := taskOf(t, result, TaskProse); !prose.Measured() {
		t.Errorf("the prose task went unmeasured beside the refused one: %+v", prose)
	}
	if len(result.Sizes) != 1 || !result.Sizes[0].Measured() {
		t.Errorf("the sweep went unmeasured after the refused task: %+v", result.Sizes)
	}
	if !result.Failed() {
		t.Error("a bench with a kind that has no rate reported itself as complete")
	}
}

// chatEvent is one chunk of a scripted chat stream: the wait before it, and the
// delta it carries.
type chatEvent struct {
	after time.Duration
	delta string // the delta object, as JSON
}

// chatStreamer is a listener answering every chat request with these chunks,
// then the usage given (empty for none), and every completion with a stream.
func chatStreamer(t *testing.T, events []chatEvent, usage string) *benchListener {
	t.Helper()
	listener := &benchListener{}
	listener.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listener.take(t, r)
		defer listener.inFlight.Add(-1)
		if r.URL.Path != chatPath {
			benchScript{tokens: 2, prompt: 40}.stream(w)
			return
		}

		flush := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, event := range events {
			time.Sleep(event.after)
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":null}]}\n\n", event.delta)
			flush.Flush()
		}
		final := `{"index":0,"delta":{},"finish_reason":"length"}`
		if usage == "" {
			fmt.Fprintf(w, "data: {\"choices\":[%s]}\n\n", final)
		} else {
			fmt.Fprintf(w, "data: {\"choices\":[%s],\"usage\":%s}\n\n", final, usage)
		}
		io.WriteString(w, "data: [DONE]\n\n")
		flush.Flush()
	}))
	t.Cleanup(listener.Close)
	return listener
}

// firstSample is the first sample the tasks measured.
func firstSample(t *testing.T, result BenchResult) BenchSample {
	t.Helper()
	code := taskOf(t, result, TaskCode)
	if len(code.Samples) == 0 {
		t.Fatalf("the code task measured nothing: %v", code.Err)
	}
	return code.Samples[0]
}

// A thinking model streams its reasoning before its answer, in a field of its
// server's own. Reasoning is output: the window opens at the first chunk with
// text in any of content, reasoning_content or reasoning, and closes at the last
// — and a role-only opening and an empty final chunk time nothing. The rate is
// the server's completion_tokens less one over that window, whatever number of
// tokens each chunk carried.
func TestReasoningIsOutput(t *testing.T) {
	for _, field := range []string{"reasoning_content", "reasoning"} {
		t.Run(field, func(t *testing.T) {
			reasoning := fmt.Sprintf(`{%q:" thinking"}`, field)
			events := []chatEvent{
				{delta: `{"role":"assistant","content":null}`},
				{after: 80 * time.Millisecond, delta: reasoning},
				{after: 20 * time.Millisecond, delta: reasoning},
				{after: 20 * time.Millisecond, delta: reasoning},
				{after: 20 * time.Millisecond, delta: `{"content":" answer"}`},
				{after: 20 * time.Millisecond, delta: `{"content":" answer"}`},
				// Nothing written here: the window has already closed.
				{after: 150 * time.Millisecond, delta: `{"content":""}`},
			}
			// Five content chunks carrying thirteen tokens, as a drafting server
			// streams them.
			listener := chatStreamer(t, events, `{"prompt_tokens":40,"completion_tokens":13}`)
			manager, record := benchManager(t, listener, llamaEntry())

			sample := firstSample(t, manager.Bench(record, tasksOnly, nil))
			if sample.TTFT < 80*time.Millisecond {
				t.Errorf("the first token was timed at %s, want the first %s chunk at ~80ms, not the role", sample.TTFT, field)
			}
			if sample.Decode < 80*time.Millisecond || sample.Decode >= 150*time.Millisecond {
				t.Errorf("the window is %s, want the ~80ms from the first reasoning chunk to the last answer chunk", sample.Decode)
			}
			if sample.GenTokens != 13 {
				t.Errorf("the sample counted %d tokens, want the server's 13", sample.GenTokens)
			}
			if want := 12 / sample.Decode.Seconds(); sample.DecodeRate != want {
				t.Errorf("the decode rate is %.3f, want completion_tokens less one over the window (%.3f)", sample.DecodeRate, want)
			}
		})
	}
}

// A role-only opening delta is not the first token: a stream that opens with it
// and writes later starts its window at the first text, and one that never
// writes measured nothing.
func TestARoleOnlyDeltaDoesNotStartTheWindow(t *testing.T) {
	listener := chatStreamer(t, []chatEvent{
		{delta: `{"role":"assistant","content":""}`},
		{after: 100 * time.Millisecond, delta: `{"content":" a"}`},
		{after: 10 * time.Millisecond, delta: `{"content":" b"}`},
	}, `{"prompt_tokens":40,"completion_tokens":2}`)
	manager, record := benchManager(t, listener, llamaEntry())

	sample := firstSample(t, manager.Bench(record, tasksOnly, nil))
	if sample.TTFT < 100*time.Millisecond {
		t.Errorf("the first token was timed at %s, want the first text at ~100ms rather than the role", sample.TTFT)
	}

	listener = chatStreamer(t, []chatEvent{{delta: `{"role":"assistant","content":""}`}}, `{"prompt_tokens":40,"completion_tokens":0}`)
	manager, record = benchManager(t, listener, llamaEntry())
	code := taskOf(t, manager.Bench(record, tasksOnly, nil), TaskCode)
	if len(code.Samples) != 0 || code.Err == nil || !strings.Contains(code.Err.Error(), "streamed no tokens") {
		t.Errorf("a stream of nothing but the role came back as %d samples and %v", len(code.Samples), code.Err)
	}
}

// A stream without usage, or with no completion_tokens in it, fails the sample:
// the token count is the server's to give, and chunks are not tokens.
func TestATaskWithoutTheServersCountFails(t *testing.T) {
	text := []chatEvent{{delta: `{"content":" a"}`}, {after: 5 * time.Millisecond, delta: `{"content":" b"}`}}
	for _, test := range []struct {
		name, usage, want string
	}{
		{name: "no usage", usage: "", want: "streamed no usage"},
		{name: "no completion_tokens", usage: `{"prompt_tokens":40}`, want: "completion_tokens"},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener := chatStreamer(t, text, test.usage)
			manager, record := benchManager(t, listener, llamaEntry())

			result := manager.Bench(record, tasksOnly, nil)
			for _, task := range result.Tasks {
				if task.Measured() || task.Err == nil || !strings.Contains(task.Err.Error(), test.want) {
					t.Errorf("the %s task came back with %d samples and %v, want it failed on %q",
						task.Kind, len(task.Samples), task.Err, test.want)
				}
			}
			if !result.Failed() {
				t.Error("a bench that could count nothing reported itself as complete")
			}
		})
	}
}

// sampleAt is one task sample at a known rate and length.
func sampleAt(prompt, round int, rate float64, tokens int) BenchSample {
	run := BenchRun{GenTokens: tokens}
	if tokens > 1 {
		run.Decode, run.DecodeRate = time.Second, rate
	}
	return BenchSample{Prompt: prompt, Round: round, BenchRun: run}
}

// A kind's row is the median of its samples' rates with the lowest and highest
// beside it, and the mean of the tokens they wrote.
func TestAKindReportsItsMedianRangeAndTokens(t *testing.T) {
	task := benchTaskOf(TaskCode, []BenchSample{
		sampleAt(1, 1, 80, 600), sampleAt(3, 1, 100, 450),
		sampleAt(1, 2, 70, 600), sampleAt(3, 2, 90, 450),
	}, nil)

	if task.Median != 85 || task.Lowest != 70 || task.Highest != 100 {
		t.Errorf("the kind reports %.1f (%.1f–%.1f), want the median 85 of 70–100", task.Median, task.Lowest, task.Highest)
	}
	if task.GenTokens != 525 {
		t.Errorf("the kind wrote %.1f tokens, want the mean of its samples (525)", task.GenTokens)
	}
	if !task.Measured() || task.LeftOut() != 0 {
		t.Errorf("a kind of four rated samples reports Measured=%v and %d left out", task.Measured(), task.LeftOut())
	}
}

// A sample with no rate — an answer of a single token — is not a zero: it is
// left out of the median, and the kind counts it. A kind with no sample that
// has a rate is a hole, as one whose requests all failed is.
func TestASampleWithNoRateIsLeftOut(t *testing.T) {
	task := benchTaskOf(TaskProse, []BenchSample{
		sampleAt(2, 1, 80, 600), sampleAt(4, 1, 0, 1),
		sampleAt(2, 2, 90, 600), sampleAt(4, 2, 100, 600),
	}, nil)
	if task.Median != 90 || task.Lowest != 80 || task.Highest != 100 {
		t.Errorf("the kind reports %.1f (%.1f–%.1f), want the median 90 of the three rated samples", task.Median, task.Lowest, task.Highest)
	}
	if task.LeftOut() != 1 {
		t.Errorf("the kind counts %d samples left out, want the one-token answer", task.LeftOut())
	}
	if want := (600.0*3 + 1) / 4; task.GenTokens != want {
		t.Errorf("the kind wrote %.2f tokens, want %.2f — the one-token answer is still what was written", task.GenTokens, want)
	}

	single := benchTaskOf(TaskProse, []BenchSample{sampleAt(2, 1, 0, 1), sampleAt(4, 1, 0, 1)}, nil)
	if single.Measured() {
		t.Error("a kind whose every answer was a single token reports a rate")
	}
	if single.Err == nil || !strings.Contains(single.Err.Error(), "prose: no answer was longer than a single token") {
		t.Errorf("a kind whose every answer was a single token carries %v, want that as its reason", single.Err)
	}
	if task.Err != nil {
		t.Errorf("a kind with a rate and nothing refused carries %v", task.Err)
	}
	result := BenchResult{Tasks: []BenchTask{task, single}}
	if !result.Failed() {
		t.Error("a bench with a kind that has no rate reported itself as complete")
	}
}

// An answer of several tokens that arrived in one chunk has no time between its
// tokens, so it has no rate either — and it is said as that, not as a single
// token. A kind with both kinds of unrated sample names both.
func TestAnAnswerInOneChunkIsLeftOutAsThat(t *testing.T) {
	oneChunk := BenchSample{Prompt: 4, Round: 1, BenchRun: BenchRun{GenTokens: 600}}

	task := benchTaskOf(TaskProse, []BenchSample{sampleAt(2, 1, 80, 600), oneChunk}, nil)
	if task.LeftOut() != 1 || task.Median != 80 {
		t.Errorf("the kind left out %d samples with a median of %.1f, want the one-chunk answer out of a median of 80", task.LeftOut(), task.Median)
	}
	if want := "an answer that arrived in one chunk has no time between its tokens to measure a rate over"; task.LeftOutWhy() != want {
		t.Errorf("the kind says %q, want %q", task.LeftOutWhy(), want)
	}
	if single := benchTaskOf(TaskProse, []BenchSample{sampleAt(2, 1, 80, 600), sampleAt(4, 1, 0, 1)}, nil); single.LeftOutWhy() != "an answer of a single token has no rate" {
		t.Errorf("a one-token answer is explained as %q", single.LeftOutWhy())
	}

	for _, test := range []struct {
		name    string
		samples []BenchSample
		want    string
	}{
		{name: "every answer in one chunk", samples: []BenchSample{oneChunk, oneChunk},
			want: "prose: every answer arrived in one chunk, so there is no time between its tokens to measure a rate over"},
		{name: "one chunk and one token", samples: []BenchSample{oneChunk, sampleAt(2, 1, 0, 1)},
			want: "prose: every answer was a single token or arrived in one chunk, so there is no time between tokens to measure a rate over"},
	} {
		t.Run(test.name, func(t *testing.T) {
			hole := benchTaskOf(TaskProse, test.samples, nil)
			if hole.Measured() || hole.Err == nil || hole.Err.Error() != test.want {
				t.Errorf("the kind reports Measured=%v and %v, want a hole carrying %q", hole.Measured(), hole.Err, test.want)
			}
		})
	}
}
