# BACKUP — model files kept in a second folder

A model that leaves the cache to make room costs hours to download again; a copy on a
NAS comes back at LAN speed (measured on chunky, 2.5 GbE, 2026-12-15: about 16 s per
GiB out, 7 s per GiB back). This spec owns the backup folder's layout, what a backup
and a restore promise, the job that runs them, and deletion on the backup side. The
cache stays the single source of truth for what is served (`docs/cria.md`, principle
2): a server never reads the backup folder.

It succeeds `chunky-model-nas.py`, the script the benches project ran first; what that
script found is where most of these rules come from.

## Principles (settled 2026-12-15, user)

- **Every operation is started by hand.** A backup, a restore and a delete each begin
  with a key or a command. Nothing is scheduled, nothing is restored because an entry
  was started, and no operation deletes as a side effect of another.
- **A copy counts only once it has been read back.** After a copy, cria reads the
  destination again, past the operating system's file cache where the platform lets it
  ask (macOS), and compares its SHA-256 with the source's. Until then the copy is
  unfinished, wherever it is.
- **The backup is readable without cria.** Plain files under their real names, no
  links, and a JSON manifest beside them.
- **A restored model is a cached model like any other.** It is served without a
  download, `hf` lists it, and it is deleted from the cache view or with `hf cache rm`
  as a downloaded one is. Back up, delete locally by either means, restore: the model
  is back, whole.
- **cria mounts nothing and stores no credentials.** The config names a folder; making
  it reachable is the user's.

## The folder

- `backup_dir` in `config.toml` names it (`docs/specs/CONFIG.md`). Without the key the
  feature is off: the view says how to turn it on, the commands refuse naming the key.
