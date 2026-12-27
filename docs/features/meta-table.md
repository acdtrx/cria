# The meta table

An entry's `client` table carries what a program needs to know about a model,
and cria reads none of it. Two things change. It is renamed `meta`: it holds
facts about what is served, whoever reads them. And six of its keys get a name,
a type and a meaning that stay, so that the TUI can show them and a reader of
`cria remote` — a coordinator, an extension that lists this host's models in a
coding agent — can rely on them.

## Specs

- `docs/specs/CONFIG.md`, The meta table: the rename, the six defined keys and
  what cria checks of them.
- `docs/specs/REMOTE.md`: `meta` in both answers, and the defined keys as part
  of the contract.
- `docs/specs/SERVE.md`, State records: the record names the table `meta`.
- `docs/specs/TUI.md`: where the defined keys show.

`docs/ARCHITECTURE.md` says the table rides along unread and is handed on by
`cria remote` alone: update it in the changes that make each half untrue.

## Milestones

### 1. `client` becomes `meta`

cria keeps no knowledge of the old name, so three things are done by hand on
each host, before it is updated:

- A server started from an entry with a `client` table, running or exited, has
  a record the new cria refuses, as it refuses any record holding a key it
  does not know: stop the server, and dismiss the exited record.
- An entry file that writes `client` is edited to write `meta`.
- The config root's `AGENTS.md` still tells agents to write `client`: delete
  it.

- An entry that writes `[meta]`, and an option that writes `meta`, load. A
  start writes the table the picks resolve into the record, under `meta`.
  `GET /v1/status` answers it under `meta` on that server, and
  `GET /v1/entries` under `meta` on the entry and on each option, every value
  with the type it was written with.
- A key an entry or an option does not take is refused with the keys allowed
  there, which are exactly those `docs/specs/CONFIG.md` lists for each.
- `GET /v1/status` and `GET /v1/entries` answer exactly the keys
  `docs/specs/REMOTE.md` shows for a server, an entry and an option.
- Every refusal about the table — a value that is not flat, two choices
  setting one key — names `meta`.
- `cria docs`, the example entry, what `cria new` scaffolds, the `AGENTS.md`
  cria writes into a new config root and the README say `meta`.

### 2. The defined keys

- Each of the six, written with a value of its type, loads on the entry and in
  an option, and reaches the record and both answers unchanged.
- Each of the six, written with a value of another type, disables its entry
  alone, in an option's table as in the entry's, with a message that names the
  key and the type it takes: a string or a float for an integer; zero or a
  negative number for an integer; anything but a boolean for a boolean;
  anything but a list for `reasoning_levels`, and a list holding anything but
  strings.
- A key cria does not define loads with any flat value, as before, and reaches
  the record and both answers unchanged.
- `reasoning = false` beside a `reasoning_levels` list loads.
- `cria docs` lists the six keys, each with its type and its meaning, from the
  definitions the load checks with. The README names them.

### 3. The TUI shows them

The labels, their order and the number format below are where the build
starts; the live round may change them, and these criteria with it.

- A live server whose record's table sets `context_window = 131072` and
  `slots = 2` shows `131k ctx` and `2 slots` on its row in the status box,
  after its picks. One that sets only one of the two shows that one.
- The context window is shown in thousands, rounded down (`128000` is
  `128k ctx`, `262144` is `262k ctx`); one below 1000 shows its digits.
- Beside a server whose table sets neither, the other rows keep their columns
  aligned. A box where no server sets either is drawn as it is today.
- An exited server's row and the stopped line are drawn as they are today.
- The detail pane shows, for the highlighted entry, one line for each defined
  key its table sets under the current picks, and none for a key it does not
  set or for a key cria does not define.
- Picking an option that sets `context_window` changes the pane's value at the
  keypress, and that value is drawn in the pick's ink.
- An entry that outgrows the pane still shows its command.
- Live, on the dev Mac, by its user: an entry given a `[meta]` table with the
  six keys, and an option that replaces `context_window`, shows them in the
  pane and follows the pick; started, its row shows the context window and the
  slots; `GET /v1/status` answers the same table under `meta`.
