# Feature — `cria remote`

## What it is for

A coordinator on the LAN — a program that queues benchmark builds — has to make
sure the right model is serving on a host before each build, and to record what
served. Today that is an SSH session and a
subcommand. `cria remote` gives it four HTTP requests behind a token: status,
entries, start, stop.

## Specs

- Adds `docs/specs/REMOTE.md`: the listener's whole contract.
- Changes `docs/specs/CONFIG.md`: the `[remote]` table in `config.toml`; the
  `client` table on an entry and on an option.
- Changes `docs/specs/SERVE.md`, State records: a record carries the backend's
  version and the resolved `client` table.
- Changes `docs/specs/TOOLS.md`: the version a launch records.
- Changes `docs/specs/CLI.md`: `cria remote [token|launchd]`.
- Amends `docs/cria.md` (principles 3 and 7, the v1 surface, the anti-goals) and
  `AGENTS.md` (hard constraints).

Each milestone updates, in its own change, what it makes untrue elsewhere:
`docs/ARCHITECTURE.md` (the run shape's "no listener of its own", the state tree,
the subsystem table and graph, the data flow), `docs/TECH-STACK.md` (HTTP: cria
now serves it), `cria --help` and `README.md`.

## Milestones

Every criterion is checked by a test that drives the listener's handler, or the
subcommand through the dispatcher, against the in-repo fakes of the lifecycle;
the last criterion of milestones 1, 2 and 4 is a live check on a real host, which
the user runs or clears.

### 1. A coordinator can read this host

`cria remote`, the token, `[remote]`, `GET /v1/status`, `GET /v1/entries`, and
the refusal shape.

- With no `[remote]` `port`, `cria remote` exits 1 naming the key; on a held
  port it exits 1 naming the holder.
- `cria remote token` on a host with no token creates
  `~/.local/state/cria/remote/token` with mode 0600 and prints 64 hex
  characters; a second run prints the same ones. A file that is not a token
  refuses, naming the file.
- A request with no token, or with a wrong one, gets `401` and
  `{"error":"unauthorized",…}` on every path, and the listener's output never
  contains the token.
- An unknown path gets `not_found`; `POST /v1/status` gets `method_not_allowed`.
- `GET /v1/status` on a host with one live server returns the document of
  `REMOTE.md`: every key the spec names is present, `picks` holds every choice
  of the entry, `endpoint.models` holds what the fake server's `/v1/models`
  lists, `cache.files` holds the unit's files with their sizes and oids, and
  `busy` is `busy`, `idle` or `unverifiable` as the fake slots endpoint says.
- A server record whose process is gone reads `exited` with the last 50 lines
  of its log in `log_tail`; a live server's `log_tail` is empty.
- A start of an entry of each backend runs that backend's program with
  `--version` before the spawn and writes what it printed into the record;
  `backend_version` returns it unchanged after the program's answer changes. A
  program that fails `--version`, or outlasts its bound, still starts, with an
  empty version.
- `GET /v1/status` returns within 10 seconds when a server accepts connections
  and never answers.
- `GET /v1/entries` returns each valid entry with its choices, each choice's
  `default` and `pick` (the stored pick when there is one), the options with
  their args as written, `models` with one row per repo and quant the options
  can resolve to and its `cached` answer, and the refused files under `broken`.
- A SIGTERM ends the listener with exit 0 and leaves a running server running.
- Live: `curl` from another machine on the LAN, with the token, reads both
  documents from the host.

### 2. A coordinator can switch the model

`POST /v1/start`, `POST /v1/stop`.

- A start of a cached entry spawns it and answers with `entry`, the whole
  resolved `picks`, `port` and `launched_at`; the status read after it shows
  that `launched_at`.
- Sent picks win over stored picks, stored picks over config defaults, and
  nothing is written to `choices.json`.
- Each refusal of `REMOTE.md`'s table that a start can meet is returned under
  its code and status, and spawns nothing: `bad_request`, `unknown_entry`,
  `entry_broken`, `unknown_choice`, `tool_missing`, `not_cached`,
  `already_running`, `running_other_picks`, `port_busy`, `port_foreign`.
- A start whose model is not fully cached answers `not_cached` and no process
  is spawned.
- A stop of a live entry answers once its process is gone and its record
  removed; a stop of an entry with no live server answers `not_running`; a stop
  with no `id` answers `bad_request`.
- A start that arrives while a stop is in hand is answered after it, and the
  two never run at once.
- Each start and stop writes one line to the listener's output, with the entry
  and the answer.
- Live: stop the running entry, start another, and read `running` from status,
  all from another machine.

### 3. An entry says what its clients need

The `client` table.

- An entry with a `[client]` table loads; a `client` that is not a table is
  refused naming the key; unknown keys inside it are accepted.
- A `client` value that is a table, a list of tables or of lists, a date or a
  time, `inf` or `nan` refuses its entry alone, naming the key, on the entry and
  on an option; strings, integers, floats, booleans and lists of those load.
- Two options of different choices setting the same `client` key refuse the
  entry at load, naming the key and both options; two options of one choice do
  not.
- `GET /v1/entries` returns the entry's table and each option's as written.
- A server started with a pick whose option carries a `client` table has, in
  its record and in `GET /v1/status`, the entry's table with that option's keys
  laid over it; editing the entry file afterwards does not change it.
- An entry with no `client` returns `{}` in both documents.
- `cria docs` prints the `client` key and its example.

### 4. The listener survives a logout

`cria remote launchd`.

- On macOS it prints to stdout a plist that parses as one, runs the binary it
  was invoked from with `remote`, carries the invoking shell's `PATH` (and
  `HF_HOME` and `HF_HUB_CACHE` when set), restarts on exit, and sends output to
  `~/.local/state/cria/remote/remote.log`; the steps go to stderr.
- Off macOS it exits 1 naming the platform.
- Live: installed on the host by the printed steps, the listener answers after
  the user logs out and in again.
