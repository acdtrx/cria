# Splash — a fifth engine, `backend = "splash"`

Splash (`incoai/splash`, Homebrew `incoai/tap/splash`) is a Metal-only server for
Apple silicon: `splash serve --model org/repo[:VARIANT]`, launched by Hub reference
into the Hugging Face cache like every server cria drives. This feature lets an
entry declare `backend = "splash"` and be started, watched, validated, benched and
stopped like any other.

Probed live on the dev Mac, 2026-12-12, Splash 1.8.0, started detached exactly as
cria starts a server (cached `unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_XL`); the specs
below record what was found.

**Specs:**

- `docs/specs/SERVE.md`
  - Liveness: an engine may say its server replaces its own command line; such a
    record is live on the exact start time plus a command that still names the
    engine's program. Splash's pid runs three command lines in its first half
    second (the `splash` script, its launcher, then the server with rewritten
    arguments), so the argument match every other engine keeps reads it as exited.
  - Phases: Splash's health signal is `/ready` (503 until the engine is ready;
    `/health` is green as soon as HTTP is up).
  - Start: Splash's start window is 15 minutes; it is never warmed (it is ready
    only once its weights are loaded, and after an idle release `/ready` stays
    green and the next request restores them).
  - Validate: Splash publishes no per-slot signal cria reads, so its busy verdict
    is "unverifiable", as for mlx and vLLM.
  - Foreign servers: the list of programs names `splash`.
- `docs/specs/CONFIG.md`
  - `backend` takes `"splash"`; `quant` is taken by llama and splash (a GGUF
    variant, optional; an MLX repo takes none).
  - cria composes `serve --model repo[:quant]`, `--port`, `--host`; `--model` is
    the flag args may not restate.
  - `engines/splash.toml` and `[tools] splash` exist; the engine file's example
    carries `--allowed-host <name>` (Splash answers 403 to a Host header that is a
    name it was not given).
- `docs/specs/TOOLS.md` — `splash`: presence is the whole contract, no probe exec;
  missing is normal off Apple silicon and reported without alarm; the fix line
  links `docs/BACKENDS.md#splash`.
- `docs/specs/CLI.md` — `cria new <id> --splash`.
- `docs/cria.md`, `docs/ARCHITECTURE.md`, `docs/TECH-STACK.md`, `docs/specs/TUI.md`,
  `README.md` — every list of the servers cria drives names Splash.
- `docs/BACKENDS.md` — a `splash` recipe, written with the specs.

## Milestones

### 1. A splash entry serves

The liveness rule, the engine, the tool check and the schema: after this a splash
entry starts, reads as running for as long as it runs, answers, and stops.

Acceptance:
- Liveness tests against a fake host: a record captured under one command line
  whose pid now runs another that names `splash`, with the same start time, is
  live; the same with a different start time is exited; the same start time under
  a command that does not name `splash` is exited. A llama, mlx or vllm record
  whose arguments changed is still exited.
- Engine tests: a splash launch composes
  `splash serve --model org/repo:QUANT --port N --host A` followed by the merged
  args, and `serve --model org/repo` without a quant; its health path is `/ready`,
  it is not warmed, it publishes no slots path, and its start window is 15
  minutes. The engine set and the schema's backend set are still one set.
- Config tests: an entry with `backend = "splash"` loads with and without `quant`;
  args restating `--model`, `--port` or `--host` are refused; `engines/splash.toml`
  is read and merged beneath the entry; `[tools] splash` overrides the `PATH`
  lookup. `cria docs` prints a splash entry example and a splash engine file
  example.
- Tool check tests: `splash` found reports its path; missing reports splash
  entries as unstartable with a fix line whose anchor is a heading in
  `docs/BACKENDS.md`; nothing is executed to check it.
- A router composition test: an included splash entry is skipped, naming the
  program that serves it.
- Live on the dev Mac, when the user clears it, with a splash entry on a spare
  port for a cached model:
  - `cria start <id> --wait` exits 0;
  - `cria status --json`, run again ten seconds later, still reports the entry
    `running` with the pid `start` printed;
  - `cria bench <id>` reports a prefill and a decode rate for each size;
  - `cria stop <id>` returns, `cria status` exits non-zero, and `ps` shows no
    process left in the server's group;
  - `cria validate <id>`, with nothing on the port, exits 0 and leaves nothing
    running.

### 2. The surfaces around it

Acceptance:
- `cria new <id> --splash` writes the splash example `cria docs` prints, and
  `cria --help` lists the flag.
- A TUI test: a splash entry's backend name renders in Lavender, a colour no
  other backend uses, and the backend toggle reaches it.

## Not in this feature (backlog)

- Reading Splash's `/status` (`active_requests`) as its busy signal and for the
  slots view.
- Counting Splash's draft repo (`incoai/<model>-DFlash2`) in an entry's cache
  presence and download progress.
- Memory of a Splash server: the recorded pid is its frontend, the weights are
  its engine child's (the vLLM RSS entry, widened).
- The foreign scan, once surfaced, must report Splash's frontend rather than its
  engine child, which is the process whose program is named `splash`.
