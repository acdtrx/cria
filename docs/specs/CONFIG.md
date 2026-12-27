# CONFIG — the config tree

The config tree at `~/.config/cria/` is cria's interface (`docs/cria.md`, principle
4): humans and coding agents write it, cria reads and drives it. This spec owns the
tree's shape and the parsing contract. `cria docs` prints this schema from the same
definitions the parser uses — a schema change updates the docs in the same edit by
construction.

## Layout

```
~/.config/cria/
├── AGENTS.md          # scaffolded on first run when missing; points agents at `cria docs`
├── config.toml        # tree-wide settings (file itself optional)
├── engines/
│   └── <engine>.toml  # what this machine serves every model of one engine with (optional);
│                      # engines/router.toml also configures the router process itself
└── models/
    └── <id>.toml      # one launchable entry per file
```

- cria's writes into the tree are create-only and never touch an existing file:
  the root, `models/` and `AGENTS.md` on first run when missing, and the entry
  file `cria new <id>` scaffolds (settled 2026-08-18, reinstated from the
  backlog) — whose content is the schema-rendered example `cria docs` prints,
  from the same definitions the parser uses, so the scaffold cannot drift from
  the binary. `engines/` is **not** scaffolded (settled 2026-08-31): a missing
  engine file is the normal state, and creating an empty directory would be a
  write that documents nothing `cria docs` does not already teach.
- An entry's **id** is its filename minus `.toml`; ids appear in the TUI and as CLI
  arguments (`cria start <id>`). Allowed: letters, digits, `-`, `_`, `.` — anything
  else is rejected loudly.

## The entry contract (settled 2026-08-18)

One TOML file = one launchable thing: backend + Hub reference + params + port. There
is no model/profile *file* hierarchy — a model run in variations declares them as
`[[choice]]` axes inside its one file (settled 2026-08-22, below; the 2026-08-18
"a variant is just another entry file" ruling grew to 31 flat files, one model
spanning 11 — the backlog trigger fired). Rejected: folder-per-model with
`model.toml` + profile files — two files of ceremony where one file with axes
carries the reality.

| key       | type     | rules                                                                    |
| --------- | -------- | ------------------------------------------------------------------------ |
| `backend` | string   | required; `"llama"`, `"mlx"`, `"vllm"`, `"splash"` or `"script"`          |
| `repo`    | string   | required; Hugging Face repo id (`org/name`)                               |
| `quant`   | string   | llama and splash only (error on mlx, vllm and script); omitted → the server picks the repo's default |
| `port`    | integer  | optional when `config.toml` sets `default_port`, required otherwise       |
| `host`    | string   | optional; bind address, default `0.0.0.0` (via `config.toml` `default_host` if set) |
| `name`    | string   | optional display name; defaults to the id                                 |
| `args`    | string[] | optional; the server's own flags, token for token, passed verbatim        |
| `program` | string   | optional; an absolute path to the program that serves this entry, in place of the backend's own (The program an entry names, below) |
| `meta`    | table    | optional; facts about the model this entry serves, for whoever uses it (The meta table, below) |

**Args are passthrough, not schema** (settled 2026-08-18). cria types only what it
must understand to do its job — backend, repo, quant, port — and hands `args` to the
server untouched. It never grows typed keys for backend flags: chasing llama.cpp's
flag surface release-by-release is the same trap as parsing its logs (`docs/cria.md`,
principle 6). Rejected: typed per-backend keys (`ctx = 16384`, …) — validatable and
prettier, but every upstream flag change would need a cria release, and
unknown-key-is-error would make new upstream flags unusable until then.

