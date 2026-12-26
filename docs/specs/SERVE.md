# SERVE — server lifecycle

Servers outlive the TUI and there is no daemon (`docs/cria.md`, principle 3): cria
spawns them detached, records what it did, and any later cria invocation re-attaches
by reading those records back. This spec owns the lifecycle contract — start,
observe, stop, re-attach — and the runtime state records behind it.

**Per-engine knowledge is not the lifecycle's** (settled 2026-08-31): which
program serves an entry, how its model is named on that program's command line,
which endpoints it publishes, whether a green server has already loaded its
weights, and whether a quantization qualifies its model reference are one
implementation per way of serving in `internal/engine`. The lifecycle asks; it
never branches on the backend, and a backend no engine claims is refused at the
first question rather than answered with another engine's endpoints.

**The name a request carries is the engine's answer too** (settled 2026-12-12):
every completion cria sends — the warm, validate's proof, a bench run — names the
model as that engine's API knows it. llama-server, mlx_lm.server and vLLM are
sent the repo; Splash lists its model exactly as `--model` was written,
`repo:quant`, and answers 404 to the bare repo (probed 2026-12-12). Rejected:
`repo:quant` for every engine — it changes three engines' requests to fix one.

## Process model (settled 2026-08-18)

- A server is spawned detached in its own session, stdout and stderr to its log
  file, with `HF_TOKEN` exported when the `hf` token file exists (env, never argv).
  cria is free to exit at any moment; nothing about a running server depends on a
  cria process existing.
- The identity is captured right after the spawn, and re-asked briefly while the
  command line settles (amended 2026-08-18): a script-installed server re-execs
  through its interpreter within milliseconds — a uv shim does it twice — and an
  identity captured mid-exec would read a healthy server as exited forever.
  Capture waits, bounded, until the command names the launched program or the
  pid is gone; only then does the record take the match-nothing zero identity.
  For an engine whose server replaces its command line the capture asks the
  liveness question instead (Liveness; amended 2026-12-12): of Splash's three
  command lines only the first, some 60 ms long, names the path cria launched,
  and a capture that missed it would record a healthy server as exited.
- Exit codes of detached servers are unobservable by design (they reparent away);
  the log tail is the crash evidence, never a collected exit status. A cria
  that outlives a server it spawned — the TUI, the listener — collects that
  dead child so it does not linger in the process table, and keeps no exit
  status from it (amended 2026-12-22): what a face can say about a server must
  not depend on which cria happened to start it.

## State records

- One JSON record per running server at
  `~/.local/state/cria/servers/<entry-id>.json`, written at spawn: entry id,
  backend, repo (and quant), pid, the pid's own start time, port, host, the full
  composed command line, log path, launch timestamp — and, for an entry with
  choices, the picks the launch composed (settled 2026-08-22): what runs is a
  combination, and the record is where a combination's identity lives.
- **A record carries two facts for whoever asks later what served** (settled
  2026-12-22, `docs/specs/REMOTE.md`): what the backend's program printed for
  `--version` just before the spawn (`docs/specs/TOOLS.md`, The version a launch
  records), and the entry's `client` table as the launch resolved it
  (`docs/specs/CONFIG.md`, The client table). Both are the launch's, so neither a
  program upgraded under a running server nor an entry edited after the start
  changes what the record says. Every start records them, whichever face asked
  for it, and the router's start records its version too. A record without
  them is an older cria's and reads as empty on both, never as a file to
  refuse.
- **A record says what its server was started to serve, and there are two answers**
  (settled 2026-08-31): one entry's server serves a model, named by `repo` (and
  `quant`); an engine's own server serves the models a composed preset lists, and
  carries `preset` instead, with the engine's id where an entry id stands. Exactly
  one of the two is set — a record with both, or neither, is refused on read.
- Records are **self-contained**: status and stop never need the config tree, so
  editing or deleting an entry never confuses its already-running server.
- An entry runs once at a time; its record is replaced on the next start.

## Liveness (settled 2026-08-18)

A record is **live** when its pid exists *and* the process identity matches the
record: the start time agrees exactly (a reused pid never impersonates a dead
server), and the command line agrees on its **arguments** rather than its
program path (amended 2026-08-18: a running process can rewrite its own argv[0]
without becoming another process — macOS re-execs framework Python through
Python.app moments after spawn, which every `mlx_lm.server` does, so a
whole-command comparison read healthy MLX servers as exited; a command with no
arguments falls back to the whole-string comparison). Otherwise the record is
**exited**. A process that has exited and has not yet been collected by the cria
that spawned it is gone (amended 2026-12-26): it keeps its pid and start time
in the process table, which is all a script entry is matched on, and a stop
would otherwise wait out its grace on a process that no longer runs.

- Exited records are kept — they are the crash report: the TUI and `cria status`
  show "exited" with the log tail one keypress away. An exited record disappears
  when its entry starts again or the user dismisses it. A deliberate stop removes
  the record on confirmed exit; only crashes leave one behind.
- **A server that replaces its own command line is matched on its program, not
  its arguments** (amended 2026-12-12). Splash's pid runs three command lines in
  its first half second — the `splash` script, its launcher, then the server,
  whose arguments the launcher rewrites (`--host 0.0.0.0` arrives as
  `--host=0.0.0.0`, beside paths the launcher resolved) — and when the model is
  still to be fetched the last exec comes minutes later, possibly after the cria
  that started it has exited (probed 2026-12-12, Splash 1.8.0). Which engines do
  this is each engine's own answer. For such a record the start time still has
  to agree exactly, and the command line has to be one of the two shapes the
  server takes: it **ends with the arguments cria launched it with** — the
  script and the launcher both carry them verbatim — or **one of its words is a
  path to the engine's program** (`--binary …/engine/splash`: the server names
  the engine it runs, a file called `splash` in every install). Every other
  engine keeps the argument match. Rejected: `splash` anywhere in the command
  line (user, 2026-12-12: not too broad) — the launcher's line contains it only
  because of where Homebrew installs Splash, so it is wider than needed and not
  dependable either; the start time alone for every engine — it loosens the
  rule for three engines that never needed it; capturing the identity again
  once the command settles — the exec can come after cria is gone.

