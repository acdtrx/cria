# REMOTE — the listener a coordinator drives

`cria remote` is cria's third face (settled 2026-12-22, user): a foreground HTTP
listener through which a coordinator on the LAN asks this host what it could serve,
what it is serving, and to start or stop an entry. It exists because switching the
model a machine serves became something a program does between two jobs, and SSH
plus a subcommand is a poor interface for a program in a container. This spec owns
the listener's contract: its process, its token, its four requests, the documents
they answer with, and the refusals.

A coordinator is written against this file, and can be tested against a fake
built from it.

## Principles

- **A face, not a daemon.** The listener drives the lifecycle the CLI and the TUI
  drive (`docs/specs/SERVE.md`) and adds none of its own. It keeps no serving
  state: what it answers is read from the config tree, the state records, the
  cache and the servers when it is asked. Killing it stops no server, and no
  server needs it to run (`docs/cria.md`, principle 3).
- **This host only.** It manages the machine it runs on (`docs/cria.md`,
  principle 7). A coordinator that drives several hosts names them itself; cria
  has no notion of another host.
- **Four requests: status, entries, start, stop** (settled 2026-12-22, user). It
  writes no config, fetches no model, and does not reach the router's verbs,
  validate, bench, the logs or the backup. Each of those is a feature of its own
  when something needs it.
- **No auto-swap.** A start onto a held port refuses, as it does locally;
  switching is the coordinator's stop, then start, then reading status until the
  phase settles. No request is held open for readiness: a start takes seconds
  for a cached llama model and up to fifteen minutes for vLLM.
- **It reports what cria knows and interprets nothing more.** Args stay verbatim
  tokens (`docs/specs/CONFIG.md`), and what a client needs to know about a model
  is the entry's `meta` table, handed on as it was written.
- **The defined `meta` keys are part of this contract**: `context_window`,
  `max_output_tokens`, `slots`, `reasoning`, `reasoning_levels` and `vision`
  keep the name, the type and the meaning `docs/specs/CONFIG.md` gives them
  (The meta table), wherever a `meta` table appears in an answer. A reader may rely on that for a key that is there; none
  is promised to be there. The answers' shape does not change for it: the keys
  sit in the table they always sat in.

## The process

- `cria remote` listens in the foreground until it is signalled. It is one process
  per host; a second one refuses on the busy port, naming the holder.
- The port and the bind address are the tree's: `[remote]` in `config.toml`
  (`docs/specs/CONFIG.md`). With no `port` there is nothing to listen on, and
  `cria remote` refuses, naming the key.
- Plain HTTP (settled 2026-12-22, user): the token crosses the LAN in clear, which
  is accepted on the household network. Rejected for now: TLS — a certificate per
  host to make, hand out and renew, for a network that carries the model traffic
  itself in clear.
- The Host header is not checked: a coordinator reaches the host by whatever name
  resolves to it (`chunky.local:<port>`).
- It writes one line to stdout when it starts — the address it listens on, its
  version, and the token file's path when it has just generated one — then one
  for each start and stop it is asked for (when, the entry, and what it
  answered) and one for each request it refused for its token: the address it
  came from, the method, and the path when it is one this file names — any
  other path is not written, since a caller can put anything in one, a token
  included. It never writes the token or a request body. Status and entries
  reads are not logged: a coordinator polls them.
- A SIGINT or SIGTERM lets the request in hand finish, then exits. The servers
  stay up. Requests still waiting their turn are answered `refused`: nothing was
  done for them, and the detail says the listener is stopping.
- It remembers which servers have answered green for as long as it runs, as the
  TUI does, so `unhealthy` means what `docs/specs/SERVE.md` says it means. A
  listener that was restarted reads a red server as `starting` until it sees one
  green.
- After `cria update` the listener still runs the old binary until it is
  restarted; `/v1/status` says which version answers.

## The token

- Every request carries `Authorization: Bearer <token>`. The token is never
  taken from a URL (CODING-RULES §9). A request without it, or with another, is
  answered `401 unauthorized` and nothing else is said. The comparison takes the
  same time whatever the token sent.
