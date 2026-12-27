# No AGENTS.md in the config root

On its first run cria writes an `AGENTS.md` into the config root, to point coding
agents at `cria docs`. Agents learn the tree from the CLI instead: `cria --help`
names `cria docs`, and `cria docs` prints the schema. The page is a second copy
of facts, and one that goes stale in every root that already has it, since cria
never overwrites a file. cria stops writing it.

## Specs

- `docs/specs/CONFIG.md`, Layout: the tree holds no `AGENTS.md`, and cria's
  writes are the root, `models/` and what `cria new` scaffolds.
- `docs/cria.md`, principles 4 and 5 and Scaffolding: `cria docs` is the one
  agent-facing page, and `cria --help` points at it.
- `docs/specs/SERVE.md`, Validate: the busy bypass stays out of `cria docs`.
- `AGENTS.md`, Project Facts: the hard constraint on what cria writes.
- `docs/CODING-RULES.md` §13: the texts coding agents read.
- `docs/TECH-STACK.md`: nothing is embedded in the binary.

`docs/ARCHITECTURE.md` and the README name the page too: update them in the
same change. `docs/BACKLOG.md` holds an entry on the embedded page (The embedded
`agents.md` next to nested-rules readers): remove it in the same change.

## Milestones

### 1. cria writes no AGENTS.md

- A first run with no config root creates the root and `models/`, and nothing
  else.
- A root that holds an `AGENTS.md` is left as it is: cria does not read it,
  change it or remove it.
- `cria docs` shows the layout `docs/specs/CONFIG.md` shows, and names the
  root, `models/` and what `cria new` scaffolds as cria's writes.
- `cria docs` says that which entries the router serves is in no file, names
  `cria router include`, `exclude` and `models`, and says that a client asks
  for an included entry by its id.
- `cria docs` names `cria new <id>` as the way to scaffold an entry file.
- `cria docs` says to take a model's parameters from its provider's
  recommendation and to note the source in a comment.
- `cria docs` says, under validate, to read the log the last line names.
