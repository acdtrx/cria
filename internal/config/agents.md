# cria config — notes for coding agents

This tree is cria's interface. You write it; cria reads it and drives what it
declares, and never rewrites a file here. Your comments and formatting survive.

## Get the schema from the binary

Run `cria docs`. It prints the whole key reference plus a complete commented
example for each backend and for `config.toml`, generated from the same
definitions cria's parser checks files against — it cannot be out of date. Do not
learn the schema from this page.

## Writing an entry

- One file per launchable thing: `models/<id>.toml`. The id is the filename minus
  `.toml`, and it is what `cria start <id>` takes.
- `cria new <id> [--llama|--mlx|--vllm|--splash|--script]` scaffolds a commented
  starting file (the same example `cria docs` prints) and opens `$EDITOR` on it — or
  write the file from scratch; both end at the same schema.
- Another model is another entry file. One model run in variations — quants,
  context sizes, feature toggles — declares them as `[[choice]]` axes inside its
  own file, one axis per thing that varies, and flags that must vary together in
  the same option.
- cria composes the model, port and host flags itself. Every other server flag
  goes in `args`, verbatim — the tokens you would type on the command line;
  check the server's own `--help` for what belongs there, since cria does not
  validate them.
- An entry is served by the host's own program for its backend. When a model needs
  another build of that server — a pull request, a fork — name it with
  `program = "/absolute/path"`. The path is true of one machine: where it names
  nothing cria can run, the entry is listed and does not start. Leave the key out
  otherwise. To compare builds on one model, declare a `[[choice]]` whose options
  each name a `program`.
- A server cria has no engine for, or one that is no process on this host — a
  cluster's containers — is served by a script of your own: `backend = "script"`,
  with `program` naming it. Write the script against THE SCRIPT CONTRACT in
  `cria docs`, and try it in a terminal before cria starts it.
- What this machine serves *every* entry of one backend with goes in
  `engines/<backend>.toml` — an `args` list like an entry's. A flag the entry
  sets overrides it, and a picked option's overrides both.
- `engines/router.toml` configures the one router process this host runs: no
  entry declares the router, it serves ordinary entries, and its file carries a
  port of its own besides the `args` every model it serves starts from.
  `cria router start|stop|status` is its lifecycle.
- **Which entries the router serves is not in the tree.** It is cria's own state,
  set with `cria router include <id> [choice=option ...]` and dropped with
  `cria router exclude <id>`; `cria router models` lists what it holds. An
  included entry keeps its own file unchanged, is served under the combination
  the include named — which may differ from the one a bare `cria start` uses —
  and clients address it by its entry id.
- What a program using the model has to know and no server flag tells it — the
  context window it may fill, its output limit, whether it reasons — goes in the
  entry's `meta` table, and a picked option's `meta` is laid over it. Write each
  fact META KEYS in `cria docs` defines under the key it gives, with the type it
  gives: a reader of `cria remote` relies on both. Any other key is accepted, for a
  program that asks for it; its value is a string, a number, a boolean or a list of
  those. Keep the table true to `args` when you change them. As in any TOML table, a
  key written below a `[meta]` header belongs to it, here with no error to say so,
  so write that header after the entry's other keys.
- Take parameters from the model provider's own recommendation and note the source
  in a comment.
- Tree-wide settings live in `config.toml`: `default_port`, `default_host`,
  `logs_kept`, where `cria remote` listens (`[remote]`), and absolute paths to the
  tools.

## Validate what you wrote

    cria validate <id> [choice=option ...]

One blocking command, and it leaves the machine as it found it: cria stops
whatever server holds the entry's port, starts the entry, waits until it serves,
asks it for one real completion, stops it, and puts the displaced server back
under its own picks. Servers on other ports are never touched.

    0  it serves
    1  it does not; the last line says what failed
    2  cria refused and touched nothing — unknown entry or pick, a missing tool
       or program, or a port held by something it must not stop
    3  the swap was left half done; the last line says what is serving now

Read `log` from `cria status --json` and tail that file to find out why a
validation failed.

`cria start <id> [--wait]`, `cria status --json` and `cria stop <id>` are still
the manual verbs, for driving a server you want left running.

A file cria refuses disables only itself, and the error names the file and the
offending key.
