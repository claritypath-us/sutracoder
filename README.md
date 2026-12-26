<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/logo/logo-dark.png">
    <img src="brand/logo/logo-light.png" alt="SütraCoder" width="560">
  </picture>
</h1>

<p align="center"><strong>OK. Now code!</strong></p>

<p align="center">
  <a href="https://github.com/claritypath-us/sutracoder/actions/workflows/ci.yml"><img src="https://github.com/claritypath-us/sutracoder/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI status"></a>
  <a href="https://github.com/claritypath-us/sutracoder/releases/latest"><img src="https://img.shields.io/github/v/release/claritypath-us/sutracoder?color=0ff2d0&labelColor=1a1a3e" alt="Latest release"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/claritypath-us/sutracoder?color=0ff2d0&labelColor=1a1a3e" alt="Go version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-ffa813?labelColor=1a1a3e" alt="MIT license"></a>
</p>

**sutracoder** is a lean, provider-agnostic agentic coding CLI in Go, built in the style of
opencode and Claude Code. It is one static binary (about 13 MB, CGO-free) that
starts instantly. It runs a bounded **Plan → Act → Observe → Correct** loop
against any OpenAI-compatible or Anthropic endpoint, including:

- local servers: llama.cpp, Ollama
- pay-as-you-go APIs: DeepInfra, OpenCode Go/Zen, OpenRouter, Groq, Together, Fireworks, DeepSeek, Mistral, Gemini, xAI, Cerebras, OpenAI, Anthropic

**New here? Read the [user guide](docs/USER_GUIDE.md).** It covers setup,
every command and key, providers, keys, configuration, sessions, custom
commands, headless use and troubleshooting.

Features:

- **Interactive TUI:**
  - multi-line input
  - `/` command and `@file` completion
  - streaming markdown, collapsible reasoning and tool output, colored diffs
  - plan sidebar and inline approvals
  - live status bar showing context %, cost and mode
- **Token-frugal by design:** old tool output is pruned before anything is summarized, unchanged files are never re-sent, shell output is cleaned of escape codes and repeats, Anthropic prompt caching uses all four breakpoints, `/context` lets you leave earlier conversation out of a message, and an optional prompt optimizer (`/optimize`) rewrites long prompts. `/cost` and the status bar show the tokens saved.
- **Goals and multi-tasking:** `/queue` runs goals one after another, `/goal` and `/plan` show progress, and the `task` tool hands research to read-only sub-agents so only their answers enter the main context.
- **Provider picker:** `/connect` lists providers, asks for a missing API key, checks it, and saves it (owner-only file).
- **Headless mode:** `sutracoder -p "…"` for scripts and pipes.
- **Sessions:** stored in SQLite, with `--continue`/`--resume`, `/undo` of file edits, `/compact`, `/export`.
- **Project instructions:** `AGENTS.md` / `CLAUDE.md` are discovered automatically.
- **Custom slash commands:** reuses opencode and Claude Code command folders.
- **Model metadata:** context limits and prices come from the models.dev catalog, the same cache opencode uses.
- **Text tool mode:** for small local models whose chat template ignores native function calling.

## Install

Download the program for your system; you don't need Go or this repository.
On Linux (x86-64):

```sh
mkdir -p ~/.local/bin
curl -fsSL https://github.com/claritypath-us/sutracoder/releases/latest/download/sutracoder_linux_amd64.tar.gz \
  | tar -xz -C ~/.local/bin sutracoder
sutracoder --version
```

