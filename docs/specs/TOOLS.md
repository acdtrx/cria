# TOOLS — detection and degradation

cria orchestrates tools the host already has and installs nothing (`docs/cria.md`,
principle 1). This spec owns how tools are found, verified and reported, and what
each one's absence disables.

## Detection (settled 2026-08-18)

- Each managed tool — `llama-server`, `mlx_lm.server`, `vllm`, `splash`, `hf` — resolves via the
  `config.toml` `[tools]` override first, `PATH` lookup otherwise
  (`docs/specs/CONFIG.md`). The check runs at every cria invocation and reports:
  found (with the resolved path) or missing (with what that disables).
- `ps` and `lsof` ship with the OS and are assumed present; their absence degrades
  only foreign-server detection and port attribution.

## Per-tool contract

- **`llama-server`** — missing: llama entries and the router stay visible but
  unstartable, marked with the reason (one program serves both, so a binary cria
  cannot use disables both). Present: the cache check below must pass for llama
  serving to be enabled, and the router mode check for the router.
- **`mlx_lm.server`** — missing: mlx entries stay visible but unstartable; normal
  on non-Apple hosts and reported without alarm.
- **`vllm`** (settled 2026-09-24) — missing: vllm entries stay visible but
  unstartable; normal on hosts without an NVIDIA GPU (every Mac) and reported
  without alarm. **Presence is the whole contract**: nothing cria asks of vLLM
  (health, `/v1/models`, the OpenAI endpoints) is tied to a version, so there is
  no version gate until a real incompatibility is found. **No probe exec at
  all**: `vllm --version` imports torch and takes seconds, and the check runs on
  the TUI's startup path. cria passes vLLM no environment of its own — the
  install must run from any environment cria is started in
  (`docs/BACKENDS.md#vllm`), and on hosts where a login shell is what puts it on
  `PATH`, `[tools] vllm` names it by absolute path.
- **`splash`** (settled 2026-12-12) — missing: splash entries stay visible but
  unstartable; normal anywhere but Apple silicon and reported without alarm.
  **Presence is the whole contract, with no probe exec**: nothing cria asks of
  Splash (`/ready`, the OpenAI endpoints) is tied to a version, and it releases
  every few days, so a version gate would be chasing it. `splash --version`
  answers in 0.2 s, so a gate costs little the day a real incompatibility is
  found. Homebrew installs it in `/opt/homebrew/bin`, which a non-login SSH
  shell does not have on `PATH`; such a host names it under `[tools] splash`
  (`docs/BACKENDS.md#splash`).
- **`hf`** — its job is authentication (`hf auth login`); cria reads the
  resulting token (`HF_TOKEN` env var first, else the token file under the
  huggingface home) and exports it to servers it launches. cria execs it for one
  thing only (settled 2026-11-16): deleting files whose bytes live in hf's shared
  blob store, a format hf owns (`docs/specs/CACHE.md`, Deletion). Missing `hf` is
  advisory: gated repos will fail to fetch until the user authenticates, and a
  delete through the shared store leaves those bytes for `hf cache prune`.

## A program an entry names (settled 2026-12-26, user)

An entry, or one of its options, may name the program that serves it
(`docs/specs/CONFIG.md`, The program an entry names). That program is the
entry's tool, and the backend's own is not asked about for it:

- **The entry is startable or not by its own program.** A host with no
  `llama-server` on `PATH` still starts a llama entry that names a usable one,
  and an entry whose program is gone is unstartable beside entries that start.
- **Presence is checked wherever the entry is read**: the file exists, is not a
  directory and is executable — the test a `[tools]` override gets. It costs
  one `stat`, so the TUI asks it on every tick like the rest of the tree. The
  mark is the one a missing tool gets: the refusal in the entry's detail, where
  the command line would be. Rows carry none, and `cria list` does not ask.
- **Nothing is stopped that could not be started again.** Before a restart
  stops a server, and before validate displaces one, cria checks that the
  program the launch to come needs is one it may use, and refuses otherwise
  with the server still running. It is the start's own check, the exec
  included: a private build is deleted, or rebuilt to one cria refuses, far
  more often than a host loses its `llama-server`, and a check for presence
  alone would stop the server and then refuse to start it. Both are deliberate
  actions, off the path cria opens on, so one run of the program is affordable.
- **What needs an exec is asked at the start, before the spawn.** A llama
  entry's program is asked the cache question below, and refused on the same
  three verdicts with the same wording, naming the program. It is not asked
  when cria opens: the check runs on the TUI's startup path, and one exec per
  entry that names a program would be paid by every invocation. Until a start
  asks, such an entry reads as startable.
- The report and the tools pane are the host's tools and do not list it: it is
  one entry's, and that entry's detail shows it.
