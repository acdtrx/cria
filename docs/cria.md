# cria — Philosophy

*A cría is a baby llama: something you raise, feed, and keep track of.*

cria is a single-binary TUI that manages local LLM serving on one host: it starts,
watches and stops llama.cpp's `llama-server`, mlx-lm's `mlx_lm.server`, vLLM's
`vllm` and Splash's `splash`, and it
manages the models they serve — downloads, quant-by-quant disk usage, and the cache
surgery the `hf` CLI cannot do. It succeeds llama-runner (a Node webapp with the same
goal) and inherits exactly one lesson from it: stay simple, and parse nothing you
don't own.

## Principles

1. **Manage the tools you already have; never replace them.** The host provides
   `llama-server`, `mlx_lm.server`, `vllm`, `splash` and `hf`; cria orchestrates them. No bundled
   runtimes, no private model registry, no downloader of its own. A missing tool
   disables its features and is reported — nothing gets installed. A script the
   user wrote is such a tool (amended 2026-12-26): a `script` entry is served by
   one, for a server cria has no engine for or one that does not run as a
   process on this host (`docs/specs/SERVE.md`, Script-served entries).
2. **The Hugging Face cache is the single source of truth** (settled 2026-08-18).
   Every model on disk lives in the HF hub cache, and servers launch **by Hub
   reference** (`-hf org/repo:QUANT` for llama-server, `--model org/repo` for
   mlx_lm.server and `vllm serve`, `--model org/repo[:QUANT]` for `splash serve`), fetching anything missing into that same cache themselves — cria
   downloads no model bytes of its own, so an agent can write a model + profile and the
   first start does the rest. The one time cria copies model bytes is a backup or a
   restore the user starts by hand (settled 2026-12-15, `docs/specs/BACKUP.md`):
   a copy of what the cache holds, in a folder a server never reads. This relies on 2026+ llama.cpp, which stores `-hf`
   downloads in the standard hub cache (older builds kept a private
   `~/.cache/llama.cpp`; the tool check must flag those). cria adds the one operation
   the ecosystem lacks: deleting a single quant from a multi-quant GGUF repo
   (snapshot symlink + blob, minding blobs shared across snapshots, sharded
   `-NNNNN-of-NNNNN` files, and `.incomplete` leftovers). The MLX side is asymmetric
   by nature — each MLX quant is its own repo, so repo-level deletion already works
   there; cria's job is making both sides visible in one place with true disk sizes.
3. **Servers outlive the TUI; there is no daemon** (settled 2026-08-18). cria spawns
   servers detached, records them in runtime state, and re-attaches on next launch.
   The TUI exists to start, check and stop — closing it stops nothing. `cria remote`
   is a long-running cria process and changes none of this (amended 2026-12-22): it
   holds no serving state, no server needs it, and killing it stops nothing
   (`docs/specs/REMOTE.md`).
4. **The config tree is the interface** (settled 2026-08-18). One TOML file per
   launchable entry — backend, Hub reference, port, passthrough args; a model run
   in variations declares them as `[[choice]]` axes inside its one file, picked in
   the UI or per start (settled 2026-08-22, when 31 flat files — one model spanning
   11 — fired the backlog trigger; resettled 2026-08-18 from folder-per-model with
   profiles: two files of ceremony; `docs/specs/CONFIG.md` owns the contract). The TUI drives what the
   tree declares and invents no serving state of its own; UI preferences live in the
   state dir, never the tree. Editing config is a text-editor or coding-agent
   activity: files are written against `cria docs`, or seeded by `cria new` from
   the same schema-rendered example (dropped from v1 2026-08-18, reinstated
   2026-08-18 when its revisit trigger fired). cria's only writes into the tree
   are creating the root and an `AGENTS.md` on first run, and the create-only
   files `cria new` scaffolds — it never edits an existing file.