- **A script entry's server is matched on its pid and start time alone**
  (settled 2026-12-26; Script-served entries, below): what the script's pid goes
  on to run is the script's own, so its command line is not compared.

## Phases

`starting` → (`downloading` →) `running`, with `unhealthy` and `exited` as the
failure states.

Derive the phase in this order; the first that holds wins:

- `exited` — the record no longer names the live process cria launched.
- `running` — the backend's documented health signal is green (2xx) now:
  llama-server's and vLLM's `/health`; Splash's `/ready`; for a backend without a
  health endpoint, and for a script entry, a successful response from a
  documented endpoint (`/v1/models`). Splash's is `/ready` and not its `/health` (settled
  2026-12-12): `/health` says only that its HTTP listener is up, while `/ready`
  follows the engine — 503 while it drains for a stop or relaunches an engine
  that failed (read in 1.8.0's server).
- `unhealthy` — red now, after this server answered green at least once. Remember the
  green per entry and pid, for this cria invocation only, never persisted: a restarted
  entry is a new pid with its own start window, and a fresh cria that finds a red
  server reads it as starting until it sees one green.
- `downloading` — never green yet, and the entry's model is not fully present in the
  cache, **or a copy of it is landing** (amended 2026-08-19: an upstream
  re-upload makes the server silently re-fetch a changed blob while the old
  copy still reads complete — that start showed as "starting" and got killed as
  stuck). A partial whose blob name matches the entry's current Hub oid is this
  entry's download, and progress then counts the landing copy's bytes; when the
  Hub cannot say, any unfinished download in the entry's repo counts — coarser,
  never louder. An ordinary start of a cached, unchanged model asks the Hub
  nothing. Otherwise progress renders as on-disk cache bytes versus Hub-API
  sizes (filesystem observation; when the Hub API is unreachable, bytes show
  without a total). The server does the fetching; cria only watches the cache.
- `starting` — never green yet, and the model is in the cache: llama-server answers
  503 at `/health` for as long as it loads a model, and that is starting, never
  unhealthy. Splash holds its port without answering while it loads, so a probe
  times out rather than being refused (probed 2026-12-12) — starting all the
  same.

Observation is polling by nature (HTTP probes, `ps`); the TUI refreshes on a short
interval, CLI status is a one-shot probe. Health probes go to loopback when the bind is
`0.0.0.0`, to the bound address otherwise (`docs/specs/CONFIG.md`).

## Start

1. Validate the entry and resolve its picks (settled 2026-08-22): explicit
   one-shot picks over stored picks over config defaults, per choice; an unknown
   choice or option refuses up front, naming the valid ones. Refuse if the
   entry's tool is missing (naming the tool and what its absence disables) or
   the entry is already running. The tool is the program the resolved launch
   names, where it names one (amended 2026-12-26, `docs/specs/TOOLS.md`, A
   program an entry names).
2. Check the port. Held by a live record → refuse: stop that entry first. Held by
   anything else → refuse with the holder's pid, command line and working
   directory (`lsof` + `ps`); the TUI offers the kill. A script entry's start
   over a port that answers with no holder cria can name waits for it to go
   quiet (amended 2026-12-26, Script-served entries).
3. Compose the command (`docs/specs/CONFIG.md`), spawn detached, write the record.
4. `cria start <id>` returns once the record is written; `--wait` blocks until the
   phase settles (`running` → exit 0; `exited`/`unhealthy` → non-zero) — agent
   validation in one command. A green verdict is corroborated by attribution
   (amended 2026-08-18): the pid listening on the port must be the pid cria
   spawned — a green answered by some other process fails the wait naming both
   pids. Attribution that cannot be obtained degrades to a note, never a
   failure: the health signal is primary, `lsof` corroborates. **An
   observation that gets no answer is asked again** (settled 2026-12-27): a
   `ps` that times out says nothing about the server, and the wait gives up
   on it only when nothing has answered for 30 seconds. On a cluster's head
   busy reading a model on two nodes, one `ps` slower than its 3 s ended the
   wait for a start that was fine and went green; eight other starts that
   night never met it. The wait is
   bounded: a start still downloading its model gets 30 minutes (the network's
   budget, selected by the `downloading` phase and kept once seen); a cached
   model gets its **engine's start window** (amended 2026-09-24) — 2 minutes for
   llama-server, mlx_lm.server and the router, which are green within seconds
   of loading, and 15 minutes for vLLM, which binds its port only after load,
   torch.compile, CUDA-graph capture and memory profiling (measured on a DGX
   Spark, 27B NVFP4 at 256K context: ~5 min with warm compile caches, 6–8.5 min
   cold; larger models compile longer), and 15 minutes for Splash (settled
   2026-12-12, user): a cached 27B Q4 was ready 9.5 s after its spawn on the
   dev Mac, but a first start also fetches the model's draft repo, which cache
   presence does not count (`docs/BACKLOG.md`), and calibrates once per
   machine; and 30 minutes for a script entry, which is also not asked the
   attribution question (settled 2026-12-26, Script-served entries). A single
   fixed 2-minute window failed
   healthy vLLM starts; the window stays bounded so a wedged start is still
   reported. `cria validate` waits under the same budget.
5. Lazily-loading backends are **warmed by default** (settled 2026-08-18):
   mlx_lm.server answers green before loading any weights, so a green `--wait`
   sends one minimal completion (`POST /v1/completions`, one token, the
   record's own model reference — never an empty prompt, which wedges the
   server; found by live probing) and reports only after it answers: green
   means loaded, under its own generous budget. The warm first waits for the
   server's health signal within that budget (amended 2026-08-19: the TUI fires
   the warm right after the spawn, and mlx binds its port seconds later — a
   completion sent into that gap read as "connection refused" for a server that
   was loading fine); a pid that dies during the wait ends it silently — the
   box shows exited, the log is the evidence. The TUI fires the same warm in
   the background after an mlx start. llama loads at startup and is never
   warmed; nor is vLLM, which binds its port only once its engine has loaded
   (probed 2026-09-24), so its green is already loaded; nor is Splash, which
   accepts connections only once its weights are loaded (probed 2026-12-12).
   Splash's idle release (`--idle-release`, 10 minutes by default) frees the
   weights again while `/ready` stays green, and the next request restores
   them — 2.7 s for a 27B Q4 — so a released server is running, and cria
   neither prevents nor undoes the release. Which backends load
   lazily is their engine's own answer. A no-wait start
   cannot carry the request and says so in a note.

