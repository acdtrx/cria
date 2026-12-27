# cria

*A cría is a baby llama: something you raise, feed, and keep track of.*

cria is a single-binary TUI for serving local LLMs on one machine. It starts,
watches and stops llama.cpp's `llama-server`, mlx-lm's `mlx_lm.server`,
vLLM's `vllm serve`, Splash's `splash serve` and any script of your own that serves
a model, driven by a plain TOML config tree meant to be written by humans and coding
agents alike — and it shows the Hugging Face cache as it really is on disk, down to
deleting a single quant from a multi-quant GGUF repo, which nothing else does.

No daemon: servers are spawned detached and outlive the TUI; closing it stops
nothing, and the next launch re-attaches. No downloader and no model registry of
its own: servers fetch their models by Hub reference into the standard Hugging
Face cache, and cria watches the bytes arrive.

![the cria TUI: serve view with a running server](docs/cria.png)

## Install

Apple silicon macOS (the lived-on platform), or Linux — x64 works in light
real-world testing (serve, download with progress, logs, stop); arm64 builds are
provided untested:

```sh
curl -fsSL https://raw.githubusercontent.com/acdtrx/cria/main/install.sh | sh
```

Or grab a tarball from the [latest release](https://github.com/acdtrx/cria/releases/latest),
or build from source (Go, no cgo): `git clone … && cd cria && go build -o ~/.local/bin/cria .`

Once installed, `cria update` fetches and swaps in the latest release.

You bring the servers — cria orchestrates and never installs. One recipe per
tool, with the version gotchas, is in [docs/BACKENDS.md](docs/BACKENDS.md):

- [`llama-server`](docs/BACKENDS.md#llama-server) (llama.cpp) — build b8498 or newer
  (older builds keep a private model cache cria can't see; the tool check tells you)
- [`mlx_lm.server`](docs/BACKENDS.md#mlx_lmserver) (mlx-lm) — optional, Apple silicon
- [`vllm`](docs/BACKENDS.md#vllm) (vLLM) — optional, Linux with an NVIDIA GPU
- [`splash`](docs/BACKENDS.md#splash) (Splash) — optional, Apple silicon
- a script of your own — for anything else that speaks the OpenAI API, containers
  across a cluster included: `cria docs` prints what the script owes cria
- [`hf`](docs/BACKENDS.md#hf) (Hugging Face CLI) — only for `hf auth login` if
  you use gated repos

## Quick start

```sh
cria new qwen3-30b        # scaffolds the entry and opens your $EDITOR on it
cria docs                 # the whole config schema, with complete examples
```

```toml
backend = "llama"
repo = "unsloth/Qwen3-30B-A3B-GGUF"
quant = "UD-Q4_K_XL"       # spelled exactly as the repo names it
port = 8080
args = ["--ctx-size", "16384", "--jinja"]   # the server's own flags, verbatim
```

```sh
cria start qwen3-30b --wait   # first start downloads, then serves; exit 0 = healthy
cria status --json            # machine-readable truth
cria                          # the TUI: serve view, cache view, logs, surgery
```

Point any OpenAI-compatible client at `http://localhost:8080/v1`. Swapping models
behind that port is `cria stop` + `cria start <other>` — the endpoint never changes.

## Built for coding agents

The expected way a model entry gets written is asking an agent to derive one from
the model card. Everything supports that loop:

- `cria docs` prints the schema and examples **from the same definitions the
  parser uses** — it cannot drift from the binary; the config root carries an
  `AGENTS.md` pointing agents at it
- `cria start <id> --wait` exits 0 only when the server actually serves (for MLX
  that includes loading the weights); `cria status --json` is the stable machine
  contract; `cria list --paths` locates entry files
- an entry that needs another build of its server — a pull request, a fork — names
  it with `program = "/absolute/path"`; every other entry keeps the host's own,
  and the options of a `[[choice]]` can each name one, to compare builds
- a server cria has no engine for is an entry with `backend = "script"`, whose
  `program` is a script you write; `cria new <id> --script` scaffolds one
- a broken entry file disables only itself, and the error names the file, the
  key, and the fix

In practice, adding a model is one prompt to your coding agent:

> Create a cria entry for `unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_XL` with the model
> maker's recommended parameters for coding-agent use. Run `cria docs` to see
> how entries work, then prove yours serves with `cria start <id> --wait`.

## From another machine

`cria remote` listens on the LAN so that a program on another machine can ask this
host, over HTTP, what it is serving and what it could serve, and start and stop its
models. It runs in the foreground, on the port you give it:

```toml
# ~/.config/cria/config.toml
[remote]
port = 8070
```

```sh
cria remote                   # on the host; servers keep running when it ends
cria remote token             # prints the token every request has to carry

# from the other machine
curl -H "Authorization: Bearer $TOKEN" http://host.local:8070/v1/status
curl -H "Authorization: Bearer $TOKEN" http://host.local:8070/v1/entries
curl -H "Authorization: Bearer $TOKEN" -d '{"id": "qwen3-30b"}' http://host.local:8070/v1/start
curl -H "Authorization: Bearer $TOKEN" -d '{"id": "qwen3-30b"}' http://host.local:8070/v1/stop
```

A start answers once the server is spawned, and status says when it is running. It
never downloads: a model that is not in the cache is refused, and so is a port that is
taken.

What a program needs to know to use a model — its context window, its output limit,
whether it reasons — goes in the entry's `meta` table. cria hands it on, in the
entries and in the status of the server it started:

```toml
meta = { context_window = 16384, reasoning = true }
```

`context_window`, `max_output_tokens`, `slots`, `reasoning`, `reasoning_levels` and
`vision` each have a type and a meaning a reader can rely on, which `cria docs` gives;
cria checks the type and reads no more of them. Any other key is accepted and handed on
as it is.

To keep the listener running, have cria print the file for the host's own service
manager. The file is on stdout, and the steps to install, check and remove it are on
stderr; cria installs nothing itself:

```sh
cria remote launchd           # macOS: a launchd agent, started when you log in
cria remote systemd           # Linux: a systemd user unit, started at boot once you
                              # let it run with nobody logged in (a step it prints)
```

It is plain HTTP, meant for a network you trust. The requests, the documents and the
refusals are in [docs/specs/REMOTE.md](docs/specs/REMOTE.md).

## What it deliberately is not

Not a daemon, not a proxy or auto-swapper, not a model registry, not a chat
client, not a metrics dashboard — and it never parses server logs (logs are
shown raw; information comes from documented HTTP endpoints and the filesystem).
The philosophy lives in [docs/cria.md](docs/cria.md); the per-subsystem contracts
in [docs/specs/](docs/specs/).