- cria generates the token — 32 random bytes, spelled in hex — into
  `~/.local/state/cria/remote/token`, mode 0600, the first time `cria remote` or
  `cria remote token` finds none. `cria remote token` prints it, and that is how
  the user carries it to the coordinator. `cria remote` itself never prints it.
- One token per host, and no way to change it but deleting the file: the next
  `cria remote` generates another, and the coordinator has to be given it.
- It lives in the state tree and not in the config tree (settled 2026-12-22):
  coding agents are pointed at the config tree, and cria writes nothing there but
  what it scaffolds. It is the one state file whose loss costs more than
  re-picking something — the coordinator's copy has to be replaced.
- A token file cria cannot read as a token refuses the listener, naming the file
  and its fix: delete it.

## Requests and refusals

- Every path is under `/v1/` (settled 2026-12-22). A change that breaks a
  coordinator written against this file moves to `/v2/`; adding a field does
  not. A coordinator ignores fields it does not know.
- Bodies are JSON, both ways. A request body with a key this file does not name
  is refused: a typo must fail.
- A refusal is `{ "error": "<code>", "detail": "<text>" }` (CODING-RULES §5). The
  code is the contract; the detail is for a person, and names the failing thing
  and its fix.

| code | status | when |
| --- | --- | --- |
| `unauthorized` | 401 | no token, or not this host's |
| `not_found` | 404 | a path this file does not name |
| `method_not_allowed` | 405 | a path this file names, asked with another method |
| `bad_request` | 400 | a body that is not JSON, lacks `id`, or carries an unknown key |
| `config_broken` | 409 | `config.toml` or an engine file is one cria refused, so the tree cannot be read; the detail names the file and the key. Status still answers: it does not read the tree |
| `unknown_entry` | 404 | a start of an id no file in the tree declares |
| `entry_broken` | 409 | the entry's file is one cria refused; the detail names the key |
| `unknown_choice` | 400 | a pick names a choice or an option the entry does not declare; the detail names the valid ones |
| `tool_missing` | 409 | the backend's program is missing or unfit; the detail says which |
| `not_cached` | 409 | the model this start would serve is not fully in the cache |
| `already_running` | 409 | this entry already runs under exactly these picks |
| `running_other_picks` | 409 | this entry already runs under other picks |
| `port_busy` | 409 | the port is held by another entry's server; the detail names the entry. A port the router holds is `refused`, naming the router and `cria router stop`: the router takes no request here |
| `port_foreign` | 409 | the port is held by a process cria did not start; the detail gives its pid, command line and working directory |
| `not_running` | 409 | a stop of an entry with no live server |
| `refused` | 409 | any other refusal the lifecycle makes; the detail carries its reason |
| `internal` | 500 | cria failed at something it should have been able to do |

- **`already_running` is a refusal a coordinator may read as success**: the thing
  it asked for is true. It is a refusal all the same, because nothing was
  started and the server's `launched_at` is an earlier one.
- One changing request at a time (settled 2026-12-22): a start or a stop that
  arrives while another is in hand waits for it. Reads are answered meanwhile.
  A request whose client has gone while it waited is dropped, so a coordinator
  that gave up does not get a model started later; the request in hand always
  finishes.
- Keys are matched exactly as this file spells them: `{"ID": …}` is an unknown
  key. A body that repeats a key is refused too, rather than the last one
  winning.
- A status or an entries read answers within a few seconds whatever a server
  does: every probe behind it is bounded, and the probes of one read run side by
  side.

## `GET /v1/status`