No GPU-competition check (settled 2026-09-24, user): a start never refuses because
another process holds the GPU. Which servers share a machine is the user's call, as with
two llama-servers on different ports.

## Stop

- SIGTERM, a short grace period, then SIGKILL; the record is removed once the
  process is confirmed gone. The TUI shows "stopping" in between; a kill keybind
  skips the grace.
- `cria stop` with no argument stops the only running server; with several
  running, the entry id is required.
- **The grace is the engine's answer** (amended 2026-12-26): ten seconds for
  every server that is a process on this host, sixty for a script entry, whose
  teardown may reach other machines (Script-served entries).
- **Signals go to the spawned server's process group** (amended 2026-09-24).
  A server cria spawned leads its own session, so `kill(-pid)` reaches it and
  everything it started — vLLM's engine core, the router's child servers. On
  dgx a SIGKILL to vLLM's pid alone orphaned its engine core holding ~84 GB,
  while SIGTERM to the group cleared everything. A Splash server is two
  processes in one group as well, a frontend and the engine it starts: both
  were gone 0.3 s after the group's SIGTERM (probed 2026-12-12). Whether the server is gone is
  still asked of the recorded pid; a group already empty (ESRCH) reads as gone.
  The kill offered on a foreign port holder stays pid-only: cria did not make
  it a group leader, so a group signal could miss it or reach someone else's.

## Logs

- One log file per launch: `~/.local/state/cria/logs/<entry-id>-<timestamp>.log`.
  At each launch, older logs of the same entry are pruned to the newest
  `logs_kept` (`config.toml`, default 3) — retention by count, no rotation
  machinery. Logs are displayed as a raw tail and never parsed (`docs/cria.md`,
  principle 6).
- **The count is tree-wide and settable** (settled 2026-10-11): one `logs_kept`
  in `config.toml` governs every entry and the router. Three is too few when a
  model is swapped out and back several times in one sitting — the log of the run
  before the swaps, still under analysis, gets pruned. The minimum is 1: the
  launch being made always keeps its own log. Rejected for now: a per-entry
  override — nothing has asked for one.

## The router (settled 2026-08-31)

One `llama-server` per host, started in router mode: it supervises a child server
per model it holds and proxies all of them on one port (probe-verified
2026-08-31). cria starts, watches and stops that one process and never manages its
children one by one — a stop's group signal ends them with it (Stop), and which
models it holds is asked through the router's documented API.

- **It is not an entry.** No `models/<id>.toml` declares it; it is configured by
  `engines/router.toml` and started as itself (`cria router start`,
  `docs/specs/CLI.md`). One router per host, on a port of its own beside the
  entries' — a busy port refuses exactly as a start's does, naming a managed
  holder to stop or a foreign process to deal with.
- **Engine-scoped state lives in a subfolder per engine** (settled 2026-08-31):
  `~/.local/state/cria/engines/router/` holds `preset.ini`
  (the composed preset), `server.json` (the record) and `logs/router-<stamp>.log`
  (the newest `logs_kept`, the same retention entries get). Entry records and logs stay
  where they are — an entry's server is still an entry's — so nothing moves and
  nothing needs cleaning up. The router's logs live under its own folder rather
  than beside the entries' so an entry named `router` can neither prune them nor
  be pruned by them.
- **The preset is runtime state, composed at every start and never edited.** The
  tree stays human-owned: `engines/router.toml`'s `args` become the `[*]` section
  of upstream's ini, a flag group with its dashes stripped (`-ngl 99` → `ngl = 99`,
  a bare flag → `key = true`). cria owns no key mapping — upstream canonicalizes
  its own aliases (probe-verified 2026-08-31) — and writes no comments into the
  file, because that parser judges every line it reads. A flag that cannot be one
  key (written twice, carrying more than one value, or tokens before any flag)
  refuses the start by name, before anything on the host has changed.
- **Liveness and phases are every server's** (docs above): the pid is still the
  process cria launched, and its own `/health` answers. A router with no model
  loaded answers green — that is what routing means, and it is why the router
  loads nothing lazily and is never warmed. There is no `downloading` phase for
  it: it holds no weights, and a model's bytes are fetched by the child that
  serves it, when a request asks for one.
- **The tool check answers for router mode** (`docs/specs/TOOLS.md`): the same
  `llama-server`, asked whether this build takes `--models-preset`, so a build that
  predates router mode refuses up front instead of failing at the spawn.
- **Where a record lives is a function of the record** (settled 2026-08-31): an
  entry's server is recorded under its entry, an engine's own under its engine,
  and the record already says which it is. So stop, kill and dismiss take a
  record and need no second answer — the router is ended by the same escalation
  at the same pid as any server, and the file the confirmed exit removes is
  whichever of the two it lives in. Rejected: a stop of its own per engine — one
  call per place a record can sit is a dispatcher the record makes unnecessary.