- **Usable** means: it exists, it is a directory, and it is on a different volume from
  the hub cache. An unmounted share leaves its mount point behind as a plain folder on
  the system disk, and writing a model there would fill that disk; the volume test is
  what tells the two apart. A folder that is not usable is reported in those words
  (*not mounted*, or *on the cache's own disk*) and nothing is read or written.
- A job notes the folder's volume when it starts and checks it before every write; a
  change (unmounted mid-run) stops the job there.
- Two hosts may name the same folder. cria takes no lock between hosts: two jobs on
  one repository from two machines at once is the user's to avoid.
- cria writes only inside the repository folders described below, and ignores anything
  else the folder holds.
- **The folder is read when it is asked about, never on the TUI's tick**: when cria
  opens, when the backup view opens, and when a job ends. It is a network share, and
  a share that stops answering must cost a stale mark, not a frozen screen.

## Layout

One folder per repository, named as the cache names it:

```
<backup_dir>/models--org--name/
├── manifest.json            the record of every file kept
├── manifest.json.prev       a second copy of it
├── files/<revision>/<path>  finished copies, under their real names
└── partial/<revision>/<path>  copies in progress, never beside finished ones
```

- **The manifest** holds one record per revision and path: the file's size, its
  SHA-256, where its content is under `files/`, the name its blob had in the cache,
  and when the copy was last verified. It also holds the text of the repository's
  refs.
- **Content is kept once per repository.** A record whose content is already there,
  under another path or revision, points at that file. A model update therefore
  copies only what changed.
- **Two formats.** Format 1 is the script's, and cria reads it. cria writes format 2:
  the same records, where the fields that describe huggingface_hub's shared blob store
  are optional and the blob name is a field of its own. A manifest cria rewrites
  becomes format 2 and keeps every field it does not use as it found it. The script
  refuses a format-2 manifest, so a repository cria has written to is cria's from
  then on (settled 2026-12-15, user: fine as long as a restored model is whole, which
  the principle above promises). The script recorded the store's internals because it
  rebuilt the cache exactly as it had been; cria does not rebuild the store (Restore),
  so writing them would only keep the script working.
- **A manifest that cannot be read is never replaced**: it is the only record of what
  the files are. cria falls back to `manifest.json.prev`, and refuses a repository
  folder that holds `files/` and no readable manifest.
- **A record counts as a copy only while its file is there, with the recorded size,
  and it is verified.** Anything less is reported as incomplete and is never restored
  from, never offered as a reason a cached file is safe to delete. A record the
  script marked as copied from a damaged file (its `note`) never counts either: its
  recorded hash is not the file's own name, and restoring it would put a damaged
  file back.
- **A manifest whose records cannot be placed is unreadable as a whole** (settled
  2026-12-16): a record whose revision or path is not a plain relative name. A
  record that is wrong in itself — a location outside `files/`, a blob name that
  is another SHA-256 than its own — only does not count.

## What a row is

- The unit is the cache view's (`docs/specs/CACHE.md`): a GGUF quant, an MLX
  repository, an "other" repository whole. A GGUF repository row stands for every item
  in it. The same naming rules that read a quant off a cached file's name read it off a
  manifest's path.
- **A unit is the files its current revision names** (settled 2026-12-16, from
  review). A file the cache counts as the unit's and that revision does not name
  may be left out only as a shard of a series the revision replaces with a complete
  series of its own — a model re-cut upstream. Any other such file (an update that
  stopped half-way, a file dropped upstream that an older snapshot still names)
  makes the unit one cria cannot back up: it refuses, naming the files, and the row
  never reads as backed up. Deleting the model and fetching it again gives a cache
  that can be. The rule errs toward refusing because the looser one marked a model
  as backed up when only its config was (`docs/BACKLOG.md` holds the cases it
  turns away).
- **The current copy** of an item follows the cache's own rule for superseded files,
  read off the manifest: the revision the manifest's `refs/main` names when it holds
  that item, else the most recently verified revision that does. Copies of the item in
  other revisions are **older copies**: rows of their own, deletable, never restored.
  cria creates one only when a model is backed up again after an update; the script's
  manifests may already hold several.

## Backup

- **Only a complete item is backed up**: every file present in the cache's current
  revision. Superseded cache copies are never backed up.
- **A repository target with an incomplete item refuses whole**, naming the items
  (settled 2026-12-16, user): the user waits for the download or removes the
  unfinished one, and then backs up a repository that is what it looks like.
  Rejected: backing up the complete items and naming the skipped ones — a repository
  row that reads as backed up while one of its quants is not.
- Per file: when a verified copy of the same content is already in the repository's
  folder, a record is added and nothing is copied. Otherwise the file is copied into
  `partial/`, read back, compared, moved into `files/` and recorded as verified.
- **The reference hash is the cache's own name for the file where it has one.** Large
  files sit in the cache under their SHA-256, the hash they were downloaded against. A
  cached file whose content does not match its own name fails the backup, naming the
  file: it is damaged, and a backup of it would be too.
- A backup refuses, before copying, when the folder has no room for what it would copy
  with 1 GiB to spare (settled 2026-12-16, user; the script's reserve).
- An interrupted copy is continued by the next backup of the same item, and is always
  read back whole.
- A backup with nothing to copy writes nothing: a script's manifest stays format 1
  until cria has a record to add.
- **A backup deletes nothing**, in the cache or in the folder. After an update the
  earlier copy stays as an older copy until the user deletes it.
- **A backup runs whatever is being served.** It only reads the cache. Whether an hour
  of disk reads beside a running model is acceptable is the user's call at the key.

## Restore

- A restore brings back an item's current copy, and refuses, naming the files, when
  any of its records does not count as a copy.
- A file the cache already holds at that revision is left as it is and not read.
- **A restore refuses when the cache holds the item at another revision** (settled
  2026-12-16, user), naming that revision: the restored files would land as superseded
  copies no server reads. Deleting the cached one first is the way to the older one.
- **What it writes is the layout `llama-server` itself writes** (settled 2026-12-15):
  the content as a real file in the repository's own `blobs/`, under the blob name the
  manifest recorded (its SHA-256 when it recorded none), and a relative link at
  `snapshots/<revision>/<path>`. cria never writes into huggingface_hub's shared blob
  store (`docs/specs/CACHE.md`), so a restore does not rebuild it.
  - **Why not the store:** only `hf` 2.x downloads land there; `llama-server` never
    writes it. It is hf's own format — files named by a hash that is not their
    SHA-256, each with a list of who links it that `hf cache rm` and `hf cache prune`
    trust — and a list cria wrote wrong would make hf delete, or keep, the wrong
    bytes. The per-repository layout is the one every tool has read for years.
  - `hf` reads this layout: on the dev Mac, `hf` 2.7.0 lists the repositories
    `llama-server` downloaded this way beside its own (2026-12-15).
  - Consequences: a model `llama-server` downloaded comes back exactly as it was. One
    `hf` downloaded into the store comes back in its repository's own folder and
    behaves the same; content two repositories shared through the store comes back
    once in each repository restored.
- The copy lands in `blobs/` under an unfinished name of cria's own (`.restoring`),
  which neither `hf` nor `llama-server` would continue as a download of theirs. It is
  read back and compared with the record before it takes its real name. The cache view
  counts it as an unfinished download (`docs/specs/CACHE.md`).
- **A file under the right blob name with the wrong size is damaged, and the
  verified copy replaces it** (settled 2026-12-16). Blob names are content hashes
  and every tool writes under an unfinished name first, so nothing can be writing
  it; no server runs from the repository while a restore does.
- An item the cache already holds whole succeeds with nothing copied. A GGUF
  repository row restores every item in it, and refuses whole when any would.
- A restore creates the cache's own folder when it is missing and nothing above
  it: a missing parent is what an unmounted disk looks like, and it refuses.
- `refs/main` is written when the repository has none, naming the restored revision.
  Other refs and hf's file listings are their tools' to rebuild.
- **A restore puts back the revision that was backed up.** Whether a server then
  fetches a newer one is the server's business, as with any cached model.
- A restore refuses while a server runs from that repository: a server started on a
  missing model is fetching the same files.
- A restore refuses, before copying, when the cache's disk has no room for it with
  20 GiB to spare (settled 2026-12-16, user): that disk is usually the system's, and
  one filled to the last byte hurts the whole machine.
- The backup copy stays after a restore.

## Delete

- Deletable: an item's current copy, an older copy, a repository whole. A delete
  removes the records, then every file no remaining record points at; the
  repository's folder goes with its last record.
- Every delete confirms first, naming the bytes it will reclaim, and reports what was
  reclaimed after, as cache deletion does.
- **The confirmation says when this is the only copy**: when the cache does not hold
  that item, complete, at that revision.
- **A delete refuses while any job runs** (settled 2026-12-16; first written as "a
  job working on that repository"). It runs in the cria that asked, one delete at a
  time per host, and holds the job's own lock while it writes — which is what keeps
  a job from starting in the middle of it.
- **A delete removes what was confirmed or nothing**: it reads the manifest and the
  cache again as it executes, and refuses when what it would remove has changed.
- **Two records that reach one file share it**, however each spells it (case,
  Unicode form, a hard link): the file stays while either remains. A remaining
  record cria cannot look at refuses the delete — it keeps the file when it cannot
  tell.
- A repository row deletes the repository whole, older copies and unfinished copies
  included. Anything in its folder cria does not recognise stays, and the folder
  with it; the confirmation and the outcome name what stays.
- A repository whose manifest cannot be read offers no delete: the manifest is the
  only record of what its files are.

## The job

- A backup and a restore run as **a job: a detached `cria` process** in a session of
  its own, as a server is (`docs/cria.md`, principle 3). Closing the TUI stops
  nothing; the next cria finds the job through its record.
- **One job at a time per host.** A second request refuses, naming the running one.
- **A request refuses on what cria can tell without the share**: a job already
  running, an unknown target, an unusable folder, an incomplete item, and for a
  restore a server running from that repository. Everything that needs the share —
  room, a manifest that cannot be read, a record that does not count — fails its
  target inside the job, before it copies anything. A key in the TUI therefore never
  waits on the share.
- A job takes one or more targets and works through them in order. A target that fails
  is recorded with its reason and the job goes on to the next; the job's outcome is
  failure when any target failed.
- **The job writes its own record** under `~/.local/state/cria/`: what it is doing,
  its targets and their outcomes, the file in hand, bytes done of bytes to do, and
  when it started. The views read that record; nothing reads the job's output. The
  record of the last job stays until the next one starts, so a job that ended while no
  cria was open is still reported. A record whose process is gone and that carries no
  outcome reads as *interrupted*.
- **A lock says a job runs, not a pid** (settled 2026-12-16): the job holds a lock
  file under the state tree for as long as it lives. The kernel frees it when the
  process ends, however it ends, so a job that died is told from one that runs
  without trusting a recorded pid, and two requests cannot both start. The job's
  own error output is kept beside its record, for the last job only.
- **Stop** asks the job to end. The copy in hand stays as an unfinished copy and the
  next job on that item continues it.
- On macOS the job holds off idle sleep for as long as it runs (`caffeinate -i`), since
  a sleeping Mac drops the share.