macOS, Windows and ARM downloads are on the
[releases page](https://github.com/claritypath-us/sutracoder/releases/latest);
the [user guide](docs/USER_GUIDE.md#2-install) has the steps for each. To build
from source (Go 1.26 or newer):

```sh
git clone https://github.com/claritypath-us/sutracoder.git
cd sutracoder
go build -o ~/.local/bin/sutracoder ./cmd/sutracoder
```

## Usage

```sh
sutracoder                                   # TUI, connects on first use
sutracoder "fix the failing parser test"     # TUI with a seeded goal
sutracoder -m deepinfra/Qwen/Qwen3-Coder-480B-A35B-Instruct-Turbo
sutracoder --provider opencode-go
sutracoder -c                                # continue the latest session
sutracoder --resume 3fa2                     # resume by id prefix
sutracoder --sessions                        # list sessions
sutracoder -p "summarize internal/agent" -q  # headless, answer on stdout
git diff | sutracoder -p - "review this"     # headless from stdin
sutracoder -p "run the tests and fix them" --yes   # auto-approve (careful)
sutracoder -p /providers                     # slash commands work headless too
```

`--model provider/model` selects the provider as well when the prefix names a
preset or a configured provider. Your last provider/model choice is remembered
in `~/.local/share/sutracoder/state.json`.

### Input

| Input | Action |
|-------|--------|
| text + `Enter` | start a goal or continue the session; while a run is in flight, the text steers it at the next turn |
| `Alt+Enter` / `Ctrl+J` | newline |
| `/cmd …` | slash command (`Tab` completes) |
| `@path` | attach a file or directory listing (`Tab` completes) |
| `!cmd` | run a shell command and add its output to the session context |
| `//text` | send a literal message that starts with `/` |
| `↑` / `↓` | input history (persisted) |

### Keys

| Key | Action |
|-----|--------|
| `Esc` / `Ctrl+S` | stop the current run |
| `Ctrl+C` | stop the run, else clear the input, else press twice to quit |
| `Ctrl+D` | quit (on empty input) |
| `Ctrl+T` / `Ctrl+O` | expand or collapse reasoning / tool output |
| `Ctrl+L` | clear the screen (the session is kept) |
| Mouse wheel, `PgUp` / `PgDn`, `Shift+↑/↓`, `Ctrl+Home/End` | scroll (`Shift`+drag selects text) |
| `y` / `a` / `n` | approve once / always for this session / deny |
| in pickers | type to filter, `↑`/`↓` choose, `Enter` select, `Esc` cancel |

### Slash commands

| Command | Action |
|---------|--------|
| `/help` | commands and keys |
| `/status` | provider, model, context, cost, session |
| `/connect [prov[/model]]` (`/provider`, `/login`) | with no argument, pick a provider from a list; asks for a missing API key and saves it |
| `/providers` | list providers and whether each key resolves |
| `/model [id \| prov/id]` | pick (no argument) or switch the model |
| `/models [tools] [name] [filter]` | list served models, tool support first then cheapest (`tools` hides no-tools models, `name` sorts alphabetically) |
| `/models refresh` | re-download the models.dev catalog |
| `/team [+role \| -role]... <goal>` | separate agents code, test, review and document it; `+role` / `-role` changes the pipeline |
| `/review [files or question]` | fresh-eyes, read-only review of uncommitted changes |
| `/roles [name [on \| off \| provider/model \| default]]` | list agent roles, set the model one uses, or put it in or out of the usual team |
| `/toolmode [native\|text]` | choose the tool-calling protocol |
| `/mode [autonomous\|supervised]` | choose the approval mode |
| `/auth [set\|remove] [prov]` (`/logout`) | check, enter or delete a key (never printed) |
| `/new`, `/clear` | start a fresh session (`/clear` also wipes the screen) |
| `/sessions`, `/resume <id>`, `/continue` | session history |
| `/retry` | re-run the last message |
| `/queue [goal\|run\|clear\|drop n]` | run goals one after another |
| `/goal`, `/plan` | current goal, plan and queue / the checklist |
| `/undo` | revert file edits from the last message |
| `/compact` | summarize older history to free up context |
| `/cost` (`/tokens`) | token usage, cache hit rate, tokens saved, estimated spend |
| `/context [full\|chat\|goal\|none] [message]` | show what fills the context, or send less of the earlier conversation |
| `/optimize [on\|off]` | rewrite long prompts into fewer tokens before sending |
| `/diff [path]` | `git diff` of the workspace |
| `/export [file]` | write the transcript to markdown |
| `/init` | analyze the repo and write `AGENTS.md` |
| `/instructions` | list the instruction files that were loaded |
| `/workspace [path]` (`/cd`) | show or set the workspace root |
| `/thinking` | show or hide model reasoning |
| `/config` | show the effective configuration |
| `/commands` | list and reload custom commands |
| `/skills`, `/skill <name> [request]` | list skills / run a request with one loaded |
| `/stop`, `/quit` | stop the run / exit |

Commands that change provider, model, mode or session are refused while a run
is in flight.

### Custom commands

Each markdown file becomes a `/name` command. A file at `sub/name.md` becomes
`/sub:name`. In the file body:

- `$ARGUMENTS` is replaced by all the arguments, and `$1`–`$9` by single ones.
- Optional YAML frontmatter can supply a `description:`.

Folders searched, project first:

- `.sutracoder/commands`, `.opencode/command(s)`, `.claude/commands`
- `~/.config/sutracoder/commands`, `~/.config/opencode/command(s)`, `~/.claude/commands`
- the brand's bundled commands (the stock build ships `/commit`)

### Skills

Agent Skills: folders with a `SKILL.md` (YAML `name` + `description`, then
instructions) in `.sutracoder/skills`, `.claude/skills`, `.agents/skills`,
`~/.config/sutracoder/skills`, `~/.claude/skills`, or bundled with the brand.
Only names and descriptions go into the system prompt; the model pulls a
skill's full text with the `load_skill` tool when a request matches. `/skills`
lists them.

### White-labelling

Name, binary name in help, splash/logo, colors, env prefix, config/data paths,
provider presets and default provider, prompts, defaults, skills and commands
all live in YAML and markdown under [`brand/`](brand/), embedded in the binary.
Overlay another brand at runtime with `--brand-dir <dir>` (or
`SUTRACODER_BRAND_DIR`, or `~/.config/sutracoder/brand/`), or edit `brand/`
and rebuild. See [docs/WHITE_LABEL.md](docs/WHITE_LABEL.md).

### Project instructions

These files are added to the system prompt, in order:

1. `~/.config/sutracoder/AGENTS.md`
2. In each directory from the git root down to the workspace: its `AGENTS.md`, or `CLAUDE.md` if there is no `AGENTS.md`
3. Any `instructions = [...]` files listed in the config

Limits are 24 KB per file and 64 KB in total. `/instructions` shows what was
loaded.

## Providers

| Preset | Endpoint | Key |
|--------|----------|-----|
| `llamacpp` (default) | `http://127.0.0.1:8080/v1` | optional `LLAMACPP_API_KEY` |
| `ollama` | `http://127.0.0.1:11434/v1`, or `$OLLAMA_HOST` | none |
| `deepinfra` | `https://api.deepinfra.com/v1/openai` | `DEEPINFRA_API_KEY` |
| `opencode-go` | `https://opencode.ai/inference/go/openai/v1` | `OPENCODE_API_KEY` |
| `opencode` (Zen) | `https://opencode.ai/inference/openai/v1` | `OPENCODE_API_KEY` |
| `openrouter`, `groq`, `together`, `fireworks`, `deepseek`, `mistral`, `gemini`, `xai`, `cerebras`, `ollama-cloud`, `openai` | OpenAI-compatible | `<NAME>_API_KEY` |
| `anthropic` | Messages API with prompt caching | `ANTHROPIC_API_KEY` |

Any provider id in the models.dev catalog also works by name. So does any
`[providers.<name>]` table in your config.

For local providers, sutracoder first probes `/v1/models` and picks a model:

- **llama.cpp router mode:** the model that is currently loaded. Its context
  size comes from the router's `--ctx-size`.
- **Other servers:** the first model listed.

For each model, sutracoder looks up its context window and output limit in the
models.dev catalog (`~/.cache/opencode/models.json` or
`~/.cache/sutracoder/models.json`). The catalog also provides prices, so
`/cost` can report dollars.

### Credentials

Keys are resolved in this order, and are never logged or printed:

1. The environment variable(s) listed for the provider.
2. A key saved from the `/connect` prompt (or `/auth set`) in
   `~/.local/share/sutracoder/credentials.json`, mode 0600. Local providers stop
   here.
3. An [edgevault](https://github.com/claritypath-us/edgevault) vault, if you
   run one (optional; v2 API, `Bearer $VAULT_TOKEN`), trying each context in
   `vault_contexts` (default `["sutracoder", "default"]`) in order. The key is
   named `KEY_<PROVIDER>` (`KEY_OPENAI`, `KEY_DEEP_INFRA`; a preset's
   `vault_key` overrides it). Each context is listed once, and a value is
   fetched only for a key that is there.
   - `VAULT_URL` and `VAULT_TOKEN` come from the environment or
     `~/.config/sutracoder/vault.env`. Set `SUTRACODER_VAULT_TOKEN` to give sutracoder its
     own token; it wins over `VAULT_TOKEN`.
   - A vault outage or a rejected token (HTTP 401) is detected once. After
     that, sutracoder fails fast instead of hanging. A context the token may
     not read (HTTP 403) is skipped.

When no key resolves, `/connect` (or your first message) asks for one in a
masked input. The key is checked against the provider and saved only if it's
accepted. It never goes into `config.toml`.

The `api_key` and header values in the config accept secret references:
`env:NAME`, `$NAME`, `vault:context/KEY`, or `vault:KEY` (which tries the
configured contexts).

### Several agents: `/team` and `/review`

`/review` has a read-only agent with a fresh context look at your uncommitted
changes. `/team <goal>` runs separate agents in turn: a **coder**, a **tester**
that must run tests and may only edit test files, a **reviewer** that checks the
change against the goal and can't edit anything, and a **documenter** that may
only edit docs. Defects go back to the coder, for up to 3 rounds, and the run
stops at a spending limit ($2 by default). Change the pipeline for one run with
`/team -documenter fix the login bug` or `/team +security …` (a role of your
own), or for good with `/roles reviewer off`. Normal messages never use these
agents. Give the tester another model so it doesn't
share the coder's blind spots: `/roles tester deepinfra/deepseek-ai/DeepSeek-V4-Flash`.
Roles are markdown files you can edit; see the
[user guide](docs/USER_GUIDE.md#22-agent-roles-team-and-review).

### Small local models: text tool mode

Some llama.cpp chat templates (Hermes-3 and others) silently drop `tools`.
Sutracoder checks for this when it connects or switches model: if llama.cpp's
`/props` reports `chat_template_caps.supports_tools: false`, text mode turns on
automatically. The same happens when a hosted provider refuses a request because
the model doesn't support tools: Sutracoder resends it in text mode and tells
you. You can also force it with `/toolmode text`, or with
`tool_mode = "text"` on the provider. In text mode, sutracoder:

- describes the tools in the system prompt
- parses Hermes-style `<tool_call>{…}</tool_call>` blocks from the reply

Even in native mode, small models often write their calls as text instead of
using the API. Sutracoder recovers these automatically, but only when the name
is a tool it actually offered, so ordinary code samples and JSON answers are
left alone. It recognizes:

- Hermes `<tool_call>` blocks
- a reply that is nothing but JSON call objects
- calls inside a code fence
- `tool_name {json}` lines

JSON that looks like a call is held back from the screen until it's classified.
If a model writes a `<tool_response>` itself, inventing a result, that text is
dropped and the model is told to make the real call; this happens at most twice
per message.

Keep native mode as the default. With `qwen2.5-coder:7b` on Ollama, native mode
fixed a test bug in 3 of 4 live runs and text mode in 2 of 4. If a model
ignores tools or keeps writing calls as prose, try `/toolmode text`.

## Configuration

`~/.config/sutracoder/config.toml` (precedence: flags > `SUTRACODER_*` env >
file > defaults). See [`config.example.toml`](config.example.toml).

```toml
provider = "llamacpp"
mode     = "autonomous"     # or "supervised"
max_turns = 100             # per run
max_tokens_budget = 0       # cumulative per run; 0 = unlimited
max_tool_output_bytes = 30720
shell_timeout_sec = 120
# context_limit = 0         # 0 = auto (catalog / server); set to override
vault_contexts = ["sutracoder", "default"]
show_thinking = true

[providers.ollama]
base_url = "http://192.168.1.50:11434/v1"

[providers.mymodal]         # any OpenAI-compatible endpoint
base_url = "https://example--serve.modal.run/v1"
model    = "my-model"
headers  = { "Modal-Key" = "vault:mymodal/MODAL_KEY", "Modal-Secret" = "vault:mymodal/MODAL_SECRET" }
context_limit = 32768
```

Data lives in `~/.local/share/sutracoder/`: the SQLite DB, the diagnostics
log, interaction JSONL, `state.json` (last provider and model) and
`history.jsonl` (input history).

## Safety

- **Path confinement:** every tool path resolves inside the workspace. Paths
  that escape through `..`, `~`, absolute paths or symlinks are rejected.
- **Shell denylist:** dangerous commands always prompt, even in autonomous mode.
  Examples: `sudo`, `rm -rf /`, `mkfs`, `dd`, `git push --force`,
  `git reset --hard`, `curl … | sh`, fork bombs.
- **Supervised mode:** also gates `execute_shell`, `write_file` and `edit_file`.
  Answer `a` to allow one tool for the rest of the session.
- **Shell process control:** shell commands run in their own process group, so a
  timeout or Stop kills the whole tree. Output is capped, keeping the head and
  the tail.
- **Undo checkpoints:** each message records the original files it touches, so
  `/undo` can revert them.
- **Run limits:** each run has turn and token limits. A model that makes
  the identical call three times in a row is warned to change approach.

## Interaction emission

Each tool call is appended as one JSON object per line to
`~/.local/share/sutracoder/interactions/<session>.jsonl` (schema 1, see
`requirements/initial_prompt.md` §3E), and mirrored into the SQLite `turns`
table. Writes are fire-and-forget: a failed write never interrupts the agent
loop.

## Development

```sh
go test ./...        # golden loop, tools, providers, app, TUI
go test -race ./...
go vet ./... && gofmt -l .
```

`third_party/clipboard` is a lazy drop-in for `github.com/atotto/clipboard`
(wired in with `replace` in `go.mod`). The upstream package probes `$PATH` at
init, which took about 0.4 s on WSL with `/mnt/c` on the path.

## Documentation

| Document | For |
|---|---|
| [docs/USER_GUIDE.md](docs/USER_GUIDE.md) | using sutracoder: full guide |
| [docs/WHITE_LABEL.md](docs/WHITE_LABEL.md) | rebranding: the `brand/` folder and `--brand-dir` |
| [brand/](brand/) | the stock brand (YAML, prompts, skills, commands) |
| [config.example.toml](config.example.toml) | a commented configuration |
| [AGENTS.md](AGENTS.md) | rules for working on this codebase |
| [requirements/initial_prompt.md](requirements/initial_prompt.md) | the specification of record |

The spec of record is `requirements/initial_prompt.md`.

## License

[MIT](LICENSE)