### The models under the router (settled 2026-08-31)

Which entries the router serves is **state, not config**: the tree declares
entries, and a store of the router's own says which of them this host's router
holds and under which combination. The same entry can be a
llama entry with its own picks and a router model with different ones — that is
the point of holding them per engine, and it is why no entry key could express
inclusion (`docs/specs/CONFIG.md`).

- **The store is `~/.local/state/cria/engines/router/models.json`**, entry id →
  the picks it is held under. **The key is the inclusion**: an entry held at its
  config defaults is `{}` rather than absent, which is exactly where this store
  parts from `choices.json` — there, an entry picking nothing and an absent entry
  say the same thing.
- **A store cria cannot read refuses; it does not degrade.** A stale *pick* has
  the config default to fall back on, and nothing stands in for "which entries are
  included" — an empty answer would start a router serving nothing and look like a
  successful start. So a broken store refuses the start naming the path and the
  one-line fix, while a missing file is simply a fresh router.
- **Inclusion is never auto-pruned.** A pick naming an option the entry no longer
  has falls back to the config default; an included id whose entry is gone stays
  in the store and is reported against that id. A rename or a typo must not
  silently empty the router, and `cria router exclude` — which never reads the
  tree, for this reason — is the way out.
- **The preset is one section per included entry**, carrying the entry's args
  merged with the picked options' and **no engine level**. `engines/router.toml`'s
  `args` are the `[*]` block, which upstream applies under every section by its
  own documented precedence (command line > model section > `[*]`); merging them
  into each section would be cria doing upstream's job twice and would make every
  pick change a whole-file diff. Each section is named by the model reference and
  carries `alias = <entry-id>` — upstream normalizes a section's quant tag but
  passes an alias through as written, which is what makes the entry id the name
  clients send.
- **A model that cannot be carried is skipped, never fatal** (settled
  2026-08-31). One entry whose args are not expressible as preset keys would
  otherwise take every other model down with it. The verdict is per model and
  **every surface prints it** — a silently dropped model is a client's 404 hours
  later. Seven things skip one model: its args are not writable as preset keys (the
  three refusals above), its args set `alias` (cria writes that key itself, and
  two would hand upstream two answers), two models resolve to the same
  `repo:quant` (one section written twice — the later is skipped naming both
  entries), the tree no longer declares the id, its file no longer loads, an
  entry served by another program is included (`mlx` entries are served by
  `mlx_lm.server`; only llama entries can be in a llama-server router), or the
  combination it is held under names a `program` (amended 2026-12-26: the
  router is one `llama-server` and serves every model with itself. Rejected:
  serving it with the router's build and saying nothing — an entry names a
  program most often because the host's build cannot load its model). The
  engine file's own args remain the one thing that refuses the whole composition:
  that is the router's configuration, not one of its models.
- **The composition is pure**: it reads the store and the tree, writes nothing and
  asks no server, so it answers the same whether or not a router is running —
  what the *next* start would serve. A start returns it beside the record, so the
  caller reports what was actually written rather than composing a second time.

### What the router says its models are doing

Child processes are the router's own. cria never looks for them in the process
table: it asks the router, which publishes one row per model it holds
(`GET /models` — id, aliases, status).

- **Upstream's word is what is shown, and the phase map is deliberately
  partial** (settled 2026-08-31). The states are `downloading`, `downloaded`,
  `unloaded`, `loading`, `loaded`, `sleeping`. Three map onto cria's phases —
  `downloading` → `downloading`, `loading` → `starting`, `loaded` → `running` —
  and three have no true word in it: `downloaded`, `unloaded` and `sleeping` all
  mean the router holds this model with nothing resident, which is not
  `starting` (nothing is starting), not `exited` (nothing was launched) and not
  `running`. Those get **no phase at all**, and every surface prints the router's
  own word, which is what a reader wants anyway. Visible-and-absent beats
  plausible-and-wrong, and a state upstream adds later lands in the same place
  instead of being read as something cria knows. Rejected: widening `Phase` with
  a "held" value — it would reach `cria status --json`, the TUI's tone table and
  this document's phase contract for a state that is not a server's phase.
- **A listing cria could not get is a display fact, not an error** — the same
  shape a health probe has. A router still coming up has nothing to answer with
  yet, and the surfaces say so rather than claiming it holds nothing.
- **cria only ever addresses a model the router has just said it holds.** A name
  matches on alias *or* reference, and that check is what makes `?model=`
  addressing honest: `/slots` (and `/props`) transfer to one child by query
  parameter, so the llama engine's per-slot signal works under the router
  unchanged.
- **Load and unload are deliberate verbs** (`POST /models/load|unload`, body
  `{"model": "<name>"}`, under the same generous budget a warm gets). The router
  loads a model on the first request that names it — that autoload is the feature
  clients rely on — and these exist because a mechanism must be invocable on its
  own: a model wanted resident before the first request is a thing to ask for,
  not a thing to arrange by sending a fake completion.
- **Unload refuses a model that is answering a request right now**, with
  `--ignore-busy` as the override — the same gate, the same signal and the same
  spelling validate puts in front of displacing a busy server (Validate, below).
  That refusal is also what gives the per-model `/slots` addressing a real caller.
- **Eviction is upstream's and client-driven** (probe-verified 2026-08-31): at
  `--models-max N` the router keeps N models resident, and a request naming an
  N+1th stops one and starts the other. cria neither triggers nor prevents that —
  it is the swap the whole router mode exists for — and how many may be resident
  is a `router_args` flag rather than anything cria carries a default for
  (`docs/specs/CONFIG.md`). What cria shows is the result: the router's own word
  per model, changing under the refresh.
- **Discovery is upstream's and covers the whole HF cache** (observed in live
  use 2026-09-05): `GET /models` lists every cached model, and this build has
  no flag to narrow it — inclusion controls the preset and the aliases, never
  the listing. A client can therefore name any cached model and, within
  `--models-max`, autoload it; upstream's default of 4 is why a household
  `engines/router.toml` should set `--models-max` deliberately (the memory cap
  is the residency cap — nothing upstream is memory-aware).

