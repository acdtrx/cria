# Architecture

> The system's shape: processes, subsystems and their boundaries, data flow, where state
> lives, how it runs. It names a technology only to describe the shape. The contracts
> live in `docs/specs/`; this document points at them rather than repeating them.

## Run shape

- **A local tool with three faces over the same subsystems.** Bare `cria` opens the
  TUI; the subcommands drive them scriptably (`docs/specs/CLI.md`); `cria remote`
  answers a coordinator on the LAN over HTTP (`docs/specs/REMOTE.md`). `install.sh`
  puts the binary in `~/.local/bin`, and `cria update` replaces it (`AGENTS.md`,
  Deployability).
- **It listens only where it was asked to.** `cria remote` is a foreground process on
  the port `[remote]` names, and the one place cria takes a connection. It is a face,
  not a daemon: it holds no serving state, no server needs it to run, and killing it
  stops none. What keeps it running past a login shell is the host's own service
  manager, under a file cria prints and the user installs: a per-user launchd agent
  (`cria remote launchd`) or a systemd user unit (`cria remote systemd`).
- **No daemon** (`docs/cria.md`, principle 3). cria spawns servers detached, in their
  own session: cria may exit at any moment, and the next invocation re-attaches by
  reading its state records back. Closing the TUI stops nothing. A cria that stays —
  the TUI, the listener — collects the servers it spawned that have died each time it
  asks whether a server is alive, and keeps nothing of how they ended; between two such
  questions a dead one is still in the process table.
- The host provides `llama-server`, `mlx_lm.server`, `vllm`, `splash` and `hf`. cria detects them,
  reports what a missing or unfit one disables, and installs nothing. A script entry
  uses none of them: its program is a script its author wrote, which the entry names.

## State

cria writes its own two trees, writes the backup folder through its backup jobs and
the backup view's delete, and reads the hub cache, which it does not own:

| tree | who writes it | what is in it |
| --- | --- | --- |
| `~/.config/cria/` | people and coding agents; cria creates the root and `models/` when missing, and the entry files `cria new` scaffolds | `config.toml`, one `models/<id>.toml` per launchable entry, one `engines/<engine>.toml` per engine |
| `~/.local/state/cria/` | cria alone | `servers/<id>.json` state records, `logs/<id>-<stamp>.log` (newest `logs_kept` per entry, default 3), `choices.json` picks, `engines/<engine>/` for state that belongs to an engine rather than an entry, `ui.json` UI memory, `backup/` for the one backup job: `job.json` its record, `job.lock` held for as long as it runs — and held shared by a delete from the backup while it writes — `delete.lock` held by that delete, `job.log` what it wrote to stderr; `remote/token` what a request to `cria remote` has to carry, mode 0600, and `remote/remote.log` what the listener writes under its launchd agent or systemd unit |
| `~/.cache/huggingface/hub/` | `hf` and the servers; cria only through a delete plan or a restore | every model byte on the host — the single source of truth |
| the folder `backup_dir` names | cria's backup jobs, the backup view's delete, and the backup script it took over from; nothing reads it as a cache | one `models--<org>--<name>/` per repository: `manifest.json` and `manifest.json.prev`, a second copy of it, `files/<rev>/<path>`, `partial/` (`specs/BACKUP.md`) |

- **Fixed paths, the same on macOS and Linux** (settled 2026-08-18): neither
  `~/.config/cria/` nor `~/.local/state/cria/` consults the XDG variables. Both trees are
  cria's own, and half of its files moving with a variable while the other half stays put
  is worse than neither moving. Rejected: platform-native directories such as
  `~/Library/Application Support`.
- **UI memory is machine-owned state** (settled 2026-08-18): it lives in `ui.json`, never
  in the config tree.
- **cria's own state carries no shape version, and nothing migrates it**
  (CODING-RULES §16, `[PROJECT]`): it is disposable memory.
- **State records are how cria re-attaches**: scan the records, verify the pid is the
  process recorded and the port answers, and flag the rest stale.
- Config decodes strictly into typed structs, then explicit validation (CODING-RULES
  §4); `config.Load` reports the files it refused.
- The HF token comes from `hf`'s token file and reaches the servers cria launches in
  `HF_TOKEN`, never on a command line (CODING-RULES §9).

**State is per entry, except where it is per engine** (settled 2026-08-31). Most
of what cria writes belongs to an entry — its record, its logs, the option picked
on each of its axes. What belongs to an *engine* — a server the whole tree shares
rather than one entry's — lives in a folder of its own, so nothing an entry is
named can collide with it:

