# Backlog

Deferred bugs and ideas (see `AGENTS.md`, Scope).

Write each entry as a bolded title, what it is in a sentence or two, and the **revisit
trigger**: the observed condition that would make it worth building (features earn their
place). Date rulings inline: `(ruled YYYY-MM-DD: wait to see if needed.)`.
Group entries under headings as themes emerge.

## Dropped from v1

- **Cache-view growth.** Initiating downloads from the view, scaffolding a config
  entry from a cached model, richer model details (GGUF header metadata, Hub-API
  info). (ruled 2026-08-18: the v1 cache view is visibility and cleaning only,
  `docs/specs/CACHE.md`.) Revisit trigger: wanting to pre-warm a model without
  starting a server, or the browse-then-ask-an-agent loop proving clunky in daily
  use.
- **Hub browsing in the TUI.** Searching `mlx-community` for MLX repos, and listing
  a repo's quants with sizes before downloading. (ruled 2026-08-18: repo research is
  the agent's job, on the Hub; in-TUI quant browsing is of the cache, for deletion.
  The Hub API client exists regardless — download progress needs it.) Revisit
  trigger: sizing up a repo before download becomes a felt need the agent flow
  doesn't cover.

## Tools

- **Version-verdict cache.** `llama-server --version` is ~40 ms normally but can
  take seconds on the first exec after a brew upgrade (signature validation +
  dyld closure over ~15 MB of dylibs) or under memory pressure with a model
  resident; a slow check once got SIGKILLed by the old 3s budget and misread as
  an unverifiable build. The verdict is a pure function of the binary, so a
  cache keyed by (path, mtime, size) would run the exec once per installed
  build. (noted 2026-08-18; the ordering fix — already-running checked first —
  plus the 10s budget should make this moot.) Revisit trigger: the version
  check still visibly delays or mislabels a start after those fixes.

## Serve

- **Memory for GPU servers on unified memory.** Status shows a server's RSS
  (`ps`), which on the DGX Spark reads ~3.6 GiB for a vLLM holding ~85 GB: CUDA
  allocations on unified memory belong to no process's RSS, and summing the
  process group does not help (the engine core's RSS is ~3.7 GiB too). The
  number is honest about what it measures and wrong about what a reader wants.
  Candidates: `nvidia-smi --query-compute-apps` per pid (exec of a tool cria
  does not drive today — CODING-RULES §7 bar), or labelling the column "RSS" on
  hosts where it undercounts. (noted 2026-09-24.) Revisit trigger:
  deciding what fits on dgx from cria's numbers and getting it wrong.
  A Splash server is the same shape on a Mac (noted 2026-12-12): the recorded
  pid is its frontend (~0.4 GiB RSS), the weights are its engine child's, and
  Metal memory is in neither's RSS. A script entry is the far end of it (noted
  2026-12-26): the recorded pid is the script, and the server may be in
  containers on other machines.
- **Splash's busy signal.** Splash's `/status` publishes `active_requests` (and
  request counters), so validate's busy gate could ask a Splash holder instead
  of answering "unverifiable", and the slots view could show it. It is a second
  shape beside llama's `/slots`, read by its own engine. (ruled 2026-12-12,
  user: backlog.) `cria remote` reports the same answer as `busy`, so a
  coordinator cannot tell either. (ruled 2026-12-22, user: still backlog.)
  Revisit trigger: a validate, or a coordinator's stop, that cuts off a Splash
  server mid-answer.
