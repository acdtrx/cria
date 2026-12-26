# The listener on Linux

`cria remote` runs on a Linux host today — a four-node cluster's head answers a
coordinator through it — but two things there are missing: cria prints nothing
that keeps the listener running (the unit on that host was written by hand),
and `GET /v1/status` reports the host's memory as 0.

## Specs

- `docs/specs/REMOTE.md`, Keeping it running: the systemd user unit.
- `docs/specs/CLI.md`: `cria remote systemd`.
- `docs/specs/REMOTE.md`, `host.memory_bytes`: unchanged — it is the host's
  physical memory, 0 where cria cannot read it; Linux stops being such a place.

`docs/BACKLOG.md` holds both as entries (Platform & distribution): remove them
in the change that resolves each.

## Milestones

One milestone. Its criteria are checked by tests that run on macOS and in CI's
Linux job; the live criterion is run on the Linux host by its user.

### 1. A unit to install, and the memory read

- On Linux `cria remote systemd` prints a unit to stdout and nothing else
  there: `ExecStart` is the path the command was run from, then `remote`; the
  working directory is the user's home; the environment holds `PATH` and those
  of `HF_HOME`, `HF_HUB_CACHE` and `XDG_CACHE_HOME` that are set, and never
  `HF_TOKEN`; stdout and stderr are appended to
  `~/.local/state/cria/remote/remote.log`; it restarts when it exits; only the
  listener is ended at a stop (`KillMode=process`); a process the kernel
  kills for memory leaves the unit running (`OOMPolicy=continue`); the stop
  is given 240 seconds; it is wanted by `default.target`.
- The steps go to stderr: where to save the unit
  (`~/.config/systemd/user/cria-remote.service`), how to load, enable and
  start it, `loginctl enable-linger` and what it is for, how to check it, how
  to remove it, when to print it again, and that `HF_TOKEN` is not in it.
- A binary path, a home or a `PATH` holding a space or a percent sign, and a
  home or a `PATH` holding a double quote or a backslash, is written so that
  systemd reads back the same string; a binary path holding a quote, a
  backslash or a dollar sign is refused, naming the path.
- Off Linux `cria remote systemd` exits as `cria remote launchd` does off
  macOS, naming the platform; on macOS it names `cria remote launchd`, and
  `cria remote launchd` on Linux names `cria remote systemd`.
- `cria --help` lists `systemd` beside `launchd`; the README's section on
  keeping the listener running says what to run on Linux.
- On Linux `GET /v1/status` reports the host's memory in `host.memory_bytes`;
  `cria wired-limit` still refuses there, as before.
- Live, on the cluster's head: the printed unit replaces the hand-written
  one; the listener answers after `systemctl --user restart cria-remote`; a
  server started through the listener is still serving after that restart;
  `GET /v1/status` reports the node's memory.