```
~/.local/state/cria/
├── servers/<entry-id>.json          one record per entry's running server
├── logs/<entry-id>-<stamp>.log      newest logs_kept per entry
├── choices.json                     the option picked on each entry's axes
├── ui.json                          the TUI's own memory
├── remote/
│   ├── token                        this host's token for `cria remote`, mode 0600
│   └── remote.log                   what the listener writes when launchd or systemd runs it
└── engines/router/                  the one engine that has state of its own
    ├── models.json                  which entries it holds, and under what
    ├── preset.ini                   composed at every start, never edited
    ├── server.json                  its record
    └── logs/router-<stamp>.log      newest logs_kept
```

Entry records and logs stay where they are: an entry's server is still an
entry's, and moving them under `engines/llama/` would be a rename with no
question behind it. The router's logs sit under its own folder so an entry named
`router` can neither prune them nor be pruned by them.

The HF cache is huggingface_hub's, so cria resolves it the way the library does
(`HF_HUB_CACHE`, then `HF_HOME`, then the XDG cache directory) and reads exactly the
tree the tools write.

## Background work

- **Mechanism is decoupled from trigger.** Any background or maintenance mechanism is an
  invocable unit; its triggers (boot, a schedule, a debounce, an event, a manual run) are
  wired separately, and any trigger can invoke any mechanism. A manual run always works,
  for testing or because it is needed now. Record for every execution what triggered it,
  when, and the result.
  - In cria: the router loads a model on the first request that names it, and
    `cria router load` / `unload` make that mechanism invocable on its own. The TUI
    re-reads the config tree and observes the servers once per tick.

## Repo layout & subsystem boundaries

- One Go module; `main.go` in the root does the wiring and nothing else: it scaffolds the
  config tree and hands the command line to `cli`, passing `tui.Run` as the program bare
  `cria` opens. Subsystems are a **flat list** of packages under `internal/`, one per
  subsystem. A package's exported identifiers are its entry point, and the compiler
  rejects import cycles, so the lint only fences capabilities (CODING-RULES §7).
- The graph is acyclic and layered: leaves that only read the world, then the lifecycle
  over them, then the three faces. The "may import" column below is the intended fence;
  nothing checks it yet (`docs/BACKLOG.md`, Code against the rules).
- **A subsystem is reached through its entry point and nothing else.** Composing
  two of them — where the config tree lives *and* where the cache lives — is the
  caller's wiring, not a subsystem's business.
- **Judgement belongs to the layer that owns the question.** `procs` reports what
  the operating system said; `serve` decides live versus exited. `hubcache` and
  `tools` report data; `cli` and `tui` decide how it reads.
- **Per-engine knowledge lives in one place.** `engine` answers what differs
  between ways of serving — the program to run, how a model is named on its
  command line, which endpoints it publishes, whether a green server has loaded
  its weights — and does none of it: `serve` spawns, probes and requests.
  Everything else asks rather than branching, and the lookup refuses a backend no
  engine claims instead of defaulting to one. What "already downloaded" means is
  the same kind of question, so `hubcache` and `hubapi` ask it too (settled
  2026-08-31): a reference qualified by a quantization is one file set out of a
  repo, one that is not is the whole repo.
- **An engine knows, it never acts** (settled 2026-08-31, the boundary as three
  implementations left it). The interface is paths, predicates and composition —
  id, program, tool, model args, the name a request carries, quant rule, health
  path, lazy-load, slots path, start window, the stop's grace, the liveness rule
  `serve` applies, and whether the process cria spawns is the server itself
  (`docs/specs/SERVE.md`) — and every transport stays a `serve.Manager` field: spawn, probe, complete,
  slots, bench, and the router's two (one listing read, one load/unload sender).
  The router proved the boundary rather than bending it: it composes a preset file
  where the others compose argv, and it names its own endpoints and states, but
  the requests to them are `serve`'s like all the others. That is what keeps an
  engine implementable by something that is not a process at all.
- **An engine may have no program of the host's.** The script engine has none: the
  entry names what serves it, so the tool check has no finding for it and the process
  scan nothing to look for. The process it spawns is not the server either, and that
  one answer decides whether a start waits for its port to go quiet, whether a green is
  corroborated by its listener, and whether a kill is followed by a warning — which
  `serve` words once for every face — and, in a validation, by a look at the port.
- **Not every engine is a backend an entry may declare** (settled 2026-08-31).
  `config.Engines()` is what the tree may configure — engine files, records,
  display; `config.Backends()` is the narrower set an entry's `backend` key may
  name. The router is in the first and not the second: it runs **one server for
  the host**, serving models that are ordinary entries, so what makes an entry the
  router's lives in state rather than in the tree.
