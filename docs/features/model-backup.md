# model-backup — copy cached models to a second folder, and bring them back

## What it is for

chunky's models are 100 to 320 GiB each and its disk does not hold all of them. Today
a model that makes room is downloaded again when it is wanted, or moved to the NAS and
back with `chunky-model-nas.py` (benches project, 2026-12-15), by hand over ssh. This
feature gives cria that job: a config key naming the folder, a view of what the folder
holds, and backup, restore and delete started by hand (request and decisions:
2026-12-15, user).

The script stays the reference for what goes wrong. Its copying never failed; its four
reviews found data-loss paths only in deciding what may be deleted. cria already owns
that decision on the cache side (`docs/specs/CACHE.md`), which is why this feature adds
no combined "move" and no new way to delete from the cache.

## Specs

- **New:** `docs/specs/BACKUP.md` — the folder, the layout, backup, restore, delete,
  the job.
- **Changed:**
  - `docs/cria.md` — principle 2 (the one time cria copies model bytes) and the
    surface list.
  - `docs/specs/CACHE.md` — restore is the second deliberate write; `.restoring` is a
    third unfinished suffix; the view marks backed-up rows, carries the backup key,
    and a delete's confirmation says whether a verified copy exists.
  - `docs/specs/CONFIG.md` — `backup_dir`.
  - `docs/specs/CLI.md` — `cria backup [save|restore|stop]`.
  - `docs/specs/TUI.md` — the backup view.
- **For the builder to update with the change:** `docs/ARCHITECTURE.md` — the backup
  folder as a tree cria writes, the hub cache row (a delete plan *or a restore*), the
  job's record under the state tree, and the new package's row; `docs/TECH-STACK.md`,
  External tools — `caffeinate` (confirmed by the user with this feature).

## Not in this feature

Nothing scheduled; no restore when an entry starts; no combined move (back up, then
delete in the cache view); no command that re-reads old copies to check them again; no
delete from the CLI; no lock between two hosts on one folder; no mounting.

## Notes for the builder

- The script and its tests are the best description of format 1 and of the cache
  layouts: `../benches/scripts/chunky-model-nas.py` and `test-chunky-model-nas.py`.
  Read them; do not port them. cria's own cache walk and delete plans replace most of
  what the script had to build.
- Tests cannot mount a second volume, so the "different volume" test and the
  uncached read have to be reachable through a seam the tests control.
- Keys are proposed, the user's to change on sight: `n` opens the backup view; in the
  cache view `u` backs up the row; in the backup view ⏎ restores, `x` deletes and `z`
  stops the job.

## Milestones

### 1. See the backup

Read-only: the config key, reading the folder, `cria backup`, the backup view, the
cache view's marks.

- `backup_dir` parses from `config.toml`; a relative path is refused naming the key;
  `cria docs` lists the key.
- `cria backup` with no `backup_dir` exits 1 and names the key; with a folder that is
  missing or not a directory it exits 1 saying *not mounted*; with a folder on the
  cache's volume it exits 1 saying so.
- Over a folder holding a format-1 manifest shaped as the script writes it (shared
  store fields, several revisions) and a format-2 one, `cria backup` exits 0 and lists
  every item with its size, where it is (cache, backup, both) and its verified date.
- A repository with records in two revisions shows the current copy and the older
  copy as the spec's rule picks them, including the case where `refs/main` names a
  revision that does not hold the item.
- A record whose file is missing, has the wrong size, or is unverified shows its item
  as incomplete, never as backed up.
- An unreadable `manifest.json` falls back to `manifest.json.prev`; with neither
  readable the repository is reported as unreadable and the others still list.
- The backup view shows the same rows, header and reasons; the cache view marks a row
  whose current revision has a complete verified copy, and its details panel names the
  backed-up revision and date.
- The entry list gives an entry that is not cached, and whose model has a complete
  verified copy in the backup, a mark of its own; an incomplete copy or an unusable
  folder leaves the plain not-cached mark.
- The folder is not read on the TUI's tick: a folder that stops answering leaves the
  views drawing and the keys working.
- No read path writes: the folder's tree is identical before and after each of the
  above.

### 2. Back up

The job, the copy, `cria backup save` and `stop`, the cache view's key, the job in the
backup view's header.

- Backing up a complete quant leaves its files under `files/<revision>/<path>` with
  the cache's bytes, a format-2 manifest whose records are verified, and an empty
  `partial/`.
- A file whose content is already in the repository's folder under another revision
  is not copied: a record points at the existing file.
- An item with a missing file refuses; a superseded cache copy is never copied.
- A cached file whose content does not match its SHA-256 name fails its target naming
  the file, and nothing of it reaches `files/`.
- A copy whose read-back does not match stays out of `files/` and is not recorded as
  verified.
- A backup larger than the folder's free space refuses before copying anything.
- A job killed mid-copy leaves an unfinished copy; the next backup of that item
  completes and verifies it.
- A folder whose volume changes mid-job stops the job with no further write.
- A second job refuses while one runs, naming it.
- The job outlives the cria that started it; another cria reads its progress from the
  record; a record whose process is gone with no outcome reads as interrupted.
- `cria backup stop` ends the job and leaves the unfinished copy.
- With several targets and one failing, the others complete, the outcome is failure,
  and `--wait` exits 1; `save --all` takes exactly the complete items with no verified
  copy of their current revision.
- Rewriting a format-1 manifest yields format 2 with every unused field preserved; an
  unreadable manifest refuses the backup and is left untouched.
- Backing up an item again after its cache revision changed keeps the earlier
  revision's records and files, shown as an older copy.
- In the TUI: the cache view's key starts the job, the backup view's header shows its
  progress, and its end lands on the notice line.

### 3. Restore

`cria backup restore` and the backup view's key.

- Restoring a quant into a cache that lacks it leaves it complete at the backed-up
  revision as the cache walk reads it: real files in the repository's `blobs/`,
  relative links under `snapshots/`, `refs/main` written; an entry that references it
  reads as cached.
- A restore from a format-1 manifest whose records describe the shared blob store
  writes the same per-repository layout and nothing under the store.
- A file the cache already holds is not copied; an existing `refs/main` is left as it
  is.
- An item with a record that does not count as a copy refuses, naming the files.
- A copy whose read-back does not match is not given its real name and nothing links
  to it.
- A restore refuses while a server runs from that repository, naming the server, and
  refuses before copying when the cache's disk has no room.
- An unfinished restore shows in the cache view as an unfinished download, can be
  deleted there, and is continued by the next restore of that item.
- The backup copy is unchanged by a restore.
- Live, on a machine with the folder on a second volume: back up a model, delete it
  in the cache view, restore it; `hf cache ls` lists the repository and `cria start
  <entry> --wait` serves it with no download — once for a llama entry, once for a
  Splash entry. The restored model is then deleted from the cache view, restored
  again, and deleted with `hf cache rm`; each delete leaves the cache without it and
  each restore brings it back whole.

### 4. Delete from the backup

The backup view's delete, and the cache view's confirmation.

- Deleting an item's current copy removes its records and the files no other record
  points at; a file another record uses stays.
- Deleting an older copy leaves the current one whole; deleting a repository's last
  record removes its folder.
- The confirmation names the bytes to reclaim, and says *the only copy* when the
  cache does not hold that item complete at that revision; the outcome reports what
  was reclaimed.
- A delete refuses while a job works on that repository.
- Interrupted at any step, a delete leaves no record that points at a missing file.
- The cache view's delete confirmation says whether a verified copy of what it
  removes is in the backup.
