# Bench tasks — decode on code and on prose

`cria bench` has one decode task, a seeded story sent as a raw completion, and a
drafting engine's rate depends on what is written and on how it is asked: the
story gave Splash 46 tok/s on Qwen3.8-27B where the code and prose prompts of
qwen4-metal's `scripts/engine-bench.py` had given 80–87. This feature adds those
four prompts to the bench as its headline decode numbers, sent through the chat
endpoint, and keeps the size sweep for prefill and for decode at depth.

The prompts are taken verbatim from `../qwen4-metal/scripts/engine-bench.py`
(`PROMPTS`). Nothing else of that script comes along: not its sampling fields,
not `cache_prompt`, not llama's `timings`, not its prefill filler.

**Specs:**

- `docs/specs/SERVE.md`, Benchmarking
  - The bench has two parts, tasks then sweep, behind one warmup.
  - Decode by task: the four prompts, the chat endpoint, 600 tokens, seed 1234,
    two rounds, the median per kind with its lowest and highest.
  - Reasoning deltas are content chunks.
  - The seed is the only sampling field sent.
  - The sweep's decode is shown as decode at depth.
- `docs/specs/CLI.md` — `--only tasks|sweep`; the sizing flags belong to the
  sweep; the exit code and `--json` cover the tasks; the smallest size reads 96,
  as the code and `docs/specs/SERVE.md` already have it.
- `docs/specs/TUI.md` — the bench pane's log carries the per-task table.
- `docs/BACKLOG.md` — "Bench decode on code and on prose" is resolved by
  milestone 1 and removed with it.

## Milestones

### 1. `cria bench` measures the tasks

Acceptance:
- Request tests against a fake server:
  - a task is one POST to `/v1/chat/completions` whose body has the entry's
    request model, one user message holding the prompt unchanged, `stream` true,
    `stream_options.include_usage` true, `max_tokens` 600 and `seed` 1234, and
    no other sampling field;
  - a default bench sends the warmup, then eight task requests (the four
    prompts in order, then the four again), then the sweep's requests, never
    two at once;
  - a prompt whose first request failed is not sent in the second round, and
    the other prompts are;
  - the sweep's requests are what they were: `/v1/completions`, no seed.
- Stream tests:
  - a stream whose first chunks carry text only in `delta.reasoning_content`,
    and one that carries it only in `delta.reasoning`, time their first token at
    the first such chunk and their last at the last chunk with text in any of
    the three fields;
  - the decode rate is `usage.completion_tokens` less one over that window, when
    the stream delivers several tokens per chunk too;
  - a stream with a role-only first delta and no text does not start the window;
  - a stream without usage, or with no `completion_tokens`, fails the sample.
- Result tests:
  - four samples of a kind at known rates report their median, lowest and
    highest;
  - four samples of a kind report the mean of their tokens written;
  - a sample with no decode window is left out of the median; the result counts
    it, and the CLI prints the kind and how many were left out;
  - a kind that lost one prompt's samples reports the median of the rest and
    carries the reason;
  - a kind whose every request failed has no rate and carries the reason; the
    other kind and the sweep are still measured, and the bench reports failed.
- CLI tests:
  - the default output prints a task table (one row per kind: median, range,
    tokens written) above the size table, and the size table's decode column is
    labelled as decode at depth;
  - `--only tasks` sends no sweep request and prints no size table; `--only
    sweep` sends no task request and prints no task table;
  - `--only tasks` with `--sizes`, `--runs` or `--gen`, and `--only` with any
    other value, exit 2 and name the flag;
  - `--json` has a `tasks` array beside `sizes`, with the keys
    `docs/specs/CLI.md` names for a kind and for a sample; with `--only` the
    part not run is an empty array;
  - exit 1 when a kind has no sample with a rate (every request failed, or
    every answer was a single token), 0 when every kind and every size
    measured;
  - `cria --help` lists `--only`; the usage line and the help show
    `--sizes 96,4096,16384` and name 96 as the smallest size.
- Live, when the user clears it and on the machine they name, against one
  llama server and one Splash server: `cria bench <id> --only tasks` prints a
  rate for both kinds, and `cria bench <id>` prints both tables. An mlx server
  is not part of it (ruled 2026-12-15, user; `docs/BACKLOG.md`, Serve).
  On a thinking model whose stream carries reasoning deltas, the task row
  shows a rate, and its tokens are 600 unless the model stopped by itself.

### 2. The bench pane shows the tasks

Acceptance:
- TUI tests: the spec the pane hands to the bench asks for both parts with the
  default sweep; its log entry shows the task table above the size table; a
  kind that was not measured shows its reason, and samples left out are
  counted; the progress line names the task and the round while the tasks run;
  the notice a bench ends with names the kinds and sizes not measured.
- Live, when the user clears it: a bench from the pane against a running server
  ends with both tables in the log.

## Not in this feature

- Draft acceptance per task: it is llama's `timings`, which the bench does not
  read.
- Tasks at depth (a code task behind a long context).
- Changing the sweep's sizes or its filler.
