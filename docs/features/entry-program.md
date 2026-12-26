# Feature — a program per entry

## What it is for

One program serves every entry of a backend today: the one `[tools]` or `PATH`
names. A model the host's build cannot load yet — a format still in a pull
request, a fork's feature — needs another build of the same server, and so does
comparing two builds on one model. An entry, or one of its options, names the
program that serves it; every other entry keeps the host's.

It is also what a script-served entry will name its script with (the feature
that follows this one).

## Specs

- Changes `docs/specs/CONFIG.md`: the `program` key on an entry and on an
  option; The program an entry names.
- Changes `docs/specs/TOOLS.md`: A program an entry names — what is checked,
  and when.
- Changes `docs/specs/SERVE.md`: the start gate reads the entry's program; a
  seventh reason the router skips a model.
- Changes `docs/specs/REMOTE.md`: `/v1/entries` carries `program` on the entry
  and on each option.

Each milestone updates, in its own change, what it makes untrue elsewhere:
`cria docs` and the scaffold (from the schema, by construction), the config
root's `AGENTS.md`, and `README.md` where it lists an entry's keys.

## Milestones

Every criterion is checked by a test that drives the loader, the composition or
the lifecycle against the in-repo fakes; the last criterion of each milestone is
a live check on a real host, which the user runs or clears.

### 1. An entry names its program

- An entry with `program = "/abs/path"` composes a command line whose first
  word is that path, and nothing else in the line changes; the TUI's detail
  pane and the started server's record show the same line.
- A `program` that is not an absolute path, or is empty, is refused at load
  naming the key, and disables that entry alone.
- A `program` that names no file, a directory, or a file that is not executable
  loads: the entry is listed, and its detail shows the path and the reason
  where the command line would be.
  `cria start` refuses it with exit 1, `cria validate` with exit 2, and a start
  through `cria remote` with `tool_missing`.
- With the backend's own tool missing, an entry whose `program` is usable
  starts; the other entries of that backend stay unstartable.
- A llama entry whose `program` prints a build below 8498 for `--version` is
  refused at the start, with the upgrade wording naming that program; one whose
  build cannot be read is refused with the unverified wording. Neither changes
  the tool check's verdict on the host's `llama-server`.
- The version the record carries is what the entry's program printed.
- A restart of a server whose program is no longer one cria may use — gone,
  or a llama build it refuses — refuses before it stops anything. `cria
  validate` refuses with exit 2, nothing touched, when that is true of the
  target's program or of the program the displaced server's restore needs.
- An entry with a `program`, included in the router, is skipped with that
  reason on `cria router models`; the other models compose as before.
- `cria docs` prints the key in the schema and, commented out, in every
  backend's example; `cria new` scaffolds the same text.
- `GET /v1/entries` returns `program` as the file wrote it, empty when it wrote
  none.
- Live: on the dev Mac, a llama entry naming a second `llama-server` build
  starts and goes green; `cria status` shows that build's path, and
  `GET /v1/status` its version.

### 2. An option names it

- An option's `program` replaces the entry's when the option is picked:
  `cria start <id> <choice>=<option>` composes with it, and a bare start still
  composes with the stored pick's or the default's.
- Options of two different choices that both set `program` are refused at load,
  naming both options; options of one choice set it freely.
- An option's `program` follows the entry's rules: not absolute is refused at
  load; a path cria cannot run refuses the start of that combination and no
  other.
- The router skips an included entry only when the combination it is held
  under resolves to a program.
- `GET /v1/entries` returns `program` on each option.
- Live: one entry with a `build` choice of two `llama-server` builds, started
  under each in turn, and `cria bench --only tasks` run against both.