**Args are verbatim argv tokens** (settled 2026-08-31, user, reversing the
`"key = value"` shape agreed on 2026-08-27 and built the same day). An `args`
element is one token of the command line the server takes — exactly what a person
would type after the program name, copy-pasteable in both directions. Rejected:
`key = value` lines (the server's long option without its dashes). It read well,
but it is a third dialect between the file and the server: every profile has to be
*translated* by its author, short aliases (`-ngl`, `-fa`) become unwritable, and a
flag passed twice becomes inexpressible — all so cria can hold a shape no server
speaks. The router's ini preset, the reason the shape was proposed, needs no help
from the tree: upstream canonicalizes its own alias zoo (probe-proven 2026-08-31 —
`ngl`, `fa`, `c`, `temp`, `ctk` all echoed back long), so a preset line is a flag
group with its dashes stripped, derived where the preset is composed.

- Tokens pass through untouched: nothing is reinterpreted, reformatted or split.
  A value with spaces is one TOML string and reaches the server as one argument.
- cria reads exactly one thing in a list: where each flag's tokens begin and end.
  A **flag group** is a flag token — leading dashes then a letter (amended
  2026-08-22: `-1` and `-0.5` are values, not flags) — plus the tokens after it
  until the next flag. It is the unit an override replaces and the unit the TUI
  draws one to a line, and `config.FlagGroups` is the one implementation of it.
- **A list may pass one flag twice.** It is a command line, and llama takes
  repeated flags (`--override-kv`); within one list there is no more specific side
  to prefer, so the list stands as written.
- cria composes the model-reference, port and host flags itself (`-hf repo[:quant]`
  for llama, `--model repo` for mlx and for a script, `serve --model repo` for vllm,
  `serve --model repo[:quant]` for splash, `--port N`,
  `--host A`); `args` restating a cria-owned flag
  (`-hf`, `--model`, `--host`, `--port`, in either the separate-value or
  `--flag=value` spelling) is a loud error, never a silent override. Which flag
  carries a backend's model reference is declared in the schema beside the backend
  set; the engine passes it, and `internal/engine`'s test holds the two together.
- **vLLM's model reference is `serve --model <repo>`** (settled 2026-09-24):
  `vllm serve` takes the model positionally or as `--model` (both in 0.30.0's
  `--help=all`); cria composes the flag, so vllm has a model flag args may not
  restate like every other backend. A stray positional token in args is not
  specially refused — args are verbatim, and vLLM rejects a second model itself.
  A vLLM quantization (FP8, NVFP4, AWQ…) is its own repo, so `quant` is refused
  on a vllm entry, as on mlx. `--served-model-name` is left to the entry: vLLM's
  default is the repo, which is what cria's completion probes send.
- **Splash's model reference is `serve --model <repo>[:<quant>]`** (settled
  2026-12-12). One backend serves both kinds of repo Splash takes: a GGUF repo,
  where `quant` names the variant as on llama, and an MLX repo, which is its own
  quantization and takes none. Without a `quant` Splash serves a repo that holds
  one model and refuses one that holds several (read in 1.8.0's installer).
  Splash's API names the model exactly as `--model` was written (probed
  2026-12-12: `repo:quant` answers, the bare repo is a 404), and cria's
  completions name it that way (`docs/specs/SERVE.md`), so
  `--served-model-name` is left to the entry.
- **Splash checks the Host header, and the name it accepts is the machine's to
  give** (settled 2026-12-12). Bound to `0.0.0.0`, it still answers 403 to a
  request whose Host is a name, or an address that is not the machine's, unless
  that name was given with `--allowed-host` (probed 2026-12-12). That is one
  machine's fact, so it goes in `engines/splash.toml`
  (`args = ["--allowed-host", "chunky.local"]`) and cria composes nothing for
  it. cria's own probes go to an IP address.
- **Revision pinning stays in args** (settled 2026-09-24): `--revision <sha>` is
  passthrough like every server flag. Cache presence and download progress
  follow the repo's `main` — a pinned revision that differs is a known, accepted
  imprecision. So is a repo that ships more than the server fetches (vLLM loads
  safetensors, not a repo's other formats): presence counts what is on disk,
  and the Hub total counts the whole repo.
- The bind default is `0.0.0.0` (settled 2026-08-18): servers are reachable from the
  rest of the LAN out of the box — the servers' own defaults differ (llama-server
  and mlx_lm.server bind loopback), so cria always passes the flag. A host that should stay private sets
  `default_host = "127.0.0.1"` or a per-entry `host`. cria probes health on
  loopback when the bind is `0.0.0.0`, on the bound address otherwise.