## Script-served entries (settled 2026-12-26, user)

An entry with `backend = "script"` is served by a script its author wrote, named
by the entry's `program` (`docs/specs/CONFIG.md`, The program an entry names).
It is for a server cria has no engine for, and for one that does not run as a
process on this host: vLLM in containers across the nodes of a cluster was the
first. There is still one lifecycle. The script is the process cria spawns,
records, watches and signals, and the script makes whatever it starts live and
die with it.

**What the script owes cria.** This is the contract `cria docs` prints, for
whoever writes one:

- **Its command line** is `<program> --model <repo> --host <host> --port <port>`
  and then the launch's args, verbatim. `HF_TOKEN` is in its environment when
  the host holds one.
- **Options of its own are args like any other**: an image, a node count, an
  environment variable for its server. The script takes out the flags it knows
  and hands the rest to its server. cria cannot tell the two kinds apart and
  does not try, so an engine file, an entry and an option set and override them
  by the one merge. Rejected: a `--` between the script's options and the
  server's — in an args list it is a value of the flag before it
  (`docs/specs/CONFIG.md`, flag groups), so an option overriding that flag
  would take the separator with it.
- **It stays in the foreground for as long as its server serves**, and exits
  when the server, or any part of it on any machine, is gone. Its stdout and
  stderr are the log.
- **On SIGTERM it ends everything it started, wherever that runs, and then
  exits**, within the stop's grace.
- **A start first removes what an earlier run of the script left behind.** A
  SIGKILL cannot be trapped, and nothing else will remove it. Having removed a
  server that held its port, the script waits a second before it starts its
  own (settled 2026-12-26): cria tells the old server from the new one by
  seeing the port go quiet between them, and a server that binds the moment
  the old one leaves gives it nothing to see. Reviewed 2026-12-26: a script
  that served at once was refused five times in five.
- **Its server answers the OpenAI endpoints on that host and port** —
  `/v1/models`, `/v1/completions`, `/v1/chat/completions` — and names the model
  by its repo.
- **It serves the model from this host's Hugging Face hub cache**
  (`docs/cria.md`, principle 2). A copy another machine needs is the script's
  to check, and to refuse the start over.
- **`<program> --version` prints one line**, promptly: what serves, as its
  author wants it recorded (`docs/specs/TOOLS.md`, The version a launch
  records).

Run in a terminal and interrupted, the script leaves nothing running anywhere:
that is the whole of it, and how it is tried before cria ever starts it.

**What cria does differently**, each because the process it holds is not the
server:

- **Liveness is the pid and its start time.** The command line is not compared.
  Rejected for every engine on 2026-12-12 as looser than three known servers
  needed, it is the only rule that holds for a program cria has never seen: a
  script ending in `exec docker run` kept its pid under a new command line, and
  the argument match read it as exited 2 s after the spawn while its container
  went on loading the model, owned by nobody (probed 2026-12-26).
- **Health is `GET /v1/models` answering 2xx**: the one endpoint any
  OpenAI-compatible server has. A server that died behind a listener that still
  answers is the script's to notice, and its exit is how cria learns: with one
  of four nodes' containers removed, vLLM's head answered 200 on `/health` and
  on `/v1/models` for as long as it was asked, while a completion got no answer
  (probed 2026-12-26). No endpoint would have told cria.
- **A cached model has 30 minutes to go green.** Starts of a four-node DGX
  Spark cluster took 15 to 380 s (some forty starts, 2026-12), and the first
  after a reboot no longer than the next (3 min 50 s against 3 min 43 s, probed
  2026-12-26). The margin is for a model's first load on cold compile caches,
  which once outlasted vLLM's own ten-minute engine timeout and was not timed.
- **It is never warmed, and publishes no per-slot signal**: green is taken as
  loaded, validate's proof is a completion as for every backend, and a busy
  question is answered unverifiable.
- **The wait for green asks no attribution.** The listener is a process the
  script started, often another user's and not always on this host: for root's
  server in a container on the host's network, `lsof` run by the user names no
  listener at all, and the wait every other engine gets failed a healthy start
  on exactly that (probed 2026-12-26).
- **A start over a port that already answers waits for it to go quiet**
  (user, 2026-12-26). The port check refuses over a holder it can name; another
  user's listener, as a container's server is, has none, and is most often what
  a killed script left serving. So before the spawn cria notes whether the port
  accepts a connection, and when it does, the start spawns the script and
  returns only once the port has stopped accepting them, within the stop's
  grace. A port still answering at its end is held by something the script did
  not remove: the script is ended as a stop ends it, and the start is refused,
  saying that something cria cannot see holds the port, or that the script
  served again without leaving the port quiet for the second its contract
  asks. Every face starts
  through this one sequence, so no green read after a start is the old
  server's. Probed 2026-12-26: a start over a killed script's containers read
  `running` within a second, from the server the new script removed three
  seconds later. A start over a quiet port is unchanged. Quiet is a refused
  connection, at the health probe's address; one that times out still answers.
  While it waits, the cria making the start reports the entry as `starting`
  and does not probe it, so neither its own screen nor its own listener reads
  the old server's green; a script that exits during the wait ends it, and its
  record reads `exited`. Rejected: refusing the
  start — the script's own cleanup then never runs, and the nodes are cleaned
  by hand; leaving it to the script — seconds of a green that is not the new
  server's, which a coordinator waiting for the first green acts on.