5. **Agent-operable by design** (settled 2026-08-18). The expected way a new entry
   gets written is asking a coding agent to derive one from the model provider's
   recommended parameters. So the binary documents itself: `cria docs` prints the
   config schema from the same definitions the parser uses — the docs cannot drift
   from the binary — plus a complete commented example config per backend, and the
   config root carries an `AGENTS.md` pointing agents at it. Lifecycle is scriptable
   for the same reason (settled 2026-08-18): `cria start/stop/status` work without
   the TUI. An agent proves an entry it just wrote with `cria validate <id>`, and the
   agent-facing pages (`cria docs`, the config root's `AGENTS.md`) teach validate, not
   the start, wait, status and stop sequence (settled 2026-08-25, user): that sequence
   can take down the model the calling agent runs on, and validate puts back the
   server it displaced (`docs/specs/CLI.md`).
6. **Status over telemetry** (settled 2026-08-18). cria reports what stable
   interfaces expose: process alive, port answering, health endpoint green, raw log
   tail. It never parses log streams for stats — that was llama-runner's mistake, and
   it broke on every llama.cpp release. Richer telemetry waits for a maintained
   upstream API (`docs/BACKLOG.md`).
7. **One host, one binary** (settled 2026-08-18). cria manages the machine it runs
   on; the remote story is SSH-ing there and running it — or, for a program, asking
   that host's own `cria remote` (amended 2026-12-22, user: switching models
   became a coordinator's job between two benchmark builds). Either way a cria
   manages its own host and knows of no other. A script entry's script may
   start its server on other machines (amended 2026-12-26): cria still manages
   the one process it spawned, on its own host, and sees nothing of the rest. macOS (two Macs) is the
   lived-on platform; Linux keeps compiling but earns support only when someone
   actually runs it.

## v1 surface (the seed scope)

- **Models view** — every model in the HF cache with its quants and true disk sizes
  (direct cache walk; per-file granularity is the point). Quant browsing happens
  here, in the cache, for deletion — pre-download repo research is the agent's job,
  on the Hub (settled 2026-08-18, `docs/BACKLOG.md`).
- **Cache surgery** — delete a single GGUF quant; delete an MLX repo; report the
  space reclaimed.
- **Backup** (added 2026-12-15) — copy a cached model to a folder on another disk,
  a NAS share above all, and bring it back, each started by hand and each verified
  by reading the copy back (`docs/specs/BACKUP.md`).
- **Serve** — pick an entry, start detached, see status (pid, port, health,
  uptime), tail the raw log, stop. Ports are fixed in config (per entry or the
  tree-wide default), servers bind `0.0.0.0` unless config says otherwise, and a
  busy port refuses loudly, naming the holder — no auto-swap, swapping is
  stop-then-start (settled 2026-08-18: entries are expected to share one port, one
  model at a time behind a stable endpoint, so the consuming agent's config never
  changes; several servers at once is just entries declaring different ports). A
  first start fetches the model; cria shows a distinct *downloading* state,
  rendering progress from on-disk cache bytes versus Hub-API sizes — filesystem
  observation, never parsing anyone's output.
- **Lifecycle subcommands** — `cria start`, `cria stop`, `cria status` (with
  `--json`) alongside the TUI, sharing the same lifecycle layer (settled 2026-08-18:
  agent validation of freshly written entries is the use case).
- **Remote** (added 2026-12-22) — `cria remote` listens on HTTP, behind a token,
  for a coordinator on the LAN: what this host could serve, what it is serving,
  start an entry, stop one. Nothing else (`docs/specs/REMOTE.md`).
- **Foreign servers** — `llama-server` / `mlx_lm.server` / `vllm` / `splash` processes cria didn't start
  are detected and shown with pid, command line and working directory, with an
  offered kill (settled 2026-08-18) — the forgotten-terminal case, and the answer to
  "who is holding my port".
- **Scaffolding** — first run creates `~/.config/cria/` and drops an `AGENTS.md`
  when missing; `cria docs` prints the schema and full example configs, and entry
  files are written by hand, by an agent, or seeded by `cria new <id>` — which
  writes the same schema-rendered example `cria docs` prints (create-only, never
  overwrites) and opens the editor on it (reinstated 2026-08-18: the backlog's
  revisit trigger — a human onboarding models without an agent — fired).
- **Tool check** — on start, report which of `hf` / `llama-server` / `mlx_lm.server` / `vllm` / `splash`
  are present, which features their absence disables, and whether `llama-server` is
  recent enough to share the hub cache.

## Anti-goals

Not a daemon servers depend on (amended 2026-12-22: `cria remote` is a listener,
and nothing needs it running), not a proxy or auto-swapper (llama-swap exists), not
a model registry (ollama exists), not a chat client, not a metrics dashboard.
Features earn their place — this list is the standing reminder.