- Display follows the same rule: the TUI shows the files' own `args`, one flag
  group to a line, and the full composed command line verbatim — that *is* the
  entry's documentation.
- **Context and parallelism are passthrough like everything else** (settled
  2026-08-31, user, at plan review). `-c` and `--parallel` carry the literal
  values the server receives; cria computes nothing, and the human divides when
  reading — the layout comments in an entry file carry that note, beside the fit
  measurements already there. Rejected: composing the pool from `context ×
  parallel` — simplicity won, and it keeps cria's flag-agnosticism total;
  `host` and `port` stay the only fields cria composes. This matters because the
  semantics move upstream: on one build (10450, probed 2026-08-31) an explicit
  `--parallel 2` divided a `-c 262144` pool into 131072 per slot, while a child
  under auto-parallel reported the *full* `n_ctx` on each of four slots. That is a
  fact for whoever writes the profile, and precisely the kind of fact cria must
  not encode a formula against.

## Choices — variations inside one entry (settled 2026-08-22)

An entry run in variations — quants, context sizes, slot layouts, feature toggles —
declares them as `[[choice]]` axes instead of duplicating files. Each choice is a
named pick-one axis of options; cria composes the picked options into the launch
and never interprets what their flags mean. Coupling between flags is expressed by
factoring, not by rules: flags that must vary together live inside the same
choice's options (a context size folded into each quant option, say), and cria
knows nothing about which combinations are valid — the author does, in comments
next to the options, where fit measurements already live.

| key                          | type     | rules                                                        |
| ---------------------------- | -------- | ------------------------------------------------------------ |
| `[[choice]]` `name`          | string   | required; unique within the entry; id charset                 |
| `[[choice.option]]` `name`   | string   | required; unique within its choice; id charset                |
| `[[choice.option]]` `quant`  | string   | optional; replaces the entry's `quant`; llama and splash entries only |
| `[[choice.option]]` `repo`   | string   | optional; replaces the entry's `repo` (an MLX or vLLM quant is its own repo) |
| `[[choice.option]]` `args`   | string[] | optional; merged over the entry's args when the option is picked |
| `[[choice.option]]` `program` | string  | optional; replaces the entry's `program`, or the backend's own, when the option is picked |
| `[[choice.option]]` `meta`   | table    | optional; laid over the entry's `meta` table when the option is picked |

- A choice needs at least one option, and the **first option is the config
  default**. A one-option choice is legal: a named, always-on block of args.
- **Composition is a merge by flag group across three levels** (settled
  2026-08-31, replacing the 2026-08-22 append): `engines/<engine>.toml`, then the
  entry's `args`, then the picked options' — least specific first. A flag written
  at a more specific level replaces **every** group carrying that flag in the
  levels beneath it, at the place the first of them stood; a flag the level
  introduces follows at the end. An override therefore changes what the server
  receives, not the order the files read in — which is what makes lifting a flag
  into the engine file a safe, argv-preserving edit. Tokens written before any flag
  form a group with no flag: they override nothing, nothing overrides them, and they
  reach the server whole. The effective `repo`/`quant` are the entry's unless a picked
  option replaces them.