- **The grace of a stop is 60 seconds.** The cluster's script removed its
  containers on four nodes in 2 s (probed 2026-12-26); the grace is long
  because what it protects is out of cria's reach. A script still alive after it is
  killed with its group, and the stop then says so: what the script started may
  still be running, since containers and other machines are out of a signal's
  reach. The kill that skips the grace says the same, and so does the
  listener's answer to a stop (`docs/specs/REMOTE.md`).
- **Memory and CPU are the script's own**, and say nothing of its server
  (`docs/BACKLOG.md`).
- **cria sees this host only**: one process, one cache, one port. Cache
  presence, the downloading phase and the listener's start condition
  (`docs/specs/REMOTE.md`) read this host's cache, as for every entry.

Everything else is every entry's: the record, the log, the phases, picks,
`client`, validate, bench. The record and every answer built from it say
`script` for the backend. A coordinator that wants to know what really serves
keeps that fact itself: cria reports what it was asked to run (user,
2026-12-26). Rejected, with it: keeping the served engine's backend and marking
the entry as wrapped — it would answer that coordinator's question in cria's
config.

Rejected: a script with `start`, `stop` and `status` verbs. It makes a stop the
script's own and asks the server's real owner whether it lives, but every part
of the lifecycle that holds a spawned process would need a second path beside
the first — the start, liveness, the stop and the kill, the log, the record,
validate's displacement — and liveness would be an exec per server per
observation. Rejected: the script reporting its server's pid — a signal is the
wrong way to stop a container, and a cluster has no one pid.

## Foreign servers (settled 2026-08-18)

- Any `llama-server`, `mlx_lm.server`, `vllm` or `splash` process without a matching live
  record is foreign (a script-installed server counts under its interpreter, the
  script's path in argv[1] — how `vllm serve` shows): shown with pid, command
  line and working directory, with an offered kill — the forgotten-terminal
  case. Detection is `ps` with explicit field selectors (`docs/TECH-STACK.md`); a
  busy port is attributed with `lsof`.
- **Only the processes of the user running cria are scanned** (settled
  2026-12-26, user). The list is for the forgotten terminal, and the offered
  kill can end nobody else's process. What prompted it: a script entry's vLLM
  in a container is root's process in the host's table
  (`/usr/bin/python3 /usr/local/bin/vllm serve …`, probed 2026-12-26), which
  the scan's rule matches. Rejected: listing another user's server with its
  owner and no kill. No screen lists foreign servers yet (`docs/specs/TUI.md`,
  Open): this is the scan's rule for when one does.

## `cria status`

- Human output mirrors the TUI status box: entry, backend, repo:quant, pid, port,
  phase, uptime, memory (RSS) and CPU, health, log path — and the picks the
  server was composed from, when its entry declares choices. `--json` emits the
  same facts as one JSON document — the machine contract for agents. Exits zero
  when at least one server is live, non-zero when none is.
- **The router is one of those servers** (settled 2026-08-31): cria started it and
  holds its record, so a status that hid it would answer "what is running here"
  wrongly, and a live router alone exits zero like any live server. It reads as a
  block of its own rather than a row among the entries' — it serves a preset
  instead of a model, and the models it holds are its own to list, each with the
  router's own word for it. In `--json` it is the `router` key, **null** on a host
  that has no router record: one router per host, so an empty list would deny the
  shape and a zeroed object would read as a router with pid 0. An exited router is
  a crash report and is not asked what it holds.

## Validate (settled 2026-08-23, user-designed)

`cria validate <id> [choice=option ...] [--ignore-busy]` answers one question and
blocks until it can: does this entry, in this combination, serve on this machine?
The expected caller is a coding agent that just wrote the entry and is thinking on
the model this machine serves (`docs/cria.md`, principle 5) — so validation has to
take the port away from that model and give it back. The agent infers before the
command and after it; what it reads is an exit code and one reason line.

The protocol, in order, from the first thing that changes the host:

1. **Stop the server holding the target's port, keeping its record.** The stop is
   the ordinary one, and it removes the record from disk — so the record is taken
   as a value first, picks included: that held copy is the only thing that can put
   the server back.
2. **Start the target and wait for green** — the same wait `start --wait` performs
   (health primary, listener attribution corroborating, the lazy backend's warm
   included).
3. **Prove it with one real completion**, carrying the record's own model
   reference. A green health signal is a model that loaded, and a model that loaded
   can still die on its first request (a speculative batch that does not fit, a
   buffer the machine cannot allocate), so proof is an answer and nothing less.
   Every backend is proved this way: this is fit-proofing, not the lazy-load warm
   (Start 5) — the two share the request, never its backend gate.
4. **Stop the target.**
5. **Restore the displaced server** from the held record: the entry the tree
   declares under that name today, launched with the picks that record carries, not
   whatever the entry's stored picks say now.

Nothing before step 1 has changed the host, and every refusal lives there. A port
nobody holds means nothing to displace and nothing to restore — start, prove, stop:
"left as found" includes leaving nothing running.

- **Displacement is port-scoped** (settled 2026-08-25). The one server validate may
  stop is the live record holding the target's *resolved* port (the entry's port,
  else `default_port` — no pick can move it, an option replaces a quant, a repo, a
  program or flags). The target entry carries that fact by itself, so the caller needs to know
  nothing about what else runs here, and a server on any other port is structurally
  untouchable. On the shared-port machine the config doctrine describes — one
  `default_port`, swap by stop-one-start-another — the port's holder *is* the
  running server. Rejected: refusing when several servers run (the common machine
  runs one); any flag naming a server to stop (knowledge the caller does not have);
  validating on a second port with both models resident (the machine that needs
  validate is the one without memory for two).