What this host is serving. The `servers`, `broken` and `router` keys are the
`cria status --json` document (`docs/specs/SERVE.md`); the listener adds the
host's facts and, on each server, the keys marked *added* below. `cria status
--json` itself is unchanged (settled 2026-12-22): the added facts cost a
request, a cache read or a probe each, which a coordinator's record of a result
is worth and a person's glance at a terminal is not.

```json
{
  "cria": "0.13.0",
  "host": { "name": "chunky.local", "os": "darwin", "arch": "arm64", "memory_bytes": 274877906944 },
  "servers": [
    {
      "entry": "qwen4-35b-splash",
      "backend": "splash",
      "backend_version": "splash 1.8.0",
      "repo": "org/Qwen4-35B-GGUF",
      "quant": "Q8_0",
      "picks": { "effort": "xhigh", "context": "128k" },
      "meta": { "context_window": 131072, "slots": 2, "reasoning": true },
      "host": "0.0.0.0",
      "port": 8080,
      "pid": 4242,
      "phase": "running",
      "launched_at": "2026-12-22T18:04:11Z",
      "uptime_seconds": 512.4,
      "rss_bytes": 431288320,
      "cpu_percent": 0.3,
      "health": { "url": "http://127.0.0.1:8080/ready", "green": true, "status": 200, "detail": "" },
      "progress": { "bytes": 0, "total": 0, "known": false, "reason": "" },
      "busy": "unverifiable",
      "busy_detail": "splash publishes no per-slot signal, so cria cannot tell whether it is generating",
      "endpoint": {
        "port": 8080,
        "base_path": "/v1",
        "api": "openai",
        "models": ["org/Qwen4-35B-GGUF:Q8_0"],
        "models_detail": ""
      },
      "cache": {
        "revision": "9f2c0d1e…",
        "whole": true,
        "files": [
          { "name": "Qwen4-35B-Q8_0.gguf", "bytes": 37512345678, "oid": "5b1e…" }
        ],
        "detail": ""
      },
      "command": ["splash", "serve", "--model", "org/Qwen4-35B-GGUF:Q8_0", "--port", "8080", "--host", "0.0.0.0"],
      "log": "/Users/x/.local/state/cria/logs/qwen4-35b-splash-20261222T180411Z.log",
      "log_tail": ""
    }
  ],
  "broken": [],
  "router": null
}
```

- `cria` (*added*) is the version of the binary that answers.
- `host` (*added*): `name` is what the machine calls itself — a label for a
  result, not an address; `memory_bytes` is its physical memory, 0 where cria
  cannot read it.
- `picks` is the **whole** combination the server was composed from: every
  choice the entry declared at launch, with the option taken. It is absent for
  an entry with no choices, as in `cria status --json`.
- `launched_at` tells one launch of an entry from another. The listener writes
  every time in UTC.
- `phase` is `starting`, `downloading`, `running`, `unhealthy` or `exited`
  (`docs/specs/SERVE.md`, Phases).
- **A start that failed stays visible** until that entry is started again or
  dismissed on the host: its record reads `exited`, which is the existing rule
  for a crash. `log_tail` (*added*) is then the last lines of its log, at most
  50, raw and unparsed; it is empty in every other phase. There is no exit code:
  a detached server's is unobservable by design (`docs/specs/SERVE.md`, Process
  model). Rejected: a `reason` field — cria would have to read the log to write
  one.
- `backend_version` (*added*) is what the backend's program printed for
  `--version` just before cria spawned this server, as printed, for every engine
  alike (`docs/specs/TOOLS.md`, The version a launch records). It is empty when
  the program printed nothing or did not answer in time, and for a server an
  older cria launched. It comes from the server's record, so a program upgraded
  under a running server does not change it.
- `meta` (*added*) is the entry's meta table as the launch resolved it, from
  the record (`docs/specs/CONFIG.md`, The meta table); `{}` when the entry
  declared none.
- `busy` (*added*) is `busy`, `idle` or `unverifiable`: whether the server is
  answering a request right now, by the signal `cria validate` reads
  (`docs/specs/SERVE.md`, Validate). `unverifiable` is not a cautious idle: the
  engine publishes no such signal, or the server did not answer for it, and
  `busy_detail` says which.
- `endpoint` (*added*) is what a client connects to: the port, the path prefix
  and the API it speaks — `openai` for the OpenAI-compatible endpoints every
  engine serves today. The host name is the coordinator's own. `models` is the
  ids the server's own `/v1/models` lists, asked when the status is; it is empty
  until the server answers there, and `models_detail` then says why.
- `cache` (*added*) is what the cache holds, when the status is asked, for the
  repo and quant this server was launched to serve: the revision the unit is
  current in, whether that revision holds it whole, and each file with its size
  and its `oid` — the hash the Hub publishes for those bytes, which is what tells
  a re-uploaded file from the one it replaced. `oid` is empty where the cache
  stores a copy without the hash in its name, and `files` is empty, with `detail`
  saying why, where cria cannot name the unit (a GGUF repo served with no
  quant). cria cannot see which bytes a process has open: a fetch that landed
  after the server loaded its model shows the newer file.
- An `exited` server is asked nothing: its `busy` is `unverifiable` and its
  `endpoint.models` empty, each detail saying that it has exited. Its `cache`
  is filled as for any other.
- A cache that cannot be read leaves `cache.files` empty, with the reason in
  `detail`, and the rest of the status stands.
- `router` is reported as `cria status --json` reports it and takes no request
  here. A router record cria cannot read is listed under `broken`, with `router`
  null, and the servers are reported all the same: a coordinator must not lose
  sight of every server over a router it cannot address. `cria status` fails on
  such a record, and stays as it is.

## `GET /v1/entries`

What this host's config tree declares, and how much of it is ready to serve.

```json
{
  "entries": [
    {
      "id": "qwen4-35b-splash",
      "name": "Qwen4 35B",
      "backend": "splash",
      "repo": "org/Qwen4-35B-GGUF",
      "quant": "Q8_0",
      "host": "0.0.0.0",
      "port": 8080,
      "args": ["--idle-release", "0"],
      "program": "",
      "meta": { "reasoning": true },
      "choices": [
        {
          "name": "effort",
          "default": "high",
          "pick": "xhigh",
          "options": [
            { "name": "high", "repo": "", "quant": "", "args": ["--effort", "high"], "program": "", "meta": {} },
            { "name": "xhigh", "repo": "", "quant": "", "args": ["--effort", "xhigh"], "program": "", "meta": {} }
          ]
        }
      ],
      "models": [
        { "repo": "org/Qwen4-35B-GGUF", "quant": "Q8_0", "cached": true, "bytes": 37512345678 }
      ]
    }
  ],
  "broken": [
    { "entry": "gemma", "path": "/Users/x/.config/cria/models/gemma.toml", "error": "port: required when config.toml sets no default_port" }
  ]
}
```

- An entry is everything `cria list` says of it and what its file declares:
  `args` and each option's `args` are the file's own tokens, as written.
  `choices` is empty for an entry with none.
- `program` on the entry and on each option (*added* 2026-12-26) is the path
  the file wrote, empty when it wrote none (`docs/specs/CONFIG.md`, The program
  an entry names). The program a running server was launched with is the first
  word of its `command` in `/v1/status`.
- A choice's `default` is its first option. `pick` is the option a start that
  names nothing for this choice would take: the pick stored on the host, else
  the default.
- `meta` on the entry and on each option is the table as the file wrote it,
  unmerged (`docs/specs/CONFIG.md`, The meta table). What a start would
  resolve is the entry's table with the table of each option it takes laid
  over it, key by key.
- **`models` is every model the entry can be started to serve**: one row for
  each repo and quant some combination of its options resolves to. The entry's
  own repo and quant are a row only when a combination leaves them standing. An
  option's non-empty `repo` or `quant` replaces the entry's when it is picked
  (`docs/specs/CONFIG.md`, Choices), so a coordinator finds the model of the
  combination it means to start by that rule. `cached` is cria's cache-presence
  answer for it — the answer that decides `not_cached` — and `bytes` the size of
  its own files in the cache: the ones `/v1/status` would list for it, with no
  unfinished download and no superseded copy counted.
- There is no expected model id here (settled 2026-12-22): the name a server
  lists a model under depends on flags inside `args` (`--alias`,
  `--served-model-name`), which cria does not read. The ids are in
  `/v1/status`, once the server answers.
- `broken` is the entry files cria refused, each with its file and the reason.

## `POST /v1/start`

```json
{ "id": "qwen4-35b-splash", "picks": { "effort": "xhigh" } }
```

- It is `cria start <id> [choice=option ...]` without `--wait`
  (`docs/specs/SERVE.md`, Start), and answers once the server is spawned and its
  record written:

  ```json
  { "entry": "qwen4-35b-splash", "picks": { "effort": "xhigh", "context": "128k" }, "port": 8080, "launched_at": "2026-12-22T18:04:11Z" }
  ```

- `picks` is optional and may name some choices only. The layers are a local
  start's (settled 2026-12-22): the picks sent, over the picks stored on the
  host, over the config defaults — one lifecycle, whichever face asks. They are
  one-shot and store nothing. A coordinator that wants a start the host's stored
  picks cannot change sends every pick. Rejected: sent picks over the config
  defaults alone — the same request would then start something else here than
  on the command line.
- **A start never fetches a model** (settled 2026-12-22, user: no download
  without his approval): when cria's cache-presence answer for the combination
  is not *cached*, the start refuses `not_cached` and spawns nothing. A model
  reaches the cache on the host, by a local start. Rejected for now: an
  `allow_download` field in the body — nothing would send it.
  - The gate is as good as cache presence is. A server may still fetch what
    presence does not count: a file re-uploaded upstream under the same name,
    Splash's draft repo, a pinned revision (`docs/BACKLOG.md`).
- The other refusals are a local start's, each under its own code: a broken or
  unknown entry, an unknown pick, a missing tool, a held port, an entry that
  already runs.
- **The first refusal that holds is the one answered, in this order**: the
  entry, its picks, whether it already runs, its tool, `not_cached`, then the
  port. The cache is asked before the port so that a coordinator learns a model
  is missing before it stops the running server to make room for it.
- `already_running` compares the picks and nothing else. An entry whose file was
  edited since its launch still runs what it was launched with, and
  `/v1/status` shows that launch's `command` and `launched_at`.
- A backend that loads lazily is not warmed: its first request loads the
  weights, since nothing here waits for green.
- After a start the coordinator reads `/v1/status`: `starting`, then `running`,
  or `exited` with the log's tail. `launched_at` says the server it sees is the
  one this request started.

## `POST /v1/stop`

```json
{ "id": "qwen4-35b-splash" }
```

- It is `cria stop <id>` (`docs/specs/SERVE.md`, Stop) and answers
  `{ "entry": "qwen4-35b-splash", "killed": false }` once the process is
  confirmed gone. `killed` (*added* 2026-12-26) is true when the server
  outlasted the stop's grace and was killed. For a script entry that means what
  the script started may still be running, on this host or another, and the
  coordinator is the one that can act on it. The id is
  required: there is no "the only one running".
- It does not refuse a busy server, as `cria stop` does not. A coordinator that
  must not cut somebody off reads `busy` first and decides.
- An entry with no live server answers `not_running`, which a coordinator about
  to start something else reads as fine. A crashed entry's `exited` record is
  not a live server, and a stop leaves it where it is.
- A stop reads the server's record and never the config tree (`docs/specs/SERVE.md`,
  State records), so an entry whose file was deleted while it runs can still be
  stopped — and an id nothing declares answers `not_running`, not
  `unknown_entry`. A record cria cannot read answers `refused`, naming the
  file.
- It stops entries only: the router and a foreign process are not addressable.

## Keeping it running

- cria installs no service (`docs/cria.md`, principle 1). `cria remote launchd`
  prints a per-user launchd agent for the listener to **stdout** and the steps
  to install, check and remove it to **stderr**, as `cria wired-limit` does
  (settled 2026-12-22, user). A user agent needs no sudo, starts when the user
  logs in and is restarted if it exits; a host that must answer after a reboot
  with nobody at it logs that user in automatically.
- The agent runs the binary by the path `cria remote launchd` was itself run
  from, and carries the `PATH` of the shell that ran it, with `HF_HOME`,
  `HF_HUB_CACHE` and `XDG_CACHE_HOME` when they are set — the three cria finds
  the cache through: launchd gives an agent a bare environment, in which
  neither Homebrew's programs nor a moved cache would be found. Its output goes
  to `~/.local/state/cria/remote/remote.log`.
- It never carries `HF_TOKEN`: a secret does not go into a plain file
  (CODING-RULES §9). The token `hf auth login` saves is read as always, and the
  printed steps say that one exported in a shell alone does not reach the
  listener.
- The agent gives the listener as long to exit as a change in hand can take,
  so stopping it through launchd does not kill a start half-way: four minutes
  (amended 2026-12-26, from two), since a script entry's start over a port
  that has to go quiet can take about three and a half. An agent installed
  before keeps its two until it is printed and installed again.
- The agent is declared interactive (`ProcessType`), because launchd throttles
  the CPU and I/O of a job that declares nothing and the servers the listener
  spawns would inherit that; and its working directory is the user's home, which
  is what a relative path in an entry's `args` then resolves against.
- Off macOS `cria remote launchd` refuses, naming the platform, and on Linux
  names `cria remote systemd`.
- **On Linux the same thing is a systemd user unit** (settled 2026-12-27,
  user): `cria remote systemd` prints `cria-remote.service` to stdout and its
  install, check and remove steps to stderr. It promises what the agent
  promises: the binary by the path the command was run from; the `PATH` of the
  shell that ran it and the three cache variables when they are set, never
  `HF_TOKEN`; output appended to the same log; the user's home as its working
  directory; a restart when it exits; four minutes to stop. A user unit needs
  no sudo, as a user agent needs none. Four things are systemd's own:
  - **Only the listener is ended when the unit stops or restarts**
    (`KillMode=process`). systemd otherwise ends every process in the unit's
    control group, and every server the listener started is in it: without
    that line a restart of the listener would stop the models, which no cria
    process ever does by exiting (`docs/cria.md`, daemonless).
  - **A server the kernel kills for memory does not take the listener with
    it** (`OOMPolicy=continue`; reviewed 2026-12-27). systemd 243 and later
    stops a unit when any process in its control group is killed that way,
    and the servers are in the listener's: a model too large for the host
    would have ended the listener just as a coordinator asks what became of
    it, and the one that came back would have forgotten which servers had
    answered green. Read in systemd's source, not reproduced.
  - **The steps name `loginctl enable-linger`.** A user unit starts at the
    user's first login and ends at their last logout; lingering starts it at
    boot with nobody logged in and keeps it across logouts, which is what a
    host that must answer after a reboot needs in place of the automatic
    login a Mac is given.
  - **A value is written so that systemd reads back the same string**: a
    path with a space, a quote or a percent sign is quoted and escaped by
    systemd's rules, not printed raw. The one value systemd cannot carry is
    refused, naming it: a binary path holding a quote, a backslash or a
    dollar sign, which `ExecStart=` runs under no escaping (read in systemd's
    source, v249 to v259), as the launchd command refuses what a plist cannot
    hold. Rejected: starting such a binary through `/bin/sh -c` — a second
    form of the unit, for a path nobody installs cria under.
  Off Linux it refuses, naming the platform, and on macOS names
  `cria remote launchd`. First run by hand on a four-node cluster's head
  (2026-12-27): with those lines a start and a stop through the listener
  worked, and the unit's stop left the servers up. Rejected: a system unit —
  it needs sudo to install and a `User=` line to not run as root, for a
  listener that only ever acts as one user.
- Rejected: `cria remote start|stop` spawning the listener detached with a
  record, as the router is — it survives the SSH session but not a reboot, and
  is the most code of the three.