- **Cross-level override is legal and silent; the one collision left is loud, at
  load** (settled 2026-08-31, narrowing 2026-08-22, whose "two parts of one
  launch" rule counted the entry's args and an option's as equals):
  - options of two **different** choices setting the same flag — both are picked
    at once, so there is no winner; refused, naming the flag and both options;
  - options of the **same** choice share flags freely: they are alternatives, and
    forcing the overlap apart is what keeps the axes orthogonal;
  - the entry overriding a flag its engine file sets, and a picked option
    overriding a flag the entry sets, are the point of the levels;
  - a list repeating a flag is the author's own command line, not a mistake.
  The comparison is by flag token, values ignored — two options setting one flag
  to the same value still have no winner, and `--ctx-size 8192` collides with
  `--ctx-size=8192`. For the same reason `quant` may be set by only one choice's
  options, and likewise `repo` and `program`. An option restating a cria-owned flag is refused
  exactly as entry `args` are.
- **Picks are state, not config** (settled 2026-08-22): the current pick per entry per
  choice lives in `~/.local/state/cria/choices.json` — cria-owned, strict-decoded; a
  broken file is reported and the config defaults used; a pick naming a gone choice or
  option is skipped on read and pruned on the next write. An entry whose file is
  refused keeps every stored pick: cria knows its syntax broke, and nothing about its
  axes. The config tree stays human-owned. The TUI picker is what writes picks;
  `cria start <id> choice=option` overrides for that one start and writes nothing —
  one-shot, so an agent's experiment never silently changes what a bare start launches
  next.
- **One entry, one set of axes, a combination per engine** (settled 2026-08-31).
  The axes are the entry's; which option is current is per engine, because the
  combination that fits a model as one server per entry is not the combination
  that fits it beside three others behind one router. `choices.json` holds the
  entry's own; the router's store holds the router's
  (`docs/specs/SERVE.md`). Both are written by the same gesture in their own
  surface — the TUI picker in the engine's view, and `cria router include` on the
  command line — and neither can see the other's.
- An entry with no choices behaves exactly as today. A running server is never
  confused by choice edits: its record carries the picks it composed and the
  full command line (`docs/specs/SERVE.md`).

## The program an entry names (settled 2026-12-26, user)

A backend's entries are served by one program per host: the one `[tools]` names,
else the one on `PATH` (`docs/specs/TOOLS.md`). An entry that needs another
build of that server — a model the host's build cannot load yet, a fork, a build
to compare against — names it:

```toml
backend = "llama"
repo = "org/New-Model-GGUF"
program = "/Users/x/src/llama.cpp-pr/build/bin/llama-server"
```

- **The most specific wins**: a picked option's `program`, else the entry's,
  else `[tools]`, else `PATH`. Nothing is merged: it is one path.
- **It is the backend's program in another build.** cria composes the same
  command line under it, flag for flag, and asks its server the same questions.
  Whether the file is such a program is not checked: one that takes another
  command line fails at its own start, and the log says so.
- **An absolute path, as `[tools]` takes.** Anything else is refused at load,
  naming the key. No `~`, no `PATH` lookup: a name that resolved somewhere
  unexpected would look like a working entry.
- **Whether the file can be run is the host's state, not the file's.** A path
  that names nothing cria can run leaves the entry listed and unstartable, with
  the reason, as a missing tool does (`docs/specs/TOOLS.md`).
- **An entry with a `program` starts only on a machine that has that file.**
  Every other key in an entry describes the model, so the file can be copied to
  another host and start there. A path to a build is true of one machine: on
  another host the line is changed or removed. That is accepted. Rejected:
  giving each build a name in `config.toml` and writing the name in the entry —
  the entry still would not start on a host with no build under that name, and
  there would be two files to edit for one path.
- The router serves every model with its own `llama-server`, so an entry held
  under a combination that names a program is skipped there
  (`docs/specs/SERVE.md`, The models under the router).
- **A script entry has no other program.** `backend = "script"` names no
  server of the host's, so its `program` is required on the entry — refused at
  load without one — and is the script that serves it; an option may still
  replace it. What that script owes cria, and what cria does differently for
  it, is `docs/specs/SERVE.md`, Script-served entries. A script takes no
  `quant`: nothing served this way has needed one, and how its API would name
  a quantized model is not a thing cria can know for a server it has no engine
  for.

## The meta table

A program that uses a served model — a coding agent in a benchmark build, above
all — has to be configured with facts no server flag states for it: the context
window it may fill, the most tokens it may ask for, whether the model reasons and
how thinking is passed. Those are true of the model in this entry, so they are
written in the entry, as data cria carries. A model installed in cria is then
usable from a coordinator, or picked from a coding agent, with nothing written
anywhere else.

```toml
[meta]
context_window = 131072
max_output_tokens = 32768
slots = 2
reasoning = true
reasoning_levels = ["low", "medium", "high"]

[[choice]]
name = "context"

[[choice.option]]
name = "128k"
args = ["-c", "262144"]

[[choice.option]]
name = "256k"
args = ["-c", "524288"]
meta = { context_window = 262144 }
```

- **Six keys are defined**: each has a name, a type and a meaning that stay, so
  that every reader — the TUI, a coordinator, an extension that lists this
  host's models in a coding agent — finds the same fact under the same key.

  | key                 | type            | meaning                                                             |
  | ------------------- | --------------- | ------------------------------------------------------------------- |
  | `context_window`    | integer above 0 | the most tokens one conversation may hold, prompt and answer together |
  | `max_output_tokens` | integer above 0 | the most tokens one answer may be asked for                          |
  | `slots`             | integer above 0 | how many conversations the server answers at once                    |
  | `reasoning`         | boolean         | the model reasons before it answers                                  |
  | `reasoning_levels`  | list of strings | the efforts a request may name, spelled as the server takes them; when absent or empty, a request cannot choose one |
  | `vision`            | boolean         | the model takes images                                               |

  - `context_window` is one conversation's share, not the pool: llama's `-c` is
    split across its `--parallel` slots, so `-c 262144` over two slots is a
    `context_window` of 131072.
  - **Each is optional.** What is promised is that a defined key, when it is
    there, has this type and this meaning — never that it is there.
  - **A defined key of another type is refused at load**, naming the key and
    the type it takes, and disables its entry alone — in an option's table as
    in the entry's.
  - **cria checks each key alone.** It does not check that two of them agree
    (`reasoning = false` beside `reasoning_levels`), and it checks none of
    them against `args` (The cost, below).
  - **They change no launch.** cria reads them to check their type and to show
    them (`docs/specs/TUI.md`); what the server is started with is `args`, as
    before.
  - Rejected: a defined `quant`. The entry's `quant` and `repo` already say
    it, resolved for the picks, in every answer and on every screen; a second
    home would be one more fact stated twice.
- **Any other key is accepted, and cria reads none of those.** It is the one
  place in an entry where an unknown key is not an error. Which of them mean
  something is the contract of whoever reads the table, and is documented
  there.
- **The table is flat.** A value is a string, an integer, a float, a boolean,
  or a list of those. Anything else — a table inside it, a list of tables or
  of lists, a date or a time, `inf` or `nan` — is refused at load, naming the
  key, and disables its entry alone. Every fact
  a client was known to need at the time is one of those shapes, and a flat
  table is one a record and an answer can always carry. Rejected: nesting to
  any depth — nothing needed it, and a table nested thousands of levels deep
  loaded as valid and then broke the listener's answer for the whole host; a
  bounded depth — a limit to explain, for a shape nobody asked for.
- **A picked option's table is laid over the entry's, key by key**: the
  option's value replaces the entry's under the same key, a list included, whole.
  It is how a fact that moves with a pick — the context window above all — stays
  true of what is running.
- Options of two **different** choices setting the same key are refused at load,
  naming the key and both options: both are picked at once, so there is no
  winner. It is the rule flags follow (Choices, above). Options of the same
  choice share keys freely.
- It reaches a reader outside cria two ways, both through `cria remote`
  (`docs/specs/REMOTE.md`): as written, on the entry and on each option, in
  `/v1/entries`; and resolved for the picks a server was launched with, in
  `/v1/status`, from that server's record (`docs/specs/SERVE.md`, State
  records). Each value keeps its type on the way: a number stays the number
  that was written.