- **The per-backend schema metadata stays in `config`** (settled 2026-08-31).
  `engine` imports `config`, so the keys a backend takes and the example values
  it takes them at cannot be declared with the engines without a cycle; `config`
  owns that registry and the enum, and `engine`'s own test holds the two sets to
  being one. Display is the mirror case: which colour an engine's name is drawn
  in and which order the toggle walks are `tui` decisions keyed by engine id —
  an engine module renders nothing.

## Subsystems

| package | what it owns | entry point | may import |
| --- | --- | --- | --- |
| `internal/config` | the config tree, its schema, the schema's own documentation, and how an args list pairs into flag groups (`specs/CONFIG.md`) | `Load(root)`, `FlagGroups(args)` | — |
| `internal/format` | how a size, a duration and a Hub reference are spelled, and the bench's table and progress wording the CLI and the TUI share | `Bytes`, `HubReference`, `BenchTaskHeader`, … | — |
| `internal/tools` | which managed programs the host has and what each one's state disables, and the same of a program an entry names (`specs/TOOLS.md`) | `Check(settings)`, `CheckEntryProgram` | `config` |
| `internal/engine` | what cria knows about each way of serving — llama, mlx, vllm, splash, script and the router: the program, the model reference, the endpoints, the warm and slot rules, how its process is matched and stopped, and the router's preset composition (`specs/SERVE.md`) | `For(backend)`, `All()`, `RouterPreset` | `config`, `tools` |
| `internal/procs` | every `ps`/`lsof` exec and every signal cria sends (`specs/SERVE.md`) | `System{}` (a `Host`) | `engine`, `tools` |
| `internal/picks` | what has been chosen: the option picked on each entry's axes, and which entries the router holds and under what (`specs/CONFIG.md`) | `Load`/`Save`, `LoadRouter`/`SaveRouter` | `config` |
| `internal/hubcache` | the cache walk, true blob-deduped sizes, entry presence, and the delete plans — carried out by cria, or by `hf cache rm` where hf's shared blob store holds the bytes (`specs/CACHE.md`) | `Read(root)`, `Plan*`/`Execute` | `config`, `engine` |
| `internal/hubapi` | what a model comes to when complete, and the HF token | `New()`, `Token()` | `config`, `engine`, `hubcache` |
| `internal/backup` | the backup folder: whether it is usable, what its manifests say, which copies count, and how a copy matches a cached unit; and the one job that writes it or restores from it — its request, its record and lock, the copy, read-back and manifest writes, and a restore's write into the cache in the layout the walk reads (`specs/BACKUP.md`) | `Read(ctx, dir, cacheRoot, disk)`, `ReadRepo`, `Check`, `Jobs` (`Start`, `Status`, `Stop`, `PlanDelete`, `Delete`), `Runner.Run`, `ResolveBackup`, `ResolveAll`, `ResolveRestore` | `config`, `engine`, `format`, `hubcache` |
| `internal/serve` | a managed server's life: compose, spawn detached, record, observe, stop, and the one start sequence every face goes through (`specs/SERVE.md`) | `New(root, host)`, `StartEntry` | `config`, `tools`, `engine`, `procs`, `picks`, `hubcache`, `hubapi` |
| `internal/statusdoc` | the servers and the router as one JSON document: what `cria status --json` prints and `cria remote` answers with, plus its own keys (`specs/SERVE.md`) | `Of`, `ServerOf`, `RouterOf`, `ObserveRouter` | `serve` |
| `internal/remote` | the listener: the token, the requests, the refusals and the documents they answer with (`specs/REMOTE.md`) | `ReadToken(root)`, `OutputPath(root)`, `Handler(host)`, `Serve(ctx, socket, handler)` | `config`, `tools`, `engine`, `picks`, `serve`, `hubcache`, `statusdoc` |
| `internal/selfupdate` | replacing the running binary with the latest release, and which file that binary is (`specs/CLI.md`) | `New()`, `ExecutablePath()` | — |
| `internal/cli` | parsing, ordering and output for the subcommands (`specs/CLI.md`) | `Dispatch(args, version, tui)` | `config`, `tools`, `engine`, `procs`, `picks`, `serve`, `statusdoc`, `remote`, `hubcache`, `backup`, `format`, `selfupdate` |
| `internal/tui` | the program frame and its screens (`specs/TUI.md`) | `Run()` | `config`, `tools`, `engine`, `procs`, `picks`, `serve`, `hubcache`, `backup`, `format` |
| `internal/scripttest` | what the tests of script entries share: a script that starts a real server, and that server; only tests import it | `Write`, `ServeIfAsked` | `config`, `procs` |

