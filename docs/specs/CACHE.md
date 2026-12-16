# CACHE — visibility and surgery over the Hugging Face cache

The hub cache is the single source of truth for model bytes (`docs/cria.md`,
principle 2): cria displays it truthfully and mutates it only through deliberate,
explicit operations — a delete, or a restore from the backup folder
(`docs/specs/BACKUP.md`, added 2026-12-15) — never as a side effect. This spec owns
the cache view and the deletion contract. v1 is visibility and cleaning only; growth
ideas wait in `docs/BACKLOG.md`.

## The view (settled 2026-08-18)

- One list of everything in the hub cache: GGUF repos with their quants nested
  under them, MLX repos as single rows, and anything else the cache holds (other
  models, datasets) as plain repo rows — each tagged by kind. The header shows the
  total size of the whole cache; that number matches what `du` would report, so it
  can be trusted for "where did my disk go".
- The selectable unit mirrors serving identity: a GGUF **quant**, an MLX **repo**
  (quants are models on both sides of the app); "other" repos select whole.
- Partial downloads are surfaced as reclaimable, and deletable on their own.
  **Both suffixes count** (settled 2026-08-18, from the dev Mac's own cache):
  huggingface_hub leaves `.incomplete` blobs, llama-server — which fetches every
  GGUF cria serves — leaves `.downloadInProgress` ones. Reading only `.incomplete`
  would miss every partial the llama path produces, which is most of them.
  A restore's unfinished copy (`.restoring`, `docs/specs/BACKUP.md`) is a third
  (added 2026-12-15).
- **Names are the provider's** (settled 2026-08-18): a repo, a file and a quant tag
  render exactly as Hugging Face spells them — unsloth's `UD-Q4_K_XL` keeps its
  prefix, a file cria reads no tag off shows under its own file name, extension
  included. cria never normalizes, strips or prettifies provider naming, and never
  matches it tolerantly: an entry's `quant` finds the item whose tag it spells and
  no other, so a tag written differently is honestly absent rather than quietly
  resolved to something near it. Case is the single exception, because llama.cpp's
  own `-hf repo:TAG` resolution is case-insensitive.
- **Superseded copies are visible and deletable** (settled 2026-08-19, from a
  live Unsloth re-upload): when the same file name resolves to different blobs
  in different snapshots, the copies not reachable from the current revision —
  `refs/main` when it resolves (llama-server maintains it), else the newest
  snapshot holding that name — are superseded, rendered as their own sub-rows
  under their item, and deletable as a unit. An item's bytes are its current
  copy; superseded bytes ride their own rows; the repo total still counts
  everything (du-honesty). Blobs shared with the current revision are never
  superseded, and a name only old snapshots hold is not superseded — cria
  never offers to delete the only copy of a quant. The serving guard exempts
  superseded copies: a running server maps the current inode, so unlinking the
  old blob returns the space at once (a server started before the re-upload
  still holds the old inode until it stops — the delete then frees nothing and
  breaks nothing).
- A details panel for the selected item shows what the filesystem already knows:
  snapshot revision, file list with sizes (shards summed), on-disk dates, which
  config entries reference it, and whether it is being served right now. Richer
  info (GGUF header metadata, Hub-API data) is backlog, not v1.
- **The view knows the backup folder** (settled 2026-12-15, `docs/specs/BACKUP.md`
  owns what a copy is). When `backup_dir` is set and usable:
  - a row is marked when its current revision has a complete, verified copy there,
    and the details panel says which revision is backed up and when it was verified;
  - a selection key backs up the highlighted row — a GGUF repository row stands for
    every item in it;
  - a delete's confirmation says whether a verified copy of what it removes is in
    the backup, so "delete to make room" reads as safe or not before the keypress.
    It reads that repository's record in the folder again as it opens, and says it
    is checking until the folder answers: a claim from hours ago is not one to
    delete on. `y` does not wait for the answer — the line says it is still
    checking, and a share that never answers must not hold a delete hostage. The
    line speaks of the current copy; a delete of superseded copies alone says they
    are never backed up.
  - A GGUF repository's own row is marked only when every item in it is.
  Backing up and deleting stay two keys: there is no combined move.

## Sizes

- Sizes are measured from blobs, each counted once: a sharded quant is the sum of
  its parts; a blob shared across snapshots is never double-counted. Item sizes may
  therefore not sum exactly to a repo or cache total — true bytes win over tidy
  arithmetic.
- **huggingface_hub's shared blob store counts** (settled 2026-11-16, from chunky's
  cache): hf 2.x keeps Xet downloads in a cache-wide store (`<cache>/blobs/<xx>/<hash>`,
  marked `.huggingface-shared-blobs`) and links each repo's `blobs/<etag>` to it. A repo
  counts every stored blob its links reach, so two repos linking one blob both hold it;
  the header counts the store once, whole — blobs no repo links any more included,
  because they are on disk. Repo totals may therefore not sum to the header either.

## Deletion (settled 2026-08-18)

- GGUF quant: remove its snapshot symlinks and every blob no other snapshot still
  references, sharded files included; deleting a repo's last quant removes the
  repo's remaining skeleton. MLX and "other" repos: remove the repo directory.
- Every delete confirms first, naming the bytes it will reclaim, and reports what
  was actually reclaimed after.
- The model currently being served cannot be deleted — the refusal names the
  running server; stop first. (The server maps the files; deleting under it frees
  no space and invites confusion.)
- A repository the running backup job is working on cannot be deleted from (settled
  2026-12-16, user) — the refusal names the job: a backup is reading those files, a
  restore is writing them.
- Guard by repo where a quant can't say: refuse to remove a repo's unfinished
  downloads while any server runs from that repo, since a running fetch can't be told
  from a leftover; and let a server whose reference names no quant guard its whole
  repo.
- **The shared store is hf's to free** (settled 2026-11-16): cria never writes into
  huggingface_hub's shared blob store (see Sizes). A delete is planned, guarded and
  confirmed as always; a stored file counts as reclaimed only when every valid link
  its `.refs` manifest lists is in this delete — hf's own rule — so a file another
  repo still links is kept, and the plan names who keeps it.
  - **`hf` found:** the files go through `hf cache rm --cache-dir <root> --yes` with
    the plan's `hf://` file URIs (a whole repo: its repo URI). cria then removes the
    snapshot directories that left empty, re-reads the cache and reports what was
    actually reclaimed; it reads none of hf's output — the exit status and the
    re-read are the answer. The confirmation says the delete runs through `hf`.
  - **A snapshot directory a ref names stays** (settled 2026-11-17), even emptied, in
    every delete short of the repo's last quant: hf reads a ref to a missing snapshot
    as a damaged repo and skips it, so every later delete through `hf` would do
    nothing (hf's own file delete keeps them too). A repo that already has such a ref
    takes the not-found path below.
  - **`hf` not found:** cria unlinks the repo's entries itself, reports what that
    frees, and says *"X GB stays in hf's shared store; `hf cache prune` frees it
    (it also removes old revisions and unfinished downloads)."*
  - **Superseded copies stay cria's own delete:** hf's file targets name a path in
    every revision, so they cannot take an old copy and leave the current one. A
    stored superseded copy gets the not-found message.
  - **Never `hf cache prune`:** it removes every detached revision and every
    unfinished download cache-wide — things no confirmation showed.