- **A key written below `[meta]` belongs to it.** That is TOML's rule for any
  table header, not one of cria's, and an entry with `[[choice]]` already lives
  with it. It is noted here because this is the one table where the mistake is
  silent: a `port` written under a `[[choice.option]]` is refused as an unknown
  key, while under `[meta]` every key is accepted. `cria docs` and the config
  root's `AGENTS.md` say so in a sentence.
- The example and the scaffold show the table commented out: an example value
  left standing would tell a coordinator something untrue about a model.
- **The cost is stating a fact twice.** A context size written in `args` and in
  `meta` can drift apart, and cria cannot notice: it reads `args` not at all,
  and `meta` only for its types. The TUI shows the number `meta` declares, so a
  drift shows there as a wrong number. Rejected: cria deriving `meta` values
  from `args` — that is interpreting the flags (Args are passthrough, above);
  and cria reading them from the running server — llama-server's `/props` knows
  the context and the slots, another engine publishes something else or
  nothing, and none of them knows the output limit or how thinking is passed.
- The TUI shows the defined keys (`docs/specs/TUI.md`). `cria list` and
  `cria status` do not show the table.

## engines/&lt;engine&gt;.toml — what this machine serves a backend with (settled 2026-08-31)

An entry file says what is true of the model wherever it runs; the engine file says
how *this machine* runs one backend. Anything uniform across every entry of a
backend — how many layers to offload, which attention path, a log level — belongs
there rather than repeated in fifteen profiles.