`serve` never imports `hubcache`'s delete side and `hubcache` never imports
`serve`: the surgery guard takes the running servers as a list its caller
assembles, which is what keeps deletion and serving from depending on each other.

```mermaid
graph BT
    config[config]
    format[format]
    procs[procs]
    tools[tools]
    engine[engine]
    picks[picks]
    hubcache[hubcache]
    hubapi[hubapi]
    backup[backup]
    serve[serve]
    statusdoc[statusdoc]
    remote[remote]
    selfupdate[selfupdate]
    cli[cli]
    tui[tui]
    main["main.go"]

    tools --> config
    engine --> config
    engine --> tools
    procs --> engine
    hubcache --> config
    hubcache --> engine
    hubapi --> config
    hubapi --> engine
    hubapi --> hubcache
    picks --> config
    backup --> config
    backup --> engine
    backup --> format
    backup --> hubcache

    serve --> config
    serve --> tools
    serve --> engine
    serve --> procs
    serve --> picks
    serve --> hubcache
    serve --> hubapi

    statusdoc --> serve

    remote --> config
    remote --> tools
    remote --> engine
    remote --> picks
    remote --> serve
    remote --> hubcache
    remote --> statusdoc

    cli --> picks
    cli --> statusdoc
    cli --> remote
    cli --> serve
    cli --> config
    cli --> tools
    cli --> engine
    cli --> procs
    cli --> format
    cli --> hubcache
    cli --> backup
    cli --> selfupdate

    tui --> serve
    tui --> picks
    tui --> config
    tui --> tools
    tui --> engine
    tui --> procs
    tui --> hubcache
    tui --> format
    tui --> backup

    main --> cli
    main --> tui
    main --> config
```

## Data flow

Six sources of truth feed everything cria shows, and cria owns none of them.

**The config tree → entries → a launch.** `~/.config/cria/` is written by people
and coding agents; `config.Load` reads it into resolved entries (port and host
already folded in from `config.toml`) and reports the files it refused. `serve`
composes one command line per entry and spawns it; the TUI re-reads the tree every
tick, because an agent writing a new entry while cria is open is the expected flow.
An entry's `meta` table rides along, resolved with the picks and written into the
server's record at the launch. The load checks the type of the keys cria defines, the
TUI shows them (the detail pane from the tree, the status box from the record), and
`cria remote` hands the whole table on. No launch depends on it
(`docs/specs/CONFIG.md`, The meta table).
Nothing writes back — `cria docs` prints the schema from the same definitions the
parser uses, so the documentation an agent writes against cannot drift from the
binary.

**The hub cache → sizes, presence, progress.** `hubcache.Read` walks
`~/.cache/huggingface/hub` directly: blob-deduped sizes for the cache view,
whether an entry's model is fully present (the cached dot, and the *downloading*
phase), and the bytes-on-disk that are a download's numerator. Deletion is the
only write, and it happens in two steps — a plan states exactly what would go, and
`Execute` removes exactly that plan after re-deriving it against the cache as it
now stands. A delete whose files live in huggingface_hub's shared blob store is
handed to `hf cache rm` when the tool check found hf: the store is hf's format,
and cria measures what came back rather than reading hf's output.

**The backup folder → what could be restored.** `backup.Read` checks the folder
`backup_dir` names (it exists, and sits on another volume than the cache — an
unmounted share leaves its mount point on the system disk), then reads one
manifest per repository and checks each record's file against it. It is a network
share, so neither face reads it on a timer: `cria backup` reads it once, and the
TUI when it opens, when `backup_dir` changes and when the backup view opens, one
read at a time, so a share that stops answering costs stale marks and nothing
else. The cache side's marks are a join: same repository, label and revision, and
every cached file recorded at its size (`specs/BACKUP.md`).

**A backup job → the folder.** A request (`cria backup save`, the cache view's
key) checks what it can without the share, checks the folder, takes
`backup/job.lock`, writes the record and spawns `cria backup job` detached in its
own session, handing it the locked file. The job — the only writer of the folder —
re-walks the cache, copies each file into `partial/` past the file cache, reads it
back from the destination and moves it into `files/` only when it matches, writing
the manifest after each file; before every write it checks the folder is still on
the volume it found. Its progress goes into the record, which both faces read: the
TUI on its tick, as it reads the servers' records. The lock, not the pid, says a
job runs, so a record with no outcome and a free lock is an interrupted job; stop
signals the job's process group, and the copy in hand stays for the next backup to
continue.