- The version a launch records (below) is this program's.
- **A script entry's program is its only tool** (`docs/specs/SERVE.md`,
  Script-served entries): there is no `[tools]` key for it, no `PATH` lookup,
  no row in the report and no recipe in the install guide. It is asked
  `--version` at the launch like every program, and nothing else.

## The install guide (settled 2026-09-24)

- `docs/BACKENDS.md` holds one recipe per managed tool: what to install and how,
  the version gotchas, the `[tools]` line, and how to confirm cria sees it. Its
  headings are exactly the tool names, so each has a stable GitHub anchor
  (`#llama-server`, `#mlx_lmserver`, `#vllm`, `#splash`, `#hf`).
- **Every *missing* fix links its recipe**: the fix stays one line — the install
  action, the `[tools]` key, then
  `https://github.com/acdtrx/cria/blob/main/docs/BACKENDS.md#<anchor>`. A test
  pins that every linked anchor is a heading in the guide. Outdated and
  unverified llama-server fixes keep their own specific text: the guide is for
  installing, not for diagnosing a build. A refused `[tools]` override answers
  with the config mistake, not the guide.
- **A doc, not a command**: readable on GitHub before anyone installs cria, and
  no code to keep in step. Rejected: a `cria --backends` command — a terminal
  copy of prose that goes stale in two places; revisit only if the guide is
  repeatedly wanted from the terminal, and then as a section of `cria docs`.
- The guide states versions as "what was verified, when", never as
  requirements — except the ones this spec enforces (llama.cpp build ≥ 8498,
  the router flag).

## The version a launch records (settled 2026-12-22, user)

- Just before it spawns a server, cria runs that server's program with
  `--version` and keeps what it printed, on either stream, in the server's
  record (`docs/specs/SERVE.md`, State records). It is the same for every
  engine, llama-server included, and it happens at every start — from the CLI,
  the TUI or `cria remote` — so the record names the program that was launched,
  not the one found when some cria process began.
- **It is kept as printed and never read** (`docs/cria.md`, principle 6):
  trimmed, cut at a fixed length, and nothing in it is parsed. Whoever records
  a result reads the release out of it. The build number the cache check
  compares (below) stays that check's own reading; the two are not shared, since
  one is a gate and the other a note.
- **It never stands in the way of a start.** The run is bounded, and a program
  that takes no `--version`, prints nothing, exits badly or does not answer in
  time leaves the record's version empty; the server is spawned all the same.
- This is the launch's run, not the check's: the check still probes
  `llama-server` alone, and `vllm`, whose `--version` imports torch and takes
  seconds, is still not run on the TUI's startup path — only ahead of a start
  that itself takes minutes.

## The llama-server cache check (settled 2026-08-18)

- Verified by querying `llama-server --version` and comparing against the first
  build that stores `-hf` downloads in the standard hub cache: **b8498**
  (2026-03-24), the release of PR
  [ggml-org/llama.cpp#20775](https://github.com/ggml-org/llama.cpp/pull/20775)
  "common : add standard Hugging Face cache support" — older builds kept a
  private `~/.cache/llama.cpp` (pinned 2026-08-18).
- A too-old build **disables llama serving entirely**, not just a warning: with a
  private download cache, launching by Hub reference would put bytes where cria's
  cache view, download progress and surgery cannot see them — breaking the
  single-source-of-truth principle. The report names the fix: upgrade llama.cpp.
- An unverifiable build still disables llama serving — loud-and-absent over
  silent-and-plausible (CODING-RULES §4) — but the report distinguishes the
  three ways of not knowing (amended 2026-08-18, after a busy machine's killed
  probe was answered with "upgrade llama.cpp" about a current build): a probe
  that could not *run* retries once and then advises retrying, not upgrading; a
  probe that ran but printed no recognizable build advises checking the banner
  by hand; only a build that was actually read and is actually old gets the
  upgrade advice.

## The llama-server router mode check (settled 2026-08-31)

- Router mode is a second question about the same binary: cria reads
  `llama-server --help` for `--models-preset`, the flag that turns it into a
  router. A build that does not name it predates router mode and is refused for
  the router alone — llama entries still serve fine on it — with what it lacks and
  the upgrade that clears it.
- **The binary's own help, not a build threshold**: the question is whether *this*
  binary takes the flag, and it is the one that can answer. The hub-cache check
  above keeps its build number because that one is about behavior a flag does not
  reveal.
- The probe runs once per invocation and only for a llama-server cria may
  otherwise use: a binary already refused is refused for the router too, and asking
  it a second question would learn nothing while costing every invocation an exec.
- The router's verdict is **derived** from the llama-server finding rather than
  listed beside it: one program to install, one row to read.

## Degradation principle

Absence disables features, never hides declared config: entries of a missing
backend remain listed, marked unstartable with the reason. The tool check's
findings surface in the TUI (display details are a `docs/specs/TUI.md` open item)
and a missing tool named at the moment of a refused start (`docs/specs/SERVE.md`).