| key           | type     | rules                                                              |
| ------------- | -------- | ------------------------------------------------------------------ |
| `args`        | string[] | optional; the same verbatim-token shape entries use, and the level they override |
| `port`        | integer  | router only; the port the router serves on — without it there is no router to start |
| `host`        | string   | router only; bind address, by the entries' own rule (`default_host`, else `0.0.0.0`) |
| `router_args` | string[] | router only; the router process's own flags, verbatim                |

- One file per engine, named after it (`engines/llama.toml`, `engines/mlx.toml`,
  `engines/vllm.toml`, `engines/splash.toml`, `engines/script.toml`, `engines/router.toml`). Both the directory and every file in it are optional: an
  engine with no file serves entries with what they declare themselves.
- **An engine is not always a backend an entry may declare** (settled 2026-08-31).
  `llama`, `mlx`, `vllm`, `splash` and `script` run one server per entry, and an entry names one of them in its
  `backend` key. The router runs **one server for the host** that serves the models
  included in it — ordinary entries — so no entry declares it: `backend = "router"`
  is refused, naming the backends that do serve an entry, and `cria new --router`
  scaffolds nothing. The tree therefore declares two sets: the engines it can
  configure (engine files, records, display) and the narrower set of backends an
  entry may name. Rejected: making the router a backend key — the same entry is
  meant to serve under llama *and* under the router, with picks of its own on each
  side (Which entries the router serves, below), which a single backend key cannot
  express.
- **The router's file carries two arg lists, because it has two command lines**
  (settled 2026-08-31). `args` is what every model it serves starts from — cria
  composes it into the `[*]` section of the preset the router reads, which is the
  same meaning `args` has in every engine file, and the model sections override it
  exactly as an entry overrides its engine. `router_args` is the supervisor's own
  flags (`--models-max`, `--models-autoload`, …), passed verbatim after the flags
  cria composes. Rejected: a schema field per router flag — `host`/`port` stay the
  only schema-composed fields (Context and parallelism, above), and upstream's
  defaults stay upstream's.
- **The router takes no port from `default_port`** (settled 2026-08-31): that is
  the port the entries share, and a router bound to it would collide with every one
  of them at the first start. A tree with no `engines/router.toml`, or one that
  sets no `port`, simply has no router, and `cria router start` says so naming the
  file.
- Every flag in the router's `args` must be writable as one preset key: a flag
  written twice, a flag carrying more than one value, or tokens before any flag
  refuse the start by name (`docs/specs/SERVE.md`, The router).
- **`router_args` is verbatim argv too** (settled 2026-08-31, extending the
  verbatim-token ruling above): it is a command line — llama-server's own, for the
  supervisor process — so the same rule applies token for token, and cria composes
  `--models-preset`, `--host` and `--port` around it. It is the one arg list that
  never becomes preset keys, because it is not about any model: `--models-max`,
  `--models-autoload` and the sleep flags live here and reach the process
  directly. cria therefore carries none of upstream's defaults for them.
- **Which entries the router serves is not in the tree** (settled 2026-08-31).
  There is no key for it in any file: inclusion is router-scoped state, edited by
  `cria router include` / `exclude`, and the same entry can be held by the router
  under a different combination than the one a bare `cria start` composes
  (`docs/specs/SERVE.md`, The models under the router). An agent looking for a
  config key here will not find one, and `~/.config/cria/AGENTS.md` says so.