- **Self-validation is the same path** (settled 2026-08-23). A target that already
  holds its own port is displaced and started again like any other holder — the
  point may be proving a new combination of it — and restore replays the held
  record's picks either way. One code path, no special case.
- **The busy gate reads is-processing, never open connections** (settled
  2026-08-23). A holder answering somebody right now is a refusal, not a stop: the
  signal is llama-server's documented `/slots` per-slot `is_processing` (verified
  live 2026-08-25), asked once, at the health probe's address rule. Counting open
  connections was rejected outright — the validating agent's own client holds an
  idle keep-alive socket to that port, so a connection count refuses on the
  caller's ghost.
- **Unverifiable is a third answer, never a cautious idle.** A backend that
  publishes no such signal is not asked at all (mlx_lm.server documents none,
  vLLM publishes no per-slot endpoint, and Splash's `/status` counts active
  requests in a shape cria does not read yet — `docs/BACKLOG.md`); a
  llama server whose `/slots` is unreachable, refuses, or answers something that is
  not a slot listing — an empty listing included — is unverifiable too. That case
  warns, naming what could not be checked and what a swap would cost, and proceeds:
  the machine that needs validate runs one server on one port, usually the caller's
  own, idle at the moment the tool call executes.
- **Validate never queues and never waits for idle.** The caller's own turn is
  running while cria blocks, so a wait would burn its clock invisibly; the honest
  answer is the refusal, and the action it names is a human's — let the answer
  finish, or stop that server.
- **`--ignore-busy` lifts the busy gate and nothing else** (settled 2026-08-25).
  It is the operator's word that a generation cut off mid-answer is acceptable; the
  verdict is still asked for and reported as a warning, so the override never hides
  a fact cria knows. The foreign-holder and already-running-elsewhere refusals stand
  under it — neither is about anybody's patience. **The busy refusal deliberately
  does not name the flag**: the agent reading that line is the one whose request
  would be cut off, and a bypass printed on the line it reads is a bypass it will
  take. The flag is documented in `cria --help`, where the person deciding reads,
  and not in `cria docs` or `AGENTS.md` — the agent-facing surfaces stay
  bypass-free.
- **Restore is unconditional.** Whatever the target's verdict — it never started,
  never went green, never answered, or the operator pressed Ctrl-C — the displaced
  server goes back before validate says anything about the entry it was asked
  about. An interrupt ends the stages, not the process: the current stage is
  abandoned at its boundary, the restore runs, and the exit says what the machine
  was left as. The one honest carve-out is a **target that will not stop**: it still
  holds the port, so restoring would spawn the displaced server onto a port nothing
  can bind. That exit names the two commands that undo the state instead
  (`cria stop <target>`, then `cria start <displaced>`). A **script target that
  had to be killed** is asked one thing more (amended 2026-12-26): what it
  started may still hold the port, so the port is checked before the restore.
  Quiet, validate warns and restores; still answering, it is the same exit, and
  the commands are three: `cria start <target>`, whose script removes what the
  killed one left, then `cria stop <target>` and `cria start <displaced>`. The
  target's record went with the kill, so a stop alone would find nothing.
  A target killed by **its own refused start** is another case (reviewed
  2026-12-26): the port answered before that start, its script has just had
  the whole grace to remove what held it and did not, and the same start run
  again was refused the same way. With a server displaced the exit names
  `cria start <displaced>` alone: what answers is most likely what the
  displaced server left when it was killed, and its own script removes that.
  With nothing displaced no command of cria's ends the state, and the line
  says so and names the target's log.

**Exit codes.** Four outcomes an agent branches on, and nothing finer. Every
non-zero exit prints one concise reason as its last line; with the code, that is the
whole contract.

- `0` — it served and answered; the machine is as validate found it.
- `1` — it did not validate (it would not start, never went green, or did not
  answer), and the machine is as validate found it: the displaced server is back on
  its port. An interrupt whose restore succeeded exits here too — nothing was
  proved, and that is what the reason line says.
- `2` — validate refused and touched nothing: unknown entry, choice or option; the
  backend's tool missing; a foreign process on the port (refused with pid, command
  line and working directory, exactly as start refuses — validate cannot restore
  what has no record); the target already running on a port other than the one it
  launches on now (starting it again would leave that process with nothing naming
  it); a busy holder; a program the target or the displaced server's restore
  would need that is no longer one cria may use (amended 2026-12-26,
  `docs/specs/TOOLS.md`, A program an entry names). This is the same code an unroutable command line gets,
  deliberately: both mean cria did nothing to the host, which is the only
  distinction a caller can act on.
- `3` — the machine is **not** as validate found it: the holder would not stop, the
  target would not stop, or the restore failed. The reason line names what is
  serving now and the command that ends the state, where cria has one — the one
  outcome a person has to act on.

**No `--json`** (settled 2026-08-23): the agent contract is the exit code plus a
concise reason line, and validate reports no measurements. Structured output earns
its place only if it ever grows some.

## Benchmarking (settled 2026-08-19)

`cria bench` measures a running server's prefill and decode rates per prompt
size, and its decode rate on code and on prose tasks, through its OpenAI HTTP
endpoints — a deliberate user action against a documented interface, uniform
across backends by construction:

- **Two parts** (settled 2026-12-15): the **tasks** — decode on what a client
  asks for, the headline decode numbers — then the **size sweep** — prefill per
  prompt size, with the story's decode at that depth. One unmeasured warmup
  precedes both. Either part can be run alone (`docs/specs/CLI.md`).
