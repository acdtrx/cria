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

`docs/ARCHITECTURE.md` and the README name the page too: update them in the
same change. `docs/BACKLOG.md` holds an entry on the embedded page (The embedded
`agents.md` next to nested-rules readers): remove it in the same change.

## Milestones

### 1. cria writes no AGENTS.md

- A first run with no config root creates the root and `models/`, and nothing
  else.
- A root that holds an `AGENTS.md` is left as it is: cria does not read it,
  change it or remove it.
- `cria docs` shows no `AGENTS.md` in the layout and names none among cria's
  writes.
- `cria docs` says that which entries the router serves is in no file, and
  names `cria router include`.
- Whatever else the page told an agent that `cria docs` does not, `cria docs`
  now says: the builder lists those before building.
- The binary carries no copy of the page.