- **Starts that cannot fetch.** A start through `cria remote` refuses a model
  that is not cached, but a server can still fetch what cache presence does not
  count: llama-server re-fetches a file re-uploaded upstream under the same name
  (Unsloth, 2026-12-07); `-hf` also fetches a repo's vision projector (mmproj)
  when it has one; a GGUF entry with no `quant` counts as cached when any quant
  is whole, while llama-server picks its own default; and a revision pinned in
  `args` is not what presence reads. Each engine has an offline mode (`--offline` for llama-server,
  `HF_HUB_OFFLINE=1` for huggingface_hub's), which a remote start could set.
  Until then `/v1/status` reports the served files' hashes, so the change is at
  least visible afterwards. (noted 2026-12-22.) Revisit trigger: a remote start
  downloads something the user did not approve.
- **A stop confirms the recorded pid alone.** Signals go to the server's whole
  process group, but "gone" is asked of the recorded pid (`docs/specs/SERVE.md`,
  Stop). A child that outlives it for a moment — Splash's engine, vLLM's engine
  core — may still hold the port or its memory when the next start comes, and a
  start now checks the port itself, so `cria validate`'s restore or a
  coordinator's stop-then-start could be refused as held by a foreign process.
  Not seen yet. (noted 2026-12-22, at review.) Revisit trigger: a start right
  after a stop refused for the port, or failing for memory the stopped server
  still held.
- **The listener's log grows without limit.** Under its launchd agent or
  systemd unit the listener's output goes to
  `~/.local/state/cria/remote/remote.log`, one line per start, stop and refused
  token, and nothing prunes it. A listener that cannot start (a held port, no
  `[remote]` port) is respawned every ten seconds by launchd and every five by
  systemd, and adds a refusal each time: some 8,000 or 17,000 lines a day.
  (noted 2026-12-22, at review.) Revisit trigger: the file found large on a host.
- **The listener reads the HF token once.** The Hub client behind the download
  totals takes the token when the process starts, so a `cria remote` that runs
  for weeks keeps an old one after `hf auth login` changes it. It costs the
  totals of a gated repo's download and nothing else: servers get the token read
  at their own spawn. (noted 2026-12-22, at review.) Revisit trigger: a gated
  model's download showing no total under a long-running listener.
- **A float with no fraction reaches a reader of the listener as an integer.** An
  entry whose `meta` table holds `1.0` under a key cria does not define is answered
  with `1`, in `/v1/entries` and in `/v1/status` alike: Go's JSON encoder writes a
  whole float without its fraction. `docs/specs/CONFIG.md` says each value keeps its
  type on the way. None of the keys cria defines is a float. Revisit trigger: a
  reader that needs to tell the two apart.
- **Splash's draft repo in cache presence.** Splash fetches a draft model from
  a repo of its own (`incoai/<model>-DFlash2`) beside every model it serves. An
  entry's presence and download progress count the entry's repo alone, so a
  start whose model is cached and whose draft is not reads as `starting` while
  gigabytes land, under the start window rather than the download budget — and
  the surgery guard does not know a running server holds that repo. (noted
  2026-12-12.) Revisit trigger: a first start reported stuck while its draft
  downloads, or a draft deleted under a running server.
- **A start that spawned and could not write its record, or could not capture
  its identity.** Validate reads either as nothing started, and can restore the
  displaced server while the one it spawned still runs: with no record naming
  it, or with a record whose empty identity reads as not live (the capture
  stops asking after 1.5 s, one hung `ps` takes 3 s). It predates script
  entries and holds for every backend. (noted 2026-12-26, from the build of script-served
  entries.) Revisit trigger: a validate that leaves two servers on a host, or
  work on the start's error paths.
- **The foreign scan and Splash's two processes.** The scan's rule (argv[0], or
  a path in argv[1], names a managed program) misses Splash's frontend, which
  runs as `python3 -m server.server`, and matches its engine child, whose
  program is `splash` — the child of a server cria may itself hold a record
  for. (noted 2026-12-12.) A script entry's server is the same case when the
  script runs it as the same user: a child of the recorded pid, matched as
  foreign. (noted 2026-12-26.) Revisit trigger: building the foreign-server
  surfacing (`docs/specs/TUI.md`, Open).
- **Does llama-server with MTP stream several tokens per chunk?** The bench now
  counts tokens from `usage` (fixed 2026-09-24 for vLLM), so llama's numbers are
  right either way; what is unverified is whether earlier llama MTP benchmarks
  recorded outside cria's current build under-reported decode. Revisit trigger:
  comparing a new llama MTP bench against one taken before 0.10.
- **The router view's key bar omits `K`.** Stop and kill are global by design
  (`docs/specs/TUI.md`), so `K` in the router view kills whatever server is
  running — on dgx it killed a vLLM server from the router view — but that
  view's bar does not draw it. Either draw the global server keys in every view
  or make the bar say they are global. (noted 2026-09-24.) Revisit trigger:
  the next time a key acts without being shown.

- **A failed proof names no log.** When `cria validate` starts an entry that serves
  and then does not answer the completion, its last line is "<id> did not answer a
  completion: …" (`Manager.Prove`, `internal/serve/validate.go`) and names no log,
  unlike the failures of the wait before it. The record is gone by then, so nothing
  else cria prints names the log either, though the file stays in
  `~/.local/state/cria/logs/`. Sketch: end the reason with the record's log path, as
  the others do. Revisit trigger: a proof fails for a reason its one line does not
  explain, or the next change to validate.
- **Router-aware `cria validate`.** `cria validate <id>` proves an entry serves
  under the **llama** engine: it displaces whatever holds the entry's own port,
  starts that one entry, asks it for a completion and puts the displaced server
  back (`docs/specs/SERVE.md`, Validate). It knows nothing about the router, so
  proving the combination the router holds an entry under means stopping the
  router by hand, starting the entry as itself on some port, and undoing both.
  What a router-aware validate would answer instead: does this entry, in the
  combination `models.json` holds it under, actually load and answer *through the
  running router* — which is a different protocol, since nothing needs displacing
  (the router is already up), the load is `POST /models/load` rather than a spawn,
  and the proof is a completion naming the model's alias. Deliberately out of
  scope when the router landed: the entry-level
  validate had just been settled and user-designed, and a second protocol under
  the same verb wanted its own design pass. Revisit trigger: wanting to validate
  an entry's router combination without hand-stopping the router — most likely
  the first time a profile that serves fine on its own is skipped or fails under
  the router and the difference has to be found by hand.

- **Router discovery exposes the whole cache to clients.** Upstream's
  `GET /models` lists every HF-cached model with no flag to narrow it;
  inclusion controls only the preset and the aliases, so a client can name
  and (within `--models-max`) autoload any cached model — the residency cap
  is the only guard, and nothing upstream is memory-aware. Found in live pi
  use 2026-09-05 (pi listed the full cache; only `/model` filtered to the
  aliased set). Nothing for cria to build today — the listing is upstream's;
  `--models-max` in `router_args` plus `--no-models-autoload` (if the
  client drives explicit loads) are the levers, both documented in
  SERVE.md. Revisit trigger: upstream grows a preset-only/discovery-off
  flag — adopt it in the composed argv the moment it exists.

- **Keyed servers vs cria's own requests.** An entry carrying
  `--api-key-file` makes llama-server 401 everything but `/health`: phases
  and start/stop survive, but the mlx warm, validate's prove, `cria bench`
  and the `/slots` busy gate all send unauthenticated requests — prove
  hard-fails, the gate degrades to unverifiable. If cria is to drive keyed
  servers, the key-file path becomes engine-module knowledge (read the file,
  attach the header) — never the key via argv. (noted 2026-08-28 while
  designing LAN restriction: llama has no IP allowlist, so proxy-only access
  is api-key at llama + pf at the host.) Revisit trigger: a server actually
  gets keyed.

- **A multimodal repo's first mmproj download is not oid-matched.** hubapi's
  Total sums only the quant's own files, so an mmproj landing first reads as
  "another file's partial" and the phase stays `starting` until the quant
  itself starts landing. (noted 2026-08-19 while fixing re-download
  detection.) Revisit trigger: a vision model's first start visibly sits in
  `starting` while gigabytes of projector download.
- **Bench tasks on an mlx server, live.** The live acceptance of the bench's
  code and prose tasks (`docs/specs/SERVE.md`, Decode by task) covers llama and
  Splash only: mlx-lm was removed from the dev Mac and from chunky on
  2026-12-15, and no MLX model was served. Unproven on a real `mlx_lm.server`:
  that its chat stream carries reasoning in `delta.reasoning` (read in the
  0.32.0 source, never observed) and that it accepts `seed`. (ruled 2026-12-15,
  user: test it when an MLX model is next run; the user pings to validate it or
  if something is wrong.) Revisit trigger: the next time an mlx entry is
  started — run `cria bench <id> --only tasks`, then the full bench, and check
  that both kinds report a rate.
- **The bench against a very slow server.** Seen by the benches session on
  chunky with DeepSeek-V4.1-Flash-1214 Q4, prefill under 12 tok/s (noted
  2026-12-16; reported, not reproduced here):
  - A request that hits the bench's 15-minute limit is dropped by cria, but
    llama-server went on processing it for 9 more minutes. A bench started
    right after queues behind it and times that work as its own. cria neither
    waits for the server to go idle nor says so.
  - The warmup's failure is ignored by design, so when the warmup itself times
    out the tasks run behind a request the server is still working on.
  - A task sample carries no prefill or time-to-first-token, in the table or in
    `--json`; on a server this slow that is what one wants to know, and it had
    to be read from the server log.

  Revisit trigger: the next bench of a model whose prefill is under about
  30 tok/s, or a bench number that only makes sense as two requests overlapping.

## Cache view (orphans)

- **Orphan blobs have no unit.** The real Qwen3.8 repo holds a complete 1.37 GB
  blob (`MTP/mtp-…-Q4_0.gguf`) that no snapshot links — counted in the repo
  total, shown in no row, reclaimable by nothing short of deleting the repo.
  (noted 2026-08-19.) Revisit trigger: orphans show up more than once, or the
  unaccounted gap between a repo's rows and its total confuses in practice.

- **MLX downloads are nearly invisible as a phase.** `mlx_lm.server` binds its
  port and answers `/v1/models` *before* fetching the model, so the
  `downloading` phase (port-not-answering + model-not-cached) shows only for an
  instant; llama's fetch-then-bind shows it fully. cria applies the SERVE.md
  rule faithfully — the phase model would need an mlx-specific signal to do
  better, and no documented one exists. (noted 2026-08-18 during the final e2e.)
  Revisit trigger: MLX first-starts of large models become common and the
  running-but-actually-fetching window proves confusing in daily use.

## Backup

- **The backup against the real share and hf's shared store, live.** The live
  acceptance ran on the dev Mac on 2026-12-16 with a disk image as the second
  volume and repositories in the plain per-repo layout: a llama entry (gemma 4
  E4B) and a Splash entry (Qwen3.8 27B with its draft repository), each backed
  up, deleted with `hf cache rm` and from the cache view, restored and served
  with no download. Unproven on a real machine: the folder on an SMB share
  (chunky's NAS mount), and a backup read out of huggingface_hub's shared blob
  store, which is where chunky's models sit — both covered by tests and a
  rehearsal on clones only. Revisit trigger: the first `backup_dir` set on
  chunky — back up one small model there, delete it, restore it and start it,
  before trusting the folder with a large one.

- **Starting a server while a restore writes into its repository.** Nothing stops
  `start` launching an entry whose model a restore is putting back. The server never
  sees a half-written file — a restore writes `<blob>.restoring` and gives it its
  name only once it reads back right — but it reads the model as missing and
  downloads it beside the restore: the same bytes fetched twice, the two writers in
  one repository. (ruled 2026-12-16: out of the model-backup feature; restores are
  manual and rare, and the person who started one is the one at the keyboard.)
  Revisit trigger: a server started during a restore downloads what was being
  restored.

- **The volume test compares the folder with the cache only.** A folder is usable
  when it sits on another volume than the hub cache; with the cache moved to an
  external disk, an unmounted share's mount point on the system disk is also "another
  volume" and passes, and a backup would fill the system disk. (noted 2026-12-16, at
  review.) Revisit trigger: a cache moved off the system disk on any host that has
  `backup_dir` set.

- **A dangling link in a repository unit's current snapshot reads as whole.** The
  walk drops a snapshot name whose link points at nothing, by design, so a
  repository unit (MLX, other) missing a file that way reads whole: a backup of it
  is incomplete, yet marked backed up. (noted 2026-12-16, at review.) Revisit
  trigger: a backed-up repository that restores without a file the Hub lists.

- **A finished update that leaves files only an older snapshot names cannot be
  backed up.** A unit whose cache holds files its current revision does not name is
  refused as spread: an update stopped half-way looks so, and so do updates that
  finished — a single file upstream re-cut into shards or the reverse, a file
  upstream dropped and still named by an older snapshot. Refusing is the safe side,
  and the refusal says deleting the model and fetching it again gives a cache that
  can be backed up; that costs a re-download. (noted 2026-12-16, at review.) Revisit
  trigger: a model the user wants backed up is refused this way.

- **A restore's leftover is guarded as a server's download.** `PlanPartials` refuses
  to delete a `.restoring` leftover while any server runs from its repository, as it
  does for a server's `.incomplete`, though no server ever writes a `.restoring`
  file. (noted 2026-12-16, at review.) Revisit trigger: a stopped restore's leftover
  that cannot be cleaned while a server of the same repository runs gets in the way.

- **A restore's copy counts as a download in progress.** `Repo.Fetching` counts a
  `.restoring` blob as download progress, so a repository mid-restore can read as a
  server fetching it. (noted 2026-12-16, at review.) Revisit trigger: the cache view
  or status showing a restore as a server's download, and that misleading someone.

## Config

- **Seed `cria new` from a URL (`--from <url>`).** Pull an entry TOML from a
  hosted profile collection (e.g. a personal GitHub repo) as the scaffold
  instead of the schema example — still create-only, still opened in the editor
  so pulled args get eyes before they ever reach a server. Deliberately NOT a
  registry (anti-goals; profiles are half machine-specific anyway), and the
  durability half of the original idea needs no feature: the config tree is
  plain TOML and versions perfectly as its own git repo. (noted 2026-08-19,
  idea not fully framed by the user's own account.) Revisit trigger: a profile
  actually gets exchanged between people or machines and re-creating it via
  agent/docs feels like friction.
- **An empty string in `reasoning_levels` is drawn as a blank.**
  `reasoning_levels = [""]` loads, reaches `cria remote`, and draws in the detail
  pane as the key with nothing after it: the check behind the key asks for a list of
  strings and does not look at them, and `docs/specs/CONFIG.md` says "list of
  strings" without ruling an empty one out. Revisit trigger: an entry that writes
  one, or the next change to the checks of the defined meta keys.

## Cache view

- **Label safetensors repos.** vLLM serves plain safetensors repos (NVFP4,
  FP8, AWQ via `quantization_config`, or unquantized); the cache view calls
  them "other". A format label (`safetensors`) beside `gguf`/`mlx` would say
  what is on disk without claiming an engine — `repoKind` in
  `internal/hubcache/walk.go`. (noted 2026-09-24, user: leave for now.)
  Revisit trigger: a second vLLM model in the cache, or looking for one.
- **`entriesUsing` matches declared repo/quant, not picks.** The cache view's
  "used by" attribution reads each entry's declared repo/quant; an entry whose
  repo or quant lives in choice options is not matched under those options'
  values (the empty-quant case widens to the whole repo, erring safe). Open
  question first: does "which entries use this model" mean any option, or the
  current pick? (noted 2026-08-23, found in entry-choices step 7.) Revisit
  trigger: a cached quant shows unattributed, or a deletion plan misses a
  choices entry, in real use.

- **Shared-store display gaps.** The cache view's superseded "reclaims" line counts
  a stored copy's bytes, which its delete leaves in hf's shared store; and store
  blobs no repo links (counted in the header) have no row. (noted 2026-11-15, on
  chunky.) Revisit trigger: a superseded copy in the store, or an orphaned store
  blob, shows up in real use.
- **Two tests for "this is hf's store".** The walk counts a store whose
  `blobs/` merely holds the `.huggingface-shared-blobs` marker (`sharedStore` in
  `internal/hubcache/walk.go`); a delete plan judges what it leaves there only where
  hf itself would, a real directory whose marker reads layout `1` (`hfStore` in
  `store.go`). Today they agree on every store hf writes. (noted 2026-11-17, in
  shared-store-delete milestone 1.) Revisit trigger: hf ships a second store layout,
  or a cache shows a marked store the two tests disagree on.
- **The walk does not read kernel repositories.** huggingface_hub 2.4 writes
  `kernels--org--name` repository directories beside models, datasets and spaces; the
  walk (`repoDirTypes`, `internal/hubcache/names.go`) skips them, so their own bytes are
  in no row and not in the header (the delete plan's store rule does count their links,
  as hf does). (noted 2026-11-17, in shared-store-delete review.) Revisit trigger: a
  kernel repository shows up in a cache cria reads.

## Platform & distribution

- **Linux as a supported platform.** `linux/amd64` must keep compiling
  (`docs/TECH-STACK.md`, Language & runtime); release builds exist and a first real
  linux/amd64 smoke test passed (2026-08-18: profile added, download with
  progress, serve, logs, stop). Still short of *supported*: CI runs only the
  short suite there and nobody lives on it. Revisit trigger: a Linux machine
  runs cria daily, or a linux-specific bug arrives. Since 2026-12-26 a
  linux/arm64 cluster head runs 0.14.0 with a script entry and `cria remote`
  (start, status, stop and the listener ran live there), which is the first
  half of that trigger.
- **The listener's first spawn after `cria update` exited on code signing,
  once.** On a macOS host, restarting the launchd agent right after an update
  from 0.13.0 to 0.14.0 left no listener for about ten seconds: launchd showed
  `last exit reason = OS_REASON_CODESIGNING`, then respawned it and it has
  answered since. `codesign --verify` on the new binary was clean, and the
  update swaps the binary by rename, so the old process kept its own file.
  Whether the exit was the old process or a first spawn of the new one was
  not found. (noted 2026-12-26.) Revisit trigger: it happens again, or a
  listener stays down after an update.
- **Homebrew tap / browser-download story.** GitHub Releases + the curl
  installer cover distribution (curl sets no quarantine xattr); a binary saved
  through a *browser* still carries it and needs `xattr -d`, which a tap or
  notarization would solve. Revisit trigger: someone actually installs by
  browser download and trips over Gatekeeper.

## Reach

- **Remote-host backend.** One TUI driving other hosts over SSH instead of copying
  the binary per host. Revisit trigger: cria runs on 3+ machines and per-host SSH
  sessions become a felt daily friction. (ruled 2026-08-18: v1 is single-host; keep
  the host-access layer clean enough that a remote backend could slot in.)

## Telemetry

- **Richer server stats** (throughput, slots, memory). Revisit trigger: llama.cpp or
  mlx-lm expose a documented, maintained API for it *and* the raw log tail proves
  insufficient in daily use. (ruled 2026-08-18: log parsing is permanently rejected —
  predecessor llama-runner broke on every llama.cpp release doing this; endpoints
  like `/props` or `/metrics` would qualify, a log format never will.)

- **Context-cache (slots) visibility.** With slot saving live (a `slots`
  choice on the main profile), knowing whether the context cache fills up
  means a view of per-slot fill against the slot's context, plus the sizes of
  saved slot files on disk. Same rails as the ruling above: llama's documented
  `/slots` endpoint plus the filesystem, never logs; mlx documents no
  equivalent. vLLM's documented `/metrics` is a second engine's signal for the
  same view (2026-09-24), each read by its own engine. The llama data is verified
  (2026-08-25, live probe): per-slot `n_ctx`, `n_prompt_tokens`, `n_prompt_tokens_cache`,
  `is_processing`. Direction (user-sketched 2026-08-25): `is_processing`
  gates the label — a busy slot shows live data, an idle one shows what it
  last processed. `/slots` carries counts, not rates (verified same probe);
  tok/sec comes from cria's own poll deltas — `n_decoded` and
  `n_prompt_tokens_processed` across ticks give live decode/prefill rates,
  remembered as the idle slot's "last" rate. Rejected for now: `--metrics`
  (Prometheus) — lifetime averages, needs a flag in every profile (the
  running server answers 501), and poll deltas answer the actual question.
  Home (ruled 2026-08-27, and built into the boundary since): the collector is
  llama-engine territory — engine modules know their engine by design
  (`docs/ARCHITECTURE.md`); the TUI asks the engine what it reports rather than
  special-casing a backend. Under the router the same collector transfers by
  `?model=` addressing (probe-verified 2026-08-31, and already used by the
  unload busy gate), so slots visibility would reach the router's models too. Build after the
  validate plan lands — wanted; the trigger (watching logs to see how the
  server is doing) is being felt.

## Method

- **The contract/structure test triage as a template lesson.** The engines
  refactor ran under a discipline written before the first edit (ruled
  2026-08-27, user-raised: "behavior-preserving" and "test-preserving" are
  different claims): every test classified as *contract* — what the outside sees,
  never red at any step — or *structure* — pins the current shape, may go red
  mid-phase, each named with the step that rewrites it, and never deleted except
  paired with its replacement. It held for nine steps across three phases
  (the classification and each step's rewrites are in git history, with the
  engines plan). Open question: whether it graduates into `AGENTS.md` as standing
  methodology, which would bind every
  future refactor. Revisit trigger: the next refactor of comparable size — either
  it is reached for again unprompted, or its absence is felt.

## Code against the rules

- **Check the code against the rules the template sync adopted.** The sync
  (2026-11-12) brought in rules the code wasn't written against: a timeout on every
  subprocess and outbound request (CODING-RULES §6); a lint that fences the subsystem
  boundaries, which `docs/ARCHITECTURE.md`'s "may import" column describes and nothing
  checks (§7); and the Go block's rules on `context.Context`, goroutine owners and
  config snapshots (§12). Revisit trigger: the next feature that touches a package —
  check that package first.
- **staticcheck in the lint.** The go starter's lint adds staticcheck, run as
  `go run honnef.co/go/tools/cmd/staticcheck@<pinned version>`, a build tool rather
  than a module dependency. cria's lint is `gofmt` and `go vet`, as CI runs them, and
  adding a tool is the user's call. Revisit trigger: a bug staticcheck would have
  caught, or the next change to the lint.
- **Stale comments in `procs`.** The package comment and `Host.Servers` in
  `internal/procs/procs.go` say the scan looks for llama-server and mlx_lm.server;
  it has looked for every engine's program since vLLM. (noted 2026-12-12.) Revisit
  trigger: the next change that touches `internal/procs`.
- **The embedded `agents.md` next to nested-rules readers.** `internal/config/agents.md`
  is the config root's `AGENTS.md`, kept lowercase so it doesn't read as rules for agents
  working on cria. On a case-insensitive filesystem (macOS) a tool that loads nested
  `AGENTS.md` files may still open it as rules for `internal/config/`. Renaming it is a
  code change. Revisit trigger: an agent working on cria acts on the config-root page's
  instructions.
- **The detach test fails under `-race`.** `TestAServerOutlivesTheCriaThatStartedIt`
  (`internal/serve/detach_test.go`) passes under `go test ./...` but fails under
  `go test -race`, on main too: the server reports the launcher's pid as its parent
  rather than 1 (cause not investigated; the race build is slower, so a timing
  window in the test is the first suspect). (noted 2026-12-15.) Revisit trigger:
  adding `-race` to the test command or CI.
