# Feature — script-served entries

## What it is for

A cluster of DGX Sparks serves one model with vLLM in a container on every node,
started in ring order from a launcher script. cria's vllm engine runs one
program on one host and cannot do that, and teaching cria containers would be
cria replacing a tool. A `script` entry is served by a script its author wrote
against a contract: cria starts, watches and stops the script, and the script
does the rest. The same holds for any server cria has no engine for.

A script entry names its script with `program` (`docs/specs/CONFIG.md`, The
program an entry names).

## Specs

- Changes `docs/specs/SERVE.md`: Script-served entries — the script's contract
  and what cria does differently; the liveness rule, the health signal, the
  start window and the stop's grace, each amended where it lives.
- Changes `docs/specs/CONFIG.md`: `backend = "script"`, its required `program`,
  no `quant`, `engines/script.toml`, and the contract in `cria docs`.
- Changes `docs/specs/TOOLS.md`: a script entry's program is its only tool.
- Changes `docs/specs/CLI.md`: `cria new --script`.
- Amends `docs/cria.md`, principles 1 and 7.

Each milestone updates, in its own change, what it makes untrue elsewhere:
`docs/ARCHITECTURE.md` (what an engine answers: the liveness rule and the
stop's grace join the list; an engine with no program of the host's),
`README.md`, `cria --help` and the config root's `AGENTS.md`.

## What the DGX probes settled

Run by the benches session on a four-node cluster, 2026-12-26, with a wrapper
under `[tools] vllm`; their results are in `docs/specs/SERVE.md`, Script-served
entries. Two became rules of their own: a start over a port that already
answers waits for it to go quiet, and the foreign scan reads the user's own
processes only.

## Milestones

Every criterion is checked by a test that drives the lifecycle against a fake
script and a fake server in the repo; the live criteria are run by the user, or
by the benches session with the user's word.

### 1. A script entry starts, is watched and stops

- An entry with `backend = "script"` and a `program` loads; without a
  `program`, or with a `quant`, it is refused at load naming the key.
- Its composed command line is the program, `--model <repo>`, `--host`,
  `--port` and the merged args, in that order; args restating `--model`,
  `--host` or `--port` are refused at load.
- `cria start <id> --wait` against a fake script whose server answers
  `/v1/models` exits 0, and the record says `script`. The same start with the
  port answered by a process other than the script still exits 0, with no
  attribution failure.
- A fake script that replaces its own command line after the spawn still reads
  `running`; one whose pid is gone reads `exited`.
- A script that has exited and that its parent has not collected reads
  `exited`, and a stop of it returns without waiting.
- A fake script that never answers reads `starting`, and `--wait` gives up
  only after the script window, not the two-minute one (the test shortens
  both).
- `cria stop` sends SIGTERM to the script's group and waits the script grace:
  a script that exits inside it leaves no record and no warning; one that
  ignores SIGTERM is killed after it, and the stop's output says what it
  started may still be running.
- A start of a script entry over a port that accepts connections, with no
  holder cria can name, returns only after the port has stopped accepting
  them: against a fake script that frees the port, `--wait` reports green from
  the new server and never from the old one.
- When that port still answers at the end of the grace, the script is ended,
  the start is refused naming the port and the pause the contract asks of a
  script, and no record is left. A start over a
  quiet port waits for nothing. During the wait the cria that made the start
  reads the entry as `starting`; a script that exits in it reads `exited`.
- The record's version is what `<program> --version` printed.
- `cria docs` prints the script backend's example entry, `engines/script.toml`
  and the contract; `cria new <id> --script` scaffolds that entry.
- A script entry included in the router is skipped, as an entry of any backend
  but llama is.

### 2. Every face carries it

- `cria validate <id>` on a script entry displaces the holder of its port,
  proves the entry with one completion naming the repo, stops it and restores
  the holder; a displaced script entry is restored from its record.
- A busy question about a script entry answers unverifiable: validate warns
  and proceeds, and `cria remote` reports `busy: "unverifiable"`.
- `GET /v1/status` reports a script server with `backend: "script"`, its
  `backend_version`, `command`, `picks`, `client` and `cache`; `POST` start of
  a script entry whose model is not whole in this host's cache is refused
  `not_cached`.
- `POST /v1/stop` answers `killed: true` for a script that outlasted the
  grace and `false` otherwise; the agent `cria remote launchd` prints gives
  the listener four minutes to exit.
- `cria validate` of a script target that had to be killed checks the port
  before the restore: quiet, it warns and restores; still answering, it exits
  3 naming the three commands.
- `cria bench` measures a script entry's server.
- The foreign scan lists a server process of the user running cria and not
  one of another user's.
- The TUI lists script entries under their backend — after splash and before
  the router in the toggle, drawn in Rosewater `#f5e0dc` — shows the composed
  command and the phases, and its stop, kill and restart show the same warning
  the CLI's stop does.
- Live, on the dev Mac: a script that runs `llama-server` in the foreground
  serves a cached model through start, status, bench, validate and stop.

### 3. The cluster

The models are in the Hugging Face hub cache on every node first; the benches
session moves them and writes the cluster's script against `cria docs`.

- Live, on dgx-01: the cluster script starts a four-node model from a cria
  entry with `backend = "script"`, `cria start --wait` exits 0 and `cria
  status` reads `running`; a coordinator starts and stops it through `cria
  remote`; a stopped worker container ends the script and the entry reads
  `exited`; after `cria stop` no node holds a container.
- Live, on dgx-01: after `kill -9` of the script, the next start waits out the
  leftover server and reads green only from the new one.
