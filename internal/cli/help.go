package cli

// helpPage is what `cria --help`, `cria -h` and `cria help` print. It is the
// whole surface on one screen: what each subcommand is for, what the flags do,
// what the exit codes mean, and where the config schema lives — the page someone
// meeting cria reads before they read anything else (docs/specs/CLI.md).
//
// It does not restate the schema. `cria docs` prints that from the definitions
// the parser uses, so this page points at it rather than growing a second copy
// that drifts (docs/cria.md, principle 5).
//
// The last block is addressed to a coding agent, because one is the expected
// reader: it names the one command that proves a freshly written entry actually
// serves (docs/cria.md, principle 5).
const helpPage = `cria — local LLM servers from a config tree

USAGE
  cria                      open the TUI
  cria <subcommand> [flags]

SUBCOMMANDS
  start <id> [picks] [--wait]  start the entry <id>; --wait blocks until it serves or fails
  stop [<id>]                  stop a running server; the id is required when several run
  status [--json]              what every server cria started is doing right now
  router [verb] [<id>]         the one router process this host runs and the models under it:
                               status (bare), start, stop, models, include, exclude, load, unload
  validate <id> [picks]        prove the entry serves: swap it in, ask it for a completion, swap back
  bench [<id>] [flags]         measure a running server: decode on code and prose tasks,
                               then prefill and decode tokens/second per prompt size
  backup [verb] [<target>...]  the backup folder backup_dir names and the one job run against it:
                               status (bare), save <repo[:quant]>... or --all, restore <repo[:quant]>..., stop
  remote [token|launchd|systemd]
                               listen for a coordinator on the LAN: status, entries, start and stop over
                               HTTP, on the port config.toml's [remote] names; token prints what it has to
                               send, launchd (macOS) and systemd (Linux) generate the file that keeps it running
  list [--paths]               the entries the config tree declares
  new <id> [--llama|--mlx|--vllm|--splash|--script]
                               scaffold an entry file and open your editor on it
  edit <id>                    open an entry's file in $VISUAL, else $EDITOR
  docs                         print the config schema and a complete example of every file
  wired-limit <MB>             generate the launchd plist that pins iogpu.wired_limit_mb
  update                       replace this binary with the latest GitHub release
  help                         this page

FLAGS
  --wait         start: block until the server answers its health endpoint, or fails;
                 backup save, restore: block until the job ends, exit 0 only when every target succeeded
  --all          backup save: every complete item in the cache with no verified copy yet
  --json         status, bench: emit the same facts as one JSON document
  --ignore-busy  validate, router unload: act even while the server answers a request
  --only         bench: run one part alone, tasks or sweep (default both)
  --sizes        bench: the sweep's prompt sizes in tokens, comma-separated, 96 the smallest
                 (default 96,4096,16384)
  --runs         bench: the sweep's measured runs per size (default 3)
  --gen          bench: tokens each sweep run asks the server to generate (default 256)
  --paths        list: add each entry's file path
  --llama        new: scaffold a llama entry — the backend a bare cria new takes
  --mlx          new: scaffold an mlx entry
  --vllm         new: scaffold a vllm entry
  --splash       new: scaffold a splash entry
  --script       new: scaffold a script entry — served by a script of your own
  --version      print the version of this binary
  --help, -h     this page

PICKS
  An entry can declare choices — quants, context sizes, layouts — and a start picks
  along them: cria start <id> [choice=option ...] [--wait], as in cria start qwen quant=q6.
  A pick there is one-shot: it composes that launch and leaves the stored picks alone.
  cria validate takes the same picks — the combination it proves.
  cria router include takes them too, and there they are stored: the combination the
  router holds that entry under, which may differ from the one a bare cria start uses.
  cria list prints each entry's choices with its current pick marked.

EXIT CODES
  0 the asked-for thing is true or done, 1 it is not, 2 the command line could not be routed.
  validate: 0 it serves, 1 it does not and the machine is as it was found, 2 refused
  before touching anything, 3 the swap was left half done — the last line says what
  is serving now and what to put back.

CONFIG
  The tree is ~/.config/cria: you write it, cria reads it and drives what it declares.
  config schema and examples: cria docs

  agents: cria docs prints everything needed to write entries; prove one serves with
  cria validate <id> [choice=option ...] — it swaps the entry in, asks it for a real
  completion, and puts back whatever it displaced. start and stop stay the manual verbs.
`