- **Decode by task** (settled 2026-12-15): four fixed prompts, two code (an
  ISO-8601 parser in Python, a small Go HTTP server) and two prose (a heat pump
  explained to a teenager, an essay on the printing press), verbatim the smoke
  prompts the benches and qwen4-metal projects have measured with, so cria's
  numbers continue that history.
  - Each is one user message to `/v1/chat/completions`, streamed, with
    `stream_options.include_usage`, `max_tokens` 600 and `seed` 1234; the
    four are sent in order, then the four again (two rounds), one request at a
    time, behind the bench's one warmup.
  - The chat endpoint is the one clients use, and the rate differs from a raw
    completion's under drafting: on the dev Mac the story gave Splash 46 tok/s
    on Qwen3.8-27B where these prompts had given 80–87 (2026-12-11 and -13).
  - Per kind, the result is the **median** of its samples' decode rates with
    the lowest and highest beside it, and the tokens written (the mean of its
    samples' `completion_tokens`).
  - A rate needs two tokens: it is the tokens after the first, over the time
    from the first to the last. An answer of a single token has no such time
    and so no rate. It is not counted in the median (it is not a zero), and the
    output says how many samples of the kind were left out for it.
  - A kind with no sample that has a rate is not measured — a hole, as a size
    with no run is — whether its requests failed or every answer was a single
    token: a task produces nothing but a rate.
  - A request that fails is not sent again in the second round — what refused
    it refuses it again — and the other prompts still run. A kind that lost
    samples and kept some has a rate and carries the reason.
  - An answer that ends before 600 tokens is an answer: the tokens written show
    it, and there is no early-end note for tasks.
  - **Reasoning is output.** A thinking model streams its reasoning before its
    answer, in a delta field of its server's own (`reasoning_content` on
    llama-server, `reasoning` on mlx_lm.server). A chunk with text in `content`,
    `reasoning_content` or `reasoning` is a content chunk; the token count is
    still `usage.completion_tokens`, which holds both. The rate covers
    reasoning and answer together: it is what a client waits through.
  - **The seed is the only sampling field cria sends.** Temperature, top-p and
    the rest are the entry's, set in the config tree. The seed makes one server
    write the same text for a prompt every time, so two draft depths or two
    builds are compared on the same tokens; under it the two rounds repeat one
    text and their spread is timing noise. Rejected: no seed, which samples a
    new text every round and puts a few percent of content noise on a
    comparison of that size.
  - Draft acceptance is not reported: it lives in llama-server's `timings`.

- **Client-side measurement only.** Prefill = the server's own
  `usage.prompt_tokens` over time-to-first-token; decode = the server's own
  `usage.completion_tokens`, less the first token, over the first-to-last
  content-chunk window (the first token closes the prefill and is not counted
  in decode). llama-server's proprietary `timings` field is never read —
  asymmetric data would break the llama-vs-mlx comparison the bench exists for.
- **Tokens are the server's count; chunks are only timestamps** (amended
  2026-09-24, from a live failure). A streamed chunk is not a token: under
  speculative decoding a server streams several accepted tokens per chunk —
  vLLM 0.30.0 with MTP2 delivered a `max_tokens: 256` stream in 133 content
  chunks with `usage.completion_tokens` 256. Counting chunks under-reported
  decode ~2× and fired the ended-early note falsely. The first content chunk
  is counted as exactly one token (a prefill produces one token; drafting
  starts from it); every other token the server reports is in the decode
  window, and the ended-early judgement reads the same count. A usage without
  `completion_tokens` fails the run rather than falling back to chunks.
- **Streaming facts, verified live (2026-08-19)**: `stream_options.include_usage`
  is always sent (mlx_lm.server reports usage only with it; llama-server always
  does); SSE comment lines are skipped (mlx emits `: keepalive` while
  prefilling — read as content it would fake the TTFT); llama enforces its
  context size with HTTP 400 while mlx enforces nothing.
- **Honest numbers**: every run gets a unique prompt (llama caches prompt
  prefixes — a repeated prompt fakes an instant prefill; `cached_tokens` is
  watched and a material share is warned about); the unmeasured warmup doubles
  as chars-per-token calibration so sizes land near their targets, and sizes
  are labeled by the server's actual token count. Runs the model ended early
  are excluded from decode means rather than averaged in as zero, and the
  early-end note fires only when it is material (a run with no decode window,
  or a mean under 3/4 of what was asked).
- **Filler sizes the prefill; a seeded story instruction drives the decode**
  (amended 2026-08-19, from field failures): the prompt is a nonce, English
  filler cut to size, then an instruction to write an unending story with its
  opening sentence already seeded. Each clause is evidence: continuation-style
  prompts let models EOS instantly (zero tokens to time); a bounded ask
  produces short *complete* stories; an unseeded ask lets mlx_lm.server enter a
  spontaneous think block that renders as **empty text** — 256 invisible
  tokens; and realistic story text keeps speculative/MTP decode rates honest,
  where repetitive continuation inflated and destabilized them. Decode is
  monotone-decreasing with prompt size on dense, MTP and mlx models under this
  prompt. The smallest size is 96 tokens — the nonce+instruction alone
  tokenizes to ~66, and no prompt is ever empty (it wedges mlx_lm.server).
- **The sweep's decode number is a comparable floor, not a ceiling** (settled
  2026-08-19, measured server-side on an MTP model: 77 t/s on the bench's
  workload, 91 raw-and-free, 123 in chat mode — all the same server). Since
  2026-12-15 it is shown as decode at depth — how the rate falls as the prompt
  grows — and the tasks carry the rate a client sees. Under
  speculative decoding, speed depends on how predictable the output is, so
  chat-mode use runs meaningfully faster than the bench's fixed raw workload;
  models without speculation are content-blind and match their bench numbers
  in use. The fixed workload is deliberate: comparison across models and
  backends needs everyone measured on the same text, and letting each model
  pick its happiest regime would make the numbers incomparable.
- A size or a task that fails carries its reason and the bench continues; one
  bench runs at a time. The TUI's bench pane (`docs/specs/TUI.md`) always runs
  both parts with the default sweep; sizing flags and running one part alone
  are CLI-only.