- **A router section carries the entry's args and the picked options', never the
  engine's** (settled 2026-08-31). The three-level merge below is the entry's own
  engine file, then the entry, then the picks; the router composes each model's
  section from the entry level down and writes `engines/router.toml`'s `args`
  once, as the preset's `[*]` block. Upstream applies that block under every
  section by its own precedence — merging it into each section would be cria doing
  that work twice, and would turn every pick change into a whole-file diff.
- Human/agent-owned like the rest of the tree; cria reads it and never writes it.
- A file named after something cria does not serve is not read at all — it is
  somebody's note, not a config cria silently obeys.
- **A broken engine file fails the load**, the way a broken `config.toml` does:
  it is tree-wide configuration that every entry of its backend resolves against,
  so there is nothing to isolate. Rejected: disabling that backend's entries one
  by one — it reports one file's mistake once per entry and points the reader at
  the wrong file.

## config.toml

| key            | type    | rules                                                              |
| -------------- | ------- | ------------------------------------------------------------------ |
| `default_port` | integer | optional; the port for entries that declare none                   |
| `default_host` | string  | optional; the bind address for entries that declare none; `0.0.0.0` when absent |
| `logs_kept`    | integer | optional; launch logs kept per entry and for the router, at least 1; `3` when absent |
| `backup_dir`   | string  | optional; an absolute path to the folder models are backed up to; the backup feature is off when absent |
| `[tools]`      | table   | optional; `llama_server`, `mlx_lm_server`, `vllm`, `splash`, `hf` — absolute paths overriding `PATH` lookup |
| `[remote]`     | table   | optional; `port` — the port `cria remote` listens on, and without it there is no listener to start; `host` — its bind address, by the entries' own rule (`default_host`, else `0.0.0.0`) |

`default_port` exists because entries are expected to share one port — a stable
endpoint the consuming agent never reconfigures; swapping models is stop-then-start
on the same port (settled 2026-08-18, `docs/cria.md`, v1 surface).

`[remote]` holds where the listener is and nothing about who may use it (settled
2026-12-22): its token is cria's own state, never a key here
(`docs/specs/REMOTE.md`). It takes no port from `default_port`, for the router's
reason: that is the port the entries share.

`backup_dir` is a path and nothing more (settled 2026-12-15): cria mounts nothing and
the tree holds no credentials. What makes the folder usable, and what cria writes
there, is `docs/specs/BACKUP.md`'s.

## Parsing contract

- Strict decoding: unknown keys and wrong types are errors, never silent defaults —
  a typo must fail (`docs/TECH-STACK.md`).
- Validation runs at load, before any lifecycle action. An invalid entry is reported
  with its file and offending key, and disables only itself — one broken file never
  bricks the tree. The two tree-wide files are the exception, and say so: a broken
  `config.toml` or `engines/<engine>.toml` fails the load, naming the file and the
  key.
- `cria docs` output = this schema, a complete commented example entry per backend,
  an example engine file per **engine** (the router's included), a `config.toml`
  example, and the contract a script entry's script is written against (added
  2026-12-26, `docs/specs/SERVE.md`, Script-served entries). The examples are
  the templates agents copy from.
- **The engine set and its per-key metadata live in the schema** (settled
  2026-08-31): which engines the tree may configure, which of them a file may
  declare as its backend, which keys each of them takes, the value each key carries
  in that engine's example, and the flag cria composes that engine's models under
  (`-hf`, `--model` — mlx, vllm, splash and script share it —, `--models-preset`) — the flag no args list may restate. A key states one example that holds
  under every backend or one per backend — never one backend's value standing in
  for another's, which would hand an agent a repo the backend it names cannot
  serve. `cria docs` walks that set, so a backend cria serves is a backend the
  page teaches, and the keys the page says are refused are the keys the parser
  refuses.
- **Key applicability is a set, not a single backend** (settled 2026-08-31): a key
  names the engines that take it and is refused for every other one; naming none
  means all of them. It is the same rule in an entry file and in an engine file —
  the refusal names the key's engines and then what this file speaks for (its
  backend key, or the engine it is named after).