**A restore job → the cache.** The same job, the other way: a request
(`cria backup restore`, ⏎ in the backup view) refuses on the folder's last read,
the cache and the running servers; the job asks all three again, then copies each
missing file into the repository's own `blobs/` as `<blob>.restoring` — an
unfinished download to the walk — reads it back from the cache's disk, and only
then gives it its blob name and links it from `snapshots/<revision>/`, writing
`refs/main` when there is none. Nothing goes into hf's shared store and nothing
passes through a link, so what it leaves is what `llama-server` writes, and the
walk, the delete plans and `hf` read it as a download. The running servers come to
the job through `Runner.Served`, which the CLI wires from `serve`: `backup` itself
does not import it.

**A delete from the backup → the folder.** Short work, so not a job: the TUI runs
it off its UI thread, in two steps as a cache delete is. `Jobs.PlanDelete` reads
the repository's manifest from the share and names the records that go, the files
no remaining record points at — by name, folded case or the file itself — and,
walking the cache itself rather than trusting the frame's last walk, the copies the
cache does not hold whole.
`Jobs.Delete` takes `backup/delete.lock`, then `job.lock` shared — no job can start
while it writes, and a status reader, which asks the lock shared too, still reads
no job running — reads the manifest again and refuses when the plan no longer
matches it, saves the manifest without the records, and only then unlinks the
files, behind the same link check and volume guard as a job. The cache view's
delete confirmation reads the one repository's record again with `ReadRepo` as it
opens.

**The Hub API → the denominator.** `hubapi` answers how big a model is when
complete. It is optional by construction: an unreachable Hub costs the progress
display its percentage and nothing else, and never blocks a start.

**`ps` and `lsof` → identity and attribution.** `procs` is the single route to the
process table. It answers four questions: is this pid the process cria recorded
(start time, and the command arguments as far as its engine's liveness rule
compares them, so a recycled pid cannot impersonate a dead server; one that has
exited and was not collected is gone), what does it cost, which server processes of the
user running cria exist — the foreign scan, looking for the programs the engines name —
and who holds a port (the attributed refusal).

**The router's own API → which models it holds.** A router is a supervisor of
child servers behind one port, and its children are its own: cria never looks for
them in the process table. It asks `GET /models`, which publishes one row per
model with the router's own word for what that model is doing, and it addresses
one child by naming it (`?model=`), which is how the llama engine's per-slot
signal transfers under the router. What the router answers is display data like a
health probe — a router still coming up has nothing to say yet, and that is
reported rather than turned into an error. Which entries the router is *asked* to
hold comes from the other direction entirely: cria's own store, composed against
the config tree into the preset the router reads (`docs/specs/SERVE.md`).

**A request to `cria remote` → one reading of the host.** The token is checked
before anything else. A status then reads the state records and asks, side by side,
each server for its phase, its slots and its model list and the router for its own,
over one walk of the cache; an entries read loads the config tree, the picks and the
cache. Nothing is kept between two requests but what `serve` remembers of which
servers answered green, so the document is the host as it is when it was asked. Each
question is bounded where it is asked, which is what bounds the answer.

**A change asked of `cria remote` → the lifecycle, one at a time.** A start loads the
tree, the picks and the cache as `cria start` does and goes through the same
`serve.StartEntry`, whose typed refusals become the contract's codes; its one condition
more is that the model is whole in the cache, so the listener never causes a download.
A stop reads the records alone. The two take turns, in the order they arrived, while
reads are answered beside them; one whose client leaves before its turn is dropped, and
the one in hand always finishes.

**Server logs flow one way: to whoever is reading.** They are tailed raw — on the
TUI's log screen, and as a crashed server's last lines in a remote status — and never
parsed for data (`docs/cria.md`, principle 6).

Observation is a derivation, not a state machine: liveness, this moment's health
probe, whether the server has answered green during this cria invocation, cache
presence and whether a copy of the model is landing go in, one phase comes out.
`cria status` takes one such observation, the TUI one per tick, and `cria remote` one
per status it is asked for. The servers of one listing are observed side by side.

```mermaid
graph LR
    probe["health probe<br/>(this moment)"] --> derive{{"phase<br/>derivation"}}
    live["liveness<br/>(ps identity)"] --> derive
    presence["cache presence<br/>(hubcache)"] --> derive
    green["answered green<br/>(this invocation)"] --> derive
    landing["a copy landing<br/>(hubcache)"] --> derive

    derive --> starting[starting]
    derive --> downloading[downloading]
    derive --> running[running]
    derive --> unhealthy[unhealthy]
    derive --> exited[exited]

    starting -.-> downloading
    downloading -.-> running
    starting -.-> running
    running -.-> unhealthy
    running -.-> exited
```

Phase meanings and the rules behind them are `docs/specs/SERVE.md`.
