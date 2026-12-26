<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../brand/logo/logo-dark.png">
  <img src="../brand/logo/logo-light.png" alt="SütraCoder" width="360">
</picture>

# sutracoder user guide

This guide covers everything from a first run to custom commands and scripting.
For a one-page overview, see the [README](../README.md).

**Contents**

1. [What sutracoder is](#1-what-sutracoder-is)
2. [Install](#2-install)
3. [Quick start](#3-quick-start)
4. [The interface](#4-the-interface)
5. [Talking to the agent](#5-talking-to-the-agent)
6. [Slash commands](#6-slash-commands)
7. [Providers and models](#7-providers-and-models)
8. [API keys and the vault](#8-api-keys-and-the-vault)
9. [Configuration](#9-configuration)
10. [Sessions, undo and context](#10-sessions-undo-and-context)
11. [Project instructions (AGENTS.md)](#11-project-instructions-agentsmd)
12. [Custom slash commands](#12-custom-slash-commands)
13. [Headless mode and scripting](#13-headless-mode-and-scripting)
14. [Safety and approvals](#14-safety-and-approvals)
15. [The agent's tools](#15-the-agents-tools)
16. [Working with small local models](#16-working-with-small-local-models)
17. [Files and directories](#17-files-and-directories)
18. [Troubleshooting](#18-troubleshooting)
19. [Moving over from opencode](#19-moving-over-from-opencode)
20. [Skills](#20-skills)
21. [White-labelling](#21-white-labelling)
22. [Agent roles: /team and /review](#22-agent-roles-team-and-review)

---

## 1. What sutracoder is

sutracoder is a coding agent for your terminal, in the style of opencode and
Claude Code. You describe a goal. The model then works on it in a loop: it plans,
reads and searches your code, edits files, runs commands and checks the
results, until the goal is met or it needs you.

- **Any model:** local llama.cpp and Ollama, or a
  pay-as-you-go API such as DeepInfra, OpenCode Go, OpenRouter, Anthropic or
  OpenAI. You can switch provider or model mid-session.
- **One small binary:** a static executable of about 13 MB with no runtime
  dependencies. It starts instantly.
- **Bounded and safe:** file access is confined to your workspace, dangerous
  commands always ask first, every run has turn limits, and file edits can
  be undone.

## 2. Install

Most people only need the program itself, one file with nothing else to
install. You need Go and the source code only to change sutracoder.

### Download the program

| System | File |
|---|---|
| Linux, Intel or AMD (also Windows with WSL) | `sutracoder_linux_amd64.tar.gz` |
| Linux, ARM | `sutracoder_linux_arm64.tar.gz` |
| macOS, Apple silicon | `sutracoder_darwin_arm64.tar.gz` |
| macOS, Intel | `sutracoder_darwin_amd64.tar.gz` |
| Windows, Intel or AMD | `sutracoder_windows_amd64.zip` |
| Windows, ARM | `sutracoder_windows_arm64.zip` |

**Linux, macOS and WSL.** Set `FILE` to the one for your system:

```sh
FILE=sutracoder_linux_amd64.tar.gz
mkdir -p ~/.local/bin
curl -fsSL https://github.com/claritypath-us/sutracoder/releases/latest/download/$FILE | tar -xz -C ~/.local/bin sutracoder
sutracoder --version
```

If the shell says `command not found`, add `~/.local/bin` to your `PATH`: put
`export PATH="$HOME/.local/bin:$PATH"` in `~/.bashrc` or `~/.zshrc` and open a new
terminal. If macOS refuses to open a file you downloaded with a browser, run
`xattr -d com.apple.quarantine ~/.local/bin/sutracoder`.

**Windows.** WSL is recommended, because sutracoder is tested on Linux. To run it
directly, download the zip from the
[releases page](https://github.com/claritypath-us/sutracoder/releases/latest),
unpack `sutracoder.exe` into a folder on your `PATH`, and install
[Git for Windows](https://git-scm.com/download/win): the agent needs its `bash`
on your `PATH` to run commands.

`checksums.txt` on the releases page has the SHA-256 of every file. To update,
download again. Your settings and sessions are kept.

### Build from source

You need [Go](https://go.dev/dl/) 1.26 or newer.

```sh
git clone https://github.com/claritypath-us/sutracoder.git
cd sutracoder
go build -trimpath -ldflags="-s -w" -o ~/.local/bin/sutracoder ./cmd/sutracoder
```

A program built this way shows its version as `dev`.

## 3. Quick start

```sh
cd ~/my-project
sutracoder
```

The interface opens immediately; sutracoder doesn't connect to a model until
you send your first message. Type a goal and press **Enter**:

```
the parser test in internal/parse is failing — find out why and fix it
```

On the first message, sutracoder connects to the default provider (local
llama.cpp at `127.0.0.1:8080`, or whatever you used last). You'll see a line like:

```
✓ connected llamacpp · Qwen2.5-Coder-7B · ctx 8.2k · out 2.0k
```

Then the model works on your goal: its tool calls, their results and its
answer appear as they happen. When it finishes, type a follow-up in the same
box. Follow-ups continue the same conversation.

To use another provider:

```
/connect deepinfra
/connect ollama
/model opencode-go/kimi-k3.1-pro
```

Useful next steps: `/help` lists everything, `/providers` shows which providers
have a working key, and `/models` lists what the current provider serves.

## 4. The interface

```
┌──────────────────────────────────────────────────────┬──────────────┐
│ transcript: your messages, the model's answers,      │ plan         │
│ reasoning (collapsible), tool calls with results,    │ ✓ read code  │
│ diffs of edits, system notes                         │ ▸ fix parser │
│                                                      │ ○ run tests  │
├──────────────────────────────────────────────────────┴──────────────┤
│ > your message (multi-line, grows up to 8 rows)                     │
├─────────────────────────────────────────────────────────────────────┤
│ ⠋ Executing ● deepinfra · Qwen3-Coder   ctx 30.1k/131k 23% · $0.0142 │
└─────────────────────────────────────────────────────────────────────┘
```

- **Transcript:** answers are rendered as markdown. Edits show coloured diffs.
  Long tool output and the model's reasoning are collapsed (see the keys below).
- **Plan sidebar:** the model's checklist, kept up to date through its
  `update_plan` tool. It appears beside the transcript when the terminal is at
  least 100 columns wide, and inline otherwise.
- **Status bar:**
  - activity, with a spinner while a run is going: Connecting, Thinking,
    Streaming, Executing, Compacting or Idle
  - a connection dot: `●` connected, `○` not yet
  - provider and model
  - context used and the window size, as a percentage (highlighted from 80%)
  - estimated cost so far, or a token count for unpriced models
  - `supervised` when that mode is on
  - `↓ scrolled` when you've scrolled away from the bottom (`Ctrl+End` jumps back)

  `/status` shows the session id and more.

### Keys

| Key | Action |
|---|---|
| `Enter` | send the message |
| `Alt+Enter` or `Ctrl+J` | new line in the message |
| `Tab` | accept a `/command` or `@path` completion |
| `↑` / `↓` | input history (saved across sessions); in the completion popup, move the selection |
| `Esc` or `Ctrl+S` | stop the current run (the session is kept); `Esc` also closes the completion popup |
| `Ctrl+C` | stop the run if one is going; otherwise clear the input; press twice to quit |
| `Ctrl+D` | quit (when the input is empty) |
| `Ctrl+T` | expand or collapse the latest reasoning block |
| `Ctrl+O` | expand or collapse the latest tool output |
| `Ctrl+L` | clear the screen (the session and its context are kept) |
| Mouse wheel | scroll the transcript |
| `PgUp` / `PgDn` | scroll half a page |
| `Shift+↑` / `Shift+↓` | scroll one line |
| `Ctrl+Home` / `Ctrl+End` | jump to the top or bottom |

Scrolling also works while an approval or picker is open. Because the app uses
the mouse wheel, hold `Shift` while dragging to select text to copy (`Option`
in iTerm2, `Fn` in macOS Terminal).

### Approvals

When an action needs your OK (see [section 14](#14-safety-and-approvals)), a
prompt appears inline:

| Key | Meaning |
|---|---|
| `y` | allow this once |
| `a` | allow this tool for the rest of the session |
| `n` or `Esc` | deny (the model is told, and tries something else) |

### Pickers and key entry

`/connect`, `/model` and missing API keys open a box above the input:

| Key | Action |
|---|---|
| typing | filter the list (or type the key; it shows as `•••`) |
| `↑` / `↓`, `Tab` | move the selection |
| `Enter` | choose (in a list, a name that isn't listed is used as typed) |
| `Backspace` / `Ctrl+U` | delete a character / clear |
| `Esc` or `Ctrl+C` | cancel |

## 5. Talking to the agent

### Goals and follow-ups

Your first message in a session is its goal. Later messages continue the same
conversation, so the model remembers what it has already read and done. Use
`/new` to start fresh.

If you type while the model is working, your message **steers** the current
run: it is handed to the model at its next step. You don't need to stop it to
correct course: "actually, use the v2 API" works mid-run.

### Several goals in a row: `/queue`

To line up work instead of steering, queue it. Each queued goal starts when
the run before it finishes, in the same session (so later goals can build on
earlier ones):

```
/queue add input validation to the signup handler
/queue then write tests for it and run them
/queue                 # list what is waiting
/queue drop 2          # remove one
/queue clear           # remove all
```

If a run fails or you stop it, the queue **pauses** so nothing runs unattended
after a problem; `/queue run` resumes it. `/goal` shows the current goal, its
plan and the queue; `/plan` shows just the checklist. The status bar shows
`queue N` while goals are waiting.

### Delegating research: sub-agents

For broad questions ("where is auth handled and how?", "list every caller of
`Parse`"), the agent can call the `task` tool. It starts a read-only
**sub-agent** with a fresh context that searches and reads on its own and
returns only its final answer. The main conversation pays for a short summary
instead of every file read along the way, which keeps long sessions small.
Several `task` calls in one step run in parallel. Sub-agents can't edit files
or run commands, and their token use is added to the session's `/cost`.

### Attaching files with `@`

Type `@` and a path to attach a file's contents, or a directory listing, to your
message. `Tab` completes paths.

```
@internal/parse/parser.go why does this reject trailing commas?
compare @go.mod with @old/go.mod
```

Attachments are capped at 64 KB each. For larger files, the model reads the
parts it needs with its own tools.

### Running a shell command with `!`

A line starting with `!` runs as a shell command in the workspace. Its output
is shown, and it is added to the context the model sees with your next message.

```
!go test ./internal/parse/...
the test above fails — fix it
```

### Sending a message that starts with `/`

Start the message with `//`. The first slash is removed and the rest is sent as
ordinary text.

## 6. Slash commands

Commands marked **idle** can't be used while a run is in progress. Stop the
run first with `Esc`.

### Connection and models

| Command | What it does |
|---|---|
| `/connect` | Open the provider picker: type to filter, `↑`/`↓` to choose, `Enter` to connect, `Esc` to cancel. Each entry shows where its key would come from. Typing a name that isn't listed (any models.dev id, or `provider/model`) connects to it. After connecting, a model picker opens if the provider serves several models. Aliases: `/provider`, `/login`. **idle** |
| `/connect <provider>[/<model>]` | Connect to a provider directly, optionally choosing a model. If no key is found, you're asked for one (see [section 8](#8-api-keys-and-the-vault)). **idle** |
| `/providers` | List all built-in and configured providers, with their endpoints and whether each key resolves (and from where). |
| `/model` | Open the model picker for the current provider (headless: show the model). **idle** |
| `/model <id>` | Switch model on the current provider. **idle** |
| `/model <provider>/<id>` | Switch provider and model together. **idle** |
| `/models [tools] [name] [filter]` | List the models the provider serves, those with tool support first, then cheapest. `tools` hides models without tool support, `name` sorts alphabetically, and any other text filters by substring; combine them, as in `/models tools qwen`. See [Choosing a model](#choosing-a-model). |
| `/models refresh` | Re-download the models.dev catalog (context sizes and prices). |
| `/toolmode [native\|text]` | Show or set how tools are offered to the model; see [section 16](#16-working-with-small-local-models). **idle** |
| `/auth [provider]` | Check whether a provider's key resolves, and from where. The key itself is never shown. |
| `/auth set [provider]` | Enter a key (masked) and save it. It is checked against the provider first; a rejected key isn't saved. |
| `/auth remove [provider]` | Delete a saved key. Alias: `/logout [provider]`. |

### Behaviour

| Command | What it does |
|---|---|
| `/mode [autonomous\|supervised]` | Show or set the approval mode; see [section 14](#14-safety-and-approvals). **idle** |
| `/thinking` | Show or hide the model's reasoning in the transcript. |
| `/team [+role \| -role]... <goal>` | Separate agents code, test, review and document a goal; see [section 22](#22-agent-roles-team-and-review). **idle** |
| `/review [files or question]` | Read-only review of your uncommitted changes by an agent with a fresh context. **idle** |
| `/roles [name [on \| off \| provider/model \| default]]` | List agent roles, set the model one uses, or put it in or out of the usual team (remembered). **idle** |
| `/context [full\|chat\|goal\|none] [message]` | Show what fills the context, or send less of it; see [section 10](#sending-less-context). **idle** |
| `/optimize [on\|off]` | Toggle the prompt optimizer; see [section 10](#token-savings). |
| `/workspace [path]` | Show or change the workspace root. Alias: `/cd`. **idle** |
| `/config` | Show the effective configuration and where it was loaded from. |

### Sessions

| Command | What it does |
|---|---|
| `/new` | Start a fresh session. **idle** |
| `/clear` | Clear the screen and start a fresh session. **idle** |
| `/sessions` | List recent sessions. Alias: `/history`. |
| `/resume <id>` | Continue an earlier session; a unique prefix of the id is enough. **idle** |
| `/continue` | Continue the most recent session. **idle** |
| `/retry` | Run your last message again, for example after an error or with another model. **idle** |
| `/queue [goal \| run \| clear \| drop <n>]` | Queue goals to run one after another; with no argument, list the queue. Alias: `/next`. |
| `/goal` | Show the current goal, its plan, and the queue. |
| `/plan` | Show the agent's checklist. Alias: `/todo`. |
| `/undo` | Revert every file the agent changed in response to your last message. **idle** |
| `/compact` | Summarize older history to free up context. Alias: `/summarize`. **idle** |
| `/export [file]` | Save the transcript as markdown (default: `sutracoder-<id>.md` in the workspace). |

### Project and information

| Command | What it does |
|---|---|
| `/init` | Have the model study the repository and write an `AGENTS.md` for it. **idle** |
| `/instructions` | List the instruction files loaded into the system prompt. |
| `/diff [path]` | Show `git diff` for the workspace, or for one path. |
| `/cost` | Show tokens used (input, output, cache hit rate), tokens saved, and estimated spend. Aliases: `/usage`, `/tokens`. |
| `/status` | Show provider, model, context use, cost and session. |
| `/commands` | Reload and list custom commands. |
| `/skills` | List the skills the agent can load ([section 20](#20-skills)). |
| `/skill <name> [request]` | Send a request with that skill's instructions attached. **idle** |
| `/help` | Show all commands and keys. Aliases: `/h`, `/?`. |
| `/stop` | Stop the current run. |
| `/quit` | Exit. Aliases: `/exit`, `/q`. |

## 7. Providers and models

### Built-in providers

These are the presets of the stock brand (`brand/providers.yaml`). A
rebranded build may ship a different list and default ([section 21](#21-white-labelling)).

| Name | Endpoint | Key variable | Notes |
|---|---|---|---|
| `llamacpp` | `http://127.0.0.1:8080/v1` | `LLAMACPP_API_KEY` (optional) | **Default.** In router mode, uses whichever model is loaded. |
| `ollama` | `http://127.0.0.1:11434/v1` | none | Follows `$OLLAMA_HOST`. |
| `deepinfra` | `https://api.deepinfra.com/v1/openai` | `DEEPINFRA_API_KEY` | Default model: Qwen3-Coder-480B Turbo. |
| `opencode-go` | `https://opencode.ai/inference/go/openai/v1` | `OPENCODE_API_KEY` | Default model: `kimi-k3.1-pro`. |
| `opencode` | `https://opencode.ai/inference/openai/v1` | `OPENCODE_API_KEY` | OpenCode Zen, pay-as-you-go. |
| `openrouter` | `https://openrouter.ai/api/v1` | `OPENROUTER_API_KEY` | |
| `anthropic` | `https://api.anthropic.com` | `ANTHROPIC_API_KEY` | Native Messages API, with prompt caching. |
| `openai` | `https://api.openai.com/v1` | `OPENAI_API_KEY` | |
| `groq`, `together`, `fireworks`, `deepseek`, `mistral`, `gemini`, `xai`, `cerebras`, `ollama-cloud` | their OpenAI-compatible endpoints | `<NAME>_API_KEY` | `gemini` also accepts `GOOGLE_API_KEY`. |

Any other provider id in the models.dev catalog works by name too, for example
`/connect moonshotai`. So does any `[providers.<name>]` table you add to your
config ([section 9](#9-configuration)).

### How a model is chosen

When you connect without naming a model, sutracoder picks one in this order:

1. the model from the provider's config table, if set
2. the provider's built-in default (if that model is no longer served,
   sutracoder picks a served chat model instead and tells you)
3. for local servers, the model they serve: on llama.cpp in router mode, the one
   currently loaded

Your last provider and model are remembered, and restored the next time you
start sutracoder.

### Choosing a model

`/models` and the `/model` picker list models with native tool support first,
then unknown ones (`tools ?`), then those without (`no tools`). Within each
group the cheapest come first and models without a listed price last. "Cheapest"
counts the input price three times and the output price once, because an agent
mostly re-sends context.

Tool support and prices come from the models.dev catalog, so run
`/models refresh` if they look old. A `~` means the catalog has no entry for the
model under this provider, and the details come from another provider's entry for
the same model: its price and tool support may differ. If a provider refuses
tools for a model, sutracoder lists it as `no tools` until you quit.

### Context and output limits

sutracoder needs each model's context window. It uses this to decide when to
compact the history, and to show the context percentage. It gets the window
from:

1. the **models.dev catalog**: opencode's cache at
   `~/.cache/opencode/models.json`, or its own copy at
   `~/.cache/sutracoder/models.json`. Run `/models refresh` to download or
   update it. The catalog also supplies prices.
2. the **server itself**: for llama.cpp, the `--ctx-size` reported in router mode,
   or `n_ctx` from `/props`
3. your **config**: `context_limit` and `max_output_tokens`, set globally or per
   provider, override both of the above

The output cap is limited to 32k tokens, and to a quarter of the context window
for small local contexts.

### Cost

`/cost` and the status bar estimate spend from the catalog's prices. Prompt-cache
reads and writes are priced separately where the provider reports them. Models
without a catalog price, such as local ones, show as unpriced.

## 8. API keys and the vault

Keys are never stored in sutracoder's config, and never printed or logged.
For each provider, sutracoder looks for the key in this order:

1. **Environment variables:** the provider's key variables, in the order listed
   in [section 7](#7-providers-and-models).
2. **A key you saved** at the `/connect` prompt or with `/auth set`. Local
   providers (llamacpp, ollama) stop here.
3. **An [edgevault](https://github.com/claritypath-us/edgevault) vault**, if you
   run one. It is optional: a small key server that several apps can share (v2 API, `Authorization: Bearer $VAULT_TOKEN`).
   Each context in `vault_contexts` is tried in order; the default is
   `["sutracoder", "default"]`.
   - The vault key is named `KEY_<PROVIDER>`, the provider's name in upper
     case with `-` and `.` turned into `_`: `KEY_OPENAI`, `KEY_OPENCODE_GO`.
     Some presets name theirs explicitly (deepinfra uses `KEY_DEEP_INFRA`);
     `/providers` shows the name to use. The provider's environment variable
     names are also tried as vault keys, for older entries.
   - sutracoder lists each context once (`GET /v1/secrets/<context>`, names
     only) and fetches a value (`GET /v1/secrets/<context>/<KEY>`) only for a
     key that is actually there. `/providers` and the `/connect` picker use the
     listings alone, so they never pull secret values.
   - `VAULT_URL` and `VAULT_TOKEN` come from the environment, or else from
     `~/.config/sutracoder/vault.env` (`NAME=value` lines; keep it readable only
     by you, or make it a link to a file you already have).
   - `SUTRACODER_VAULT_TOKEN`, from the same places, is sutracoder's own token
     and wins over `VAULT_TOKEN`. Create it in the vault's folder with
     `edgevault token add sutracoder --contexts sutracoder,default`, so
     sutracoder can read only those contexts.
   - Lookups are cached for the life of the process.
   - If the vault is unreachable, or rejects `VAULT_TOKEN` (HTTP 401),
     sutracoder says so once and stops asking it, so it never hangs. A
     context your token isn't allowed to read (HTTP 403) is skipped.

### Entering a key at the prompt

If no key is found when you connect (with `/connect`, or with your first
message), sutracoder asks for it in a masked input. The key is tried against
the provider's model list first; if the provider rejects it, nothing is saved.
An accepted key is saved to `~/.local/share/sutracoder/credentials.json`, which
only you can read (mode 0600). It is never written to `config.toml`, never
logged, and never shown again. An environment variable for the same provider
still wins over a saved key. To replace a key, run `/auth set`; to delete it,
run `/auth remove` (or `/logout`).

The vault is read-only, so a typed key can't be saved there. For keys shared
across machines and apps, keep using the vault.

**To add a key to the vault for sutracoder:** put it in the `sutracoder` context, or in
`default` if other apps share it, under its `KEY_<PROVIDER>` name, and deploy the
vault as its own documentation describes. Then run `/providers` in sutracoder. It
should show `key: vault sutracoder/KEY_DEEP_INFRA` (or similar).

To search other contexts too, list them in `vault_contexts`, in order, for
example `vault_contexts = ["sutracoder", "shared", "default"]`.

### Secret references in config

Where the config takes a secret (`api_key`, or a header value), write a
reference rather than the secret itself:

| Reference | Meaning |
|---|---|
| `env:NAME` or `$NAME` | read environment variable `NAME` |
| `vault:context/KEY` | read `KEY` from that vault context |
| `vault:KEY` | read `KEY`, trying each context in `vault_contexts` |

For example, if your Google key is stored in the vault as `default/google`:

```toml
[providers.gemini]
api_key = "vault:default/google"
```

## 9. Configuration

The config file is `~/.config/sutracoder/config.toml`. Use `--config <path>` to
point at another file. Settings are applied in this order, later winning:

**built-in defaults → config file → `SUTRACODER_*` environment variables →
command-line flags**

A missing config file is fine. A complete, commented example is in
[`config.example.toml`](../config.example.toml).

### Top-level settings

| Key | Default | Meaning |
|---|---|---|
| `provider` | `"llamacpp"` | provider to start with |
| `model` | `""` | model to start with (empty: choose as described in [section 7](#how-a-model-is-chosen)) |
| `base_url` | `""` | override the starting provider's endpoint |
| `mode` | `"autonomous"` | `autonomous` or `supervised` |
| `max_turns` | `100` | maximum model turns per message |
| `max_tokens_budget` | `0` | maximum tokens per message (0 = unlimited) |
| `max_tool_output_bytes` | `30720` | cap on each tool result (head and tail kept) |
| `shell_timeout_sec` | `120` | default timeout for shell commands (the model may ask for up to 1800) |
| `context_limit` | `0` | force a context window (0 = automatic) |
| `max_output_tokens` | `0` | force an output cap (0 = automatic) |
| `temperature` | `0` | sampling temperature (0 = the provider's default) |
| `workspace` | `"."` | workspace root |
| `data_dir` | `~/.local/share/sutracoder` | where the database, logs and history live |
| `shell` | `bash` if found, else `sh` (looked up on first use) | shell used for commands |
| `vault_contexts` | `["sutracoder", "default"]` | vault contexts to search for keys |
| `instructions` | `[]` | extra instruction files appended to the system prompt |
| `show_thinking` | `true` | show model reasoning in the transcript |
| `context_scope` | `"full"` | how much earlier conversation each message sends: `full`, `chat`, `goal` or `none` (`/context`) |
| `optimize_prompts` | `false` | rewrite long prompts into fewer tokens before sending (`/optimize`) |
| `optimize_model` | `"local"` | what rewrites them: `"local"`, `"session"` or a `"provider/model"` |
| `[team]` `roles` | `["coder", "tester", "reviewer", "documenter"]` | who `/team` runs ([section 22](#22-agent-roles-team-and-review)) |
| `[team]` `max_rounds`, `max_cost_usd`, `max_tokens` | `3`, `2.0`, `4000000` | limits of one `/team` or `/review` run ([section 22](#22-agent-roles-team-and-review)); `0` = no limit on cost or tokens |
| `[roles.<name>]` `model`, `max_turns` | | overrides for an agent role |

### Provider tables

`[providers.<name>]` either adjusts a built-in provider or defines a new one:

| Key | Meaning |
|---|---|
| `kind` | `"openai"` (default) or `"anthropic"`: the protocol the endpoint speaks |
| `base_url` | API root, e.g. `http://192.168.1.50:11434/v1` |
| `api_key` | a secret reference ([section 8](#8-api-keys-and-the-vault)) |
| `api_key_env` | an extra environment variable to check first |
| `vault_key` | the vault key name, when it isn't `KEY_<NAME>` |
| `model` | the default model for this provider |
| `models` | a model list to offer when the endpoint can't list its own |
| `headers` | extra request headers; values may be secret references |
| `local` | `true` makes the key optional and probes the endpoint before connecting |
| `context_limit`, `max_output_tokens` | limits for this provider |
| `tool_mode` | `"native"` or `"text"` ([section 16](#16-working-with-small-local-models)) |
| `reasoning_field` | the field this endpoint uses to return reasoning, if not standard |
| `no_stream_usage` | `true` for servers that reject `stream_options` |
| `flavor` | `"llamacpp"` or `"ollama"`: server-specific probing for a custom endpoint (loaded model, context size, template tool support) |

Examples:

```toml
# Ollama on another machine
[providers.ollama]
base_url = "http://192.168.1.50:11434/v1"

# A pinned DeepInfra model
[providers.deepinfra]
model = "Qwen/Qwen3-Coder-480B-A35B-Instruct-Turbo"

# A private OpenAI-compatible endpoint with secret headers
[providers.mymodal]
base_url = "https://example--serve.modal.run/v1"
model    = "my-model"
headers  = { "Modal-Key" = "vault:mymodal/MODAL_KEY", "Modal-Secret" = "vault:mymodal/MODAL_SECRET" }
context_limit = 32768
```

### Environment variables

`SUTRACODER_PROVIDER`, `SUTRACODER_MODEL`, `SUTRACODER_BASE_URL`,
`SUTRACODER_MODE`, `SUTRACODER_WORKSPACE`, `SUTRACODER_DATA_DIR`,
`SUTRACODER_SHELL`, `SUTRACODER_MAX_TURNS`, `SUTRACODER_MAX_TOKENS_BUDGET`,
`SUTRACODER_MAX_TOOL_OUTPUT_BYTES`, `SUTRACODER_SHELL_TIMEOUT_SEC`,
`SUTRACODER_CONTEXT_LIMIT`, `SUTRACODER_MAX_OUTPUT_TOKENS`,
`SUTRACODER_TEMPERATURE`, `SUTRACODER_OPTIMIZE_PROMPTS`, `SUTRACODER_BRAND_DIR`,
`SUTRACODER_VAULT_TOKEN` ([section 8](#8-api-keys-and-the-vault)).

`SUTRACODER` is the brand's `env_prefix`. In a rebranded build the variables
use its prefix instead, for example `ACME_PROVIDER`.

`OLLAMA_HOST` (for example `192.168.1.50:11434`) points the `ollama` provider at
another machine.

### Command-line flags

| Flag | Meaning |
|---|---|
| `--provider <name>` | provider to use |
| `-m`, `--model <id>` | model id, or `provider/model` to set both |
| `--base-url <url>` | endpoint override for the starting provider |
| `--mode <m>` | `autonomous` or `supervised` |
| `-C`, `--workspace <dir>` | workspace root (default: the current directory) |
| `-c`, `--continue` | continue the most recent session |
| `--resume <id>` | continue a session by id or prefix |
| `--sessions` | list recent sessions and exit |
| `--system-prompt <file>` | replace the built-in system prompt |
| `--config <file>` | use another config file |
| `--brand-dir <dir>` | overlay a white-label brand folder ([section 21](#21-white-labelling)) |
| `-p <prompt>` | headless mode ([section 13](#13-headless-mode-and-scripting)) |
| `--yes` | headless only: approve restricted actions automatically |
| `-q` | headless only: hide tool activity |
| `--version` | print the version and exit |

Any words after the flags become the first message:
`sutracoder fix the flaky test`.

## 10. Sessions, undo and context

### Sessions

Every conversation is saved in a SQLite database: messages, tool calls, results
and token usage. You can resume a session later with the same context:

```sh
sutracoder --sessions        # list sessions
sutracoder -c                # continue the most recent one
sutracoder --resume 3fa2     # continue by id prefix
```

Or, inside the interface, use `/sessions`, `/resume 3fa2` and `/continue`.
Resuming replays the transcript. If the session ended on your message with no
reply (for example after a crash or a network failure), the model picks up from
there.

An interrupted run never leaves a broken session. Tool calls that were cut off
are recorded as interrupted, so the conversation can always continue.

### Undo

Before the agent first changes a file in response to one of your messages,
sutracoder saves the file's original. `/undo` restores every file changed in
response to your last message, and deletes files that were newly created then.
The last 20 messages can be undone, one at a time.

`/undo` covers only changes made with `write_file` and `edit_file`. Files
changed by shell commands aren't covered; for those, use git (`/diff` shows what
changed).

### Context and compaction

Models have a fixed context window. sutracoder tracks how much of it the
conversation uses, measured from the provider's token counts and shown in the
status bar. As the conversation grows, it frees room in two steps, cheapest
first:

1. **Pruning** (at 60% of the window): old tool output, such as file contents
   and command output from many steps ago, is replaced with a one-line note.
   The same goes for the bulky arguments of old `write_file` and `edit_file`
   calls. The newest output (a quarter of the window) is always kept, and the
   status line of every result stays so the model knows what succeeded. No
   model call is needed. If the model needs an old file again, it reads it
   again.
2. **Compaction** (at 80%): if pruning wasn't enough, the model summarizes the
   older history and the summary replaces it. Recent messages are kept as
   they are, and a tool call is never separated from its result.

Run `/compact` to compact yourself, for example before switching to a model
with a smaller context. A resumed session continues from the compacted
conversation, exactly as the model last saw it.

### Token savings

Token use is the main cost of an agent. Besides pruning and compaction,
sutracoder saves tokens like this:

- **Skipped re-reads.** If the model asks for a file range it has already read
  and the file hasn't changed, it gets a one-line note instead of the same
  text again. Any edit, pruning or compaction resets this.
- **Lean tool output.** Shell output loses terminal colour codes and progress
  bar redraws, and runs of identical lines are folded into one with a count.
  `read_file` line numbers carry no padding. `update_plan` returns counts
  rather than echoing the plan back.
- **Cheaper edit retries.** `edit_file` accepts a block that differs from the
  file only in trailing spaces. When a block doesn't match, the error shows the
  file's actual lines at that spot, so the model can fix the edit without
  reading the file again.
- **Prompt caching.** On Anthropic, four cache breakpoints keep the tools,
  system prompt and all earlier turns cached, even after a wide batch of
  parallel tool calls. The prompt prefix only changes when pruning or
  compaction runs, which keeps prefix caches on other providers (llama.cpp,
  OpenAI, DeepSeek) warm as well.
- **Sub-agents.** Research done through `task` costs the main conversation only
  the answer.
- **Prompt optimizer** (off by default). With `/optimize on`, or
  `optimize_prompts = true` in the config, any prompt of 400 or more characters
  is first rewritten into a shorter version with the same meaning. By default a
  **local model** does this (llama.cpp first, then Ollama), so you don't pay
  twice; if none is running, your message is sent as typed. `optimize_model` in
  the config changes this: `"local"`, `"session"` (the session's own model), or
  a `"provider/model"`. The rewrite is used only if it's at least 10% shorter and
  keeps every `@file` mention, code block, path, number and identifier. The
  transcript shows the token counts before and after. The first use can take a while when the
  local server has to load its model.

`/cost` shows the estimated tokens saved, which the status bar also shows
(`⇣12.3k saved`), along with the cache hit rate.

### Sending less context

A model remembers nothing between calls, so every agent sends the whole
conversation again with each step. One message can take twenty steps. Most of what
is sent is old tool output: files read and commands run for earlier messages.

`/context` shows how big each part is. When a message doesn't need all of it,
choose what to send:

| Scope | Earlier conversation sent |
|---|---|
| `full` | everything (default) |
| `chat` | your messages and the final answers, no tool output |
| `goal` | only the session's first message |
| `none` | nothing |

```
/context none write a .gitignore for a Go project   # this message only
/context chat                                       # every message from now on
/context full                                       # back to everything
```

Nothing is deleted: a later `full` message sees it all, including what the
narrowed messages did. The system prompt, project instructions and tools are
always sent, and the steps of the current message always see each other. To use
a scope in every session, set `context_scope` in the config.

`chat` suits most long sessions. The model may have to read a file again, which
is usually cheaper than sending it with every step. With `goal` and `none`, say
everything the model needs in the message: "fix that" means nothing to it.
Changing what is sent also means the provider's cache misses once, so on a short
conversation the saving can be nothing. For unrelated work, `/new` is simpler.

### Limits per message

Each message you send can use up to `max_turns` model turns (default 100) and
`max_tokens_budget` tokens (default unlimited). If it reaches a limit, the run
stops cleanly. Your session is kept: send "continue" or a new instruction.

If the model makes the same tool call three times in a row, it gets a warning
telling it to change approach.

## 11. Project instructions (AGENTS.md)

sutracoder adds your instruction files to the system prompt, in this order
(later files take precedence):

1. `~/.config/sutracoder/AGENTS.md`: your personal, global instructions
2. for each directory from the git root down to the workspace: its `AGENTS.md`,
   or `CLAUDE.md` if there is no `AGENTS.md`
3. any files listed in the config's `instructions = [...]`

Each file is capped at 24 KB, and the total at 64 KB. `/instructions` shows what
was loaded.

Run `/init` in a new repository to have the model study it and write an
`AGENTS.md` describing how to build, test and work on it.

The system prompt also tells the model the workspace root, the platform and
shell, today's date, whether the workspace is a git repository, and the model's
name.

## 12. Custom slash commands

Any markdown file in a commands folder becomes a slash command. The file's body
is the message that gets sent.

**Folders, project first:**

- in the workspace: `.sutracoder/commands/`, `.opencode/command/` or `.opencode/commands/`, `.claude/commands/`
- for your user: `~/.config/sutracoder/commands/`, `~/.config/opencode/command(s)/`, `~/.claude/commands/`

So the commands you already have for opencode and Claude Code work as they are.

**File format** (`.sutracoder/commands/check.md`):

```markdown
---
description: Review a file for bugs and style issues
---
Review $1 carefully. Look for bugs, missing error handling and unclear names.
Focus especially on: $ARGUMENTS
```

- `$ARGUMENTS` is replaced by everything after the command name; `$1` to `$9` by
  single words.
- The optional `description` is shown in `/help` and in completion.
- A file in a subfolder, such as `git/commit.md`, becomes `/git:commit`.

Use it like any other command, for example `/check internal/parse/parser.go`,
and reload after editing with `/commands`.

Built-in commands win over custom ones of the same name, so a custom command
called `review`, `team` or `roles` needs another name.

## 13. Headless mode and scripting

`-p` runs a single message without the interface, then exits:

```sh
sutracoder -p "summarize what internal/agent does"
sutracoder -p "add a --verbose flag to cmd/tool" --yes
git diff | sutracoder -p - "review this diff for bugs"
sutracoder -c -p "now add tests for it"          # continue the last session
sutracoder -p /providers                          # slash commands work too
sutracoder -p "/models tools"                     # their output goes to stdout
sutracoder -m deepinfra/Qwen/Qwen3-Coder-480B-A35B-Instruct-Turbo -p "explain main.go"
```

- **Output:** the answer streams to **stdout**, so you can pipe it. Tool activity
  (`→ read_file {...}`, failures, warnings) goes to **stderr**, ending with a
  token summary (`tokens: in 12.3k (80% cached) · out 1.1k · saved ~4.0k`);
  `-q` hides all of it.
- **Keys:** headless mode never prompts. A missing key fails the run; set the
  provider's env var, save the key once in the TUI (`/auth set`), or use the
  vault.
- **Input:** `-p -` reads the message from stdin. Words after the flags are added
  to it.
- **Approvals:** nobody is there to answer them, so restricted actions are
  **denied** unless you pass `--yes`. Only use `--yes` on workspaces you can
  restore.
- **Exit code:** non-zero when the run fails (connection, key or provider error).
  Reaching a turn or token limit is not a failure.

## 14. Safety and approvals

**Workspace confinement.** File tools only work inside the workspace. A path is
rejected if it escapes through `..`, `~`, an absolute path or a symlink.

**Modes:**

| Mode | What asks for approval |
|---|---|
| `autonomous` (default) | only dangerous shell commands |
| `supervised` | every `execute_shell`, `write_file` and `edit_file`, plus dangerous commands |

**Dangerous commands** always ask, in either mode. They include:
- `sudo`
- `rm -rf` and other recursive or forced removal, and `rm` of `/`, `~` or `$HOME`
- `mkfs`, `dd … of=/dev/…`, writing to raw disks
- `git push --force`, `git reset --hard`, `git clean -f`
- `shutdown`, `reboot`
- `chmod 777 /…`
- `curl … | sh` and similar
- fork bombs

Answering `a` (allow for the session) applies to a whole tool in supervised
mode. A dangerous command must still be approved every time.

**Shell commands:**
- run in the workspace, in their own process group, so stopping a run or a
  timeout kills child processes too
- have pagers and interactive prompts turned off
- keep the start and end of very long output

**Stopping:** `Esc` stops at once. A running command is killed, and its partial
output is kept and marked as interrupted.

## 15. The agent's tools

These are what the model can do. You don't call them yourself, but knowing them
helps you write good goals.

| Tool | Parameters | What it does |
|---|---|---|
| `update_plan` | `items: [{text, status}]` | Maintains the plan checklist (`pending`, `in_progress`, `done`, `failed`). |
| `ls_recursive` | `path?`, `depth?` (4) | Directory tree, skipping `.git`, `node_modules` and similar. |
| `glob` | `pattern`, `path?` | Finds files by name; supports `**` and `{a,b}`; newest first, up to 300. |
| `grep_search` | `query`, `path?`, `glob?`, `ignore_case?` | Regex search, using ripgrep when available; up to 200 matches. |
| `read_file` | `path`, `start_line?`, `end_line?` | Reads up to 2000 lines at a time, with line numbers and paging hints. Refuses binary files. Re-reading an unchanged range returns a short note instead. |
| `write_file` | `path`, `content` | Creates or overwrites a file and shows a diff. Can be undone. |
| `edit_file` | `path`, `search_block`, `replace_block`, `replace_all?` | Exact search and replace; the search text must be unique unless `replace_all` is set. Differences in trailing spaces only are tolerated. On a miss, the error shows the file's actual lines near the match. Can be undone. |
| `execute_shell` | `command`, `timeout_sec?` | Runs a command in the workspace; returns exit code, stdout and stderr. |
| `complete_goal` | `summary` | Marks the goal done, with a summary. |
| `task` | `prompt`, `description?` | Runs a read-only sub-agent on a research question in a fresh context and returns only its answer ([section 5](#delegating-research-sub-agents)). It can make up to 25 model calls (brand `agent.task_max_turns`). |
| `load_skill` | `name`, `file?` | Loads a skill's instructions ([section 20](#20-skills)). |

Read-only tools requested together run in parallel, `task` included. Results always go back to
the model in the order it asked for them.

## 16. Working with small local models

Small models (7–8B) running on llama.cpp or Ollama are less reliable at calling
tools. sutracoder has several aids for them.

**Tool modes.** `native` (the default) sends tools through the API's function-
calling interface. `text` describes the tools in the system prompt and reads
calls back from the model's text, as `<tool_call>{...}</tool_call>` blocks.

- **Automatic text mode on llama.cpp.** If llama.cpp reports that the model's
  chat template can't render tools (`chat_template_caps.supports_tools: false`,
  as with Hermes-3), text mode is turned on for you. The connect line then shows
  `text tool-calls (template has no native tool support)`.
- **Automatic text mode when a provider refuses tools.** Some hosted models
  reject any request that offers tools (`Tool calling is not supported for
  model …`). sutracoder resends the request in text mode, tells you, and keeps
  using text mode for that model until you quit. Other models still start in
  native mode. If you set native mode yourself (`/toolmode native` or
  `tool_mode = "native"`), it isn't changed for you and the error is shown.
- **Switching by hand:** use `/toolmode text`, or set `tool_mode = "text"` in the
  provider's table. Use `/toolmode native` to go back.

**Text-call rescue (any mode).** Small models often write tool calls as text
even when native tools are offered. sutracoder recognizes these forms:
- `<tool_call>` blocks
- a reply that is only JSON call objects, or a JSON array of them
- JSON call objects inside code fences, or on lines of their own
- `tool_name {json}` lines

They become real tool calls only if the name matches a tool that was offered,
so ordinary JSON and code in answers are left alone. Text that looks like the
start of a tool call is held back briefly, so raw JSON doesn't flash on screen.

**Invented results.** If a model writes a fake `<tool_response>` instead of
waiting for the real one, that text is dropped. The model is told to make the
actual call; this happens at most twice per message.

**Practical tips:**
- Prefer coding-tuned models (Qwen2.5-Coder, Qwen3-Coder) over general chat
  models.
- Give specific goals: "fix the subtraction in `add` in calc.go" works better
  than "fix the bugs".
- Keep the context small: a 7B model with an 8k window fills up quickly, so use
  `/compact` or `/new` often.
- On a typical edit task, `qwen2.5-coder:7b` on Ollama succeeded in about 3 of 4
  runs. For larger tasks, use a large hosted model (DeepInfra, OpenCode Go)
  and keep the local models for quick, cheap jobs.

## 17. Files and directories

| Path | Contents |
|---|---|
| `~/.config/sutracoder/config.toml` | your config |
| `~/.config/sutracoder/AGENTS.md` | global instructions |
| `~/.config/sutracoder/vault.env` | optional: `VAULT_URL` and `VAULT_TOKEN` ([section 8](#8-api-keys-and-the-vault)) |
| `~/.config/sutracoder/commands/` | your custom commands |
| `~/.config/sutracoder/roles/`, `.sutracoder/roles/` | your agent roles, global and per project ([section 22](#22-agent-roles-team-and-review)) |
| `~/.config/sutracoder/skills/` | your skills ([section 20](#20-skills)) |
| `~/.config/sutracoder/brand/` | a brand override, picked up automatically ([section 21](#21-white-labelling)) |
| `.sutracoder/commands/`, `.sutracoder/skills/` | project commands and skills |
| `~/.local/share/sutracoder/sutracoder.db` | sessions (SQLite) |
| `~/.local/share/sutracoder/sutracoder.log` | diagnostics log (tool calls, request metadata; never keys) |
| `~/.local/share/sutracoder/interactions/<session>.jsonl` | one JSON record per tool call, for the self-improvement engine |
| `~/.local/share/sutracoder/state.json` | the last provider and model |
| `~/.local/share/sutracoder/history.jsonl` | input history |
| `~/.local/share/sutracoder/credentials.json` | API keys entered at the `/connect` prompt (mode 0600, owner-only) |
| `~/.cache/sutracoder/models.json` | models.dev catalog (when `/models refresh` downloads it) |

`XDG_CONFIG_HOME`, `XDG_DATA_HOME` and `XDG_CACHE_HOME` are respected. Every
`sutracoder` in these paths is the brand name, so a rebranded build uses its
own folders.

## 18. Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `llamacpp unreachable at http://127.0.0.1:8080/v1` | llama.cpp isn't running: start `llama-server`, or `/connect` to another provider. |
| `ollama unreachable at http://127.0.0.1:11434/v1` | Ollama runs on another machine: set `OLLAMA_HOST=192.168.1.50:11434`, or set `base_url` in `[providers.ollama]`. |
| `no API key for deepinfra (not in vault contexts sutracoder, default as KEY_DEEP_INFRA) …` | Add the key to the environment or the vault under that name, or type it at the `/connect` prompt ([section 8](#8-api-keys-and-the-vault)). `/providers` shows where each key resolves from. |
| Every remote provider shows `key missing` | Check `VAULT_URL` and `VAULT_TOKEN`: export them, or check `~/.config/sutracoder/vault.env`. No vault? Set the provider's environment variable, or enter the key with `/connect`. |
| `vault rejected VAULT_TOKEN (HTTP 401)` (or `SUTRACODER_VAULT_TOKEN`) | The named token is wrong, was replaced, or was removed from the vault. Set the current one where you keep it. |
| `vault context not authorized for this token (HTTP 403 …)` | The token wasn't granted that context, or the vault's `VAULT_ALLOWED_CONTEXTS` excludes it. sutracoder skips it and tries the next one. |
| `HTTP 429 … usage limit` / `insufficient_quota` | Your credit or plan is used up. sutracoder doesn't retry this; top up, or switch provider. |
| `HTTP 503 … high demand` followed by retries | The provider is overloaded. sutracoder retries with backoff; if all retries fail, try another model or `/retry` later. |
| `does not serve the default X; using Y` | The provider retired the built-in default model. Pick one with `/models` and `/model`, or set `model` in the provider's table. |
| `… does not support native tool calls; switched to text tool calls` | Not an error: the model has no native tool support, so sutracoder uses text mode ([section 16](#16-working-with-small-local-models)). For heavier work, pick a model with tool support using `/model`. |
| `this model takes no native tools` | You chose native mode explicitly: use `/toolmode text`, or pick another model. |
| The model answers but never uses tools | Its chat template probably drops tools: try `/toolmode text`. |
| The model prints JSON instead of acting | Usually rescued automatically. If not, try `/toolmode text` or a larger model. |
| No context percentage in the status bar, or the window looks wrong | sutracoder doesn't know this model's window: run `/models refresh`, or set `context_limit` in the provider's table. |
| `/undo` says there's nothing to undo | Only `write_file` and `edit_file` changes are tracked. Use git for changes made by shell commands. |
| Anything else | See `~/.local/share/sutracoder/sutracoder.log`. |

## 19. Moving over from opencode

| opencode | sutracoder |
|---|---|
| `opencode` | `sutracoder` |
| `opencode run "…"` | `sutracoder -p "…"` |
| `/models`, `/connect` | `/models`, `/connect`, `/model provider/id` |
| `/sessions`, `/new`, `/undo`, `/compact`, `/init`, `/export` | same names |
| `AGENTS.md` | read the same way (plus `CLAUDE.md` as a fallback) |
| `~/.config/opencode/command/*.md` | read as is, with no copying needed |
| models.dev catalog (`~/.cache/opencode/models.json`) | the same file is reused |
| providers in `opencode.json` | `[providers.<name>]` tables in `config.toml`, with keys as vault references |
| Tab to switch agents (plan/build) | `/mode supervised` (approve every change) or `/mode autonomous` |

Not supported yet: MCP servers, LSP integration and sub-agents that can write.

## 20. Skills

A skill is a folder with a `SKILL.md`: a YAML header with a `name` and a
`description` that says when to use it, then the instructions. Other files in
the folder (scripts, templates, references) are resources the skill can point
to.

```markdown
---
name: release-notes
description: Draft release notes from merged changes. Use when asked for a changelog or release notes.
---
1. Run `git log --oneline <last-tag>..HEAD` and group the changes …
```

Only each skill's name and description are put into the system prompt. When a
request matches, the model calls `load_skill` to read the full instructions,
so unused skills cost one line each. `load_skill` is read-only and never asks
for approval.

**Folders, first match wins:**

- in the workspace: `.sutracoder/skills/`, `.claude/skills/`, `.agents/skills/`
- for your user: `~/.config/sutracoder/skills/`, `~/.claude/skills/`
- built into the build: the brand's bundled skills (the stock build ships `code-review`)

Your existing Claude Code skills therefore work as they are. `/skills` lists
what is available and where each skill came from. `/skill <name> <request>`
attaches a skill to a request explicitly, for example
`/skill code-review internal/app`.

## 21. White-labelling

The product name, splash screen, colors, paths, env prefix, provider presets
and default provider, prompts, defaults, bundled skills and bundled commands
all come from a brand folder (`brand/` in the repo, embedded in the binary).
Overlay your own with `--brand-dir <dir>`, `SUTRACODER_BRAND_DIR`, or by
placing it at `~/.config/sutracoder/brand/`. `/config` shows which brand is
active.

See [WHITE_LABEL.md](WHITE_LABEL.md) for the full reference.

## 22. Agent roles: /team and /review

A **role** is a separate agent with its own instructions, model and
permissions. It starts with a fresh context: it sees the goal and the files, not
your conversation or the other agents' reasoning. Roles only work in `/team` and
`/review`. A normal message always goes to the one main agent, whatever you set
up here.

### `/review`

`/review` gives your uncommitted changes to the **reviewer**, which can read the
workspace but not change it or run commands. Add files or a question to steer
it: `/review is the retry logic in client.go safe?`. It is also told the goal of
the session, if there is one. The findings are attached
to your next message, so you can answer with "fix the first two".

### `/team <goal>`

1. The **coder** makes the change and runs the existing tests.
2. The **tester** gets the goal and the list of changed files, writes and runs
   its own tests, and ends with a pass or fail verdict. A pass without having run
   anything doesn't count.
3. The **reviewer** reads the change and checks it against the goal. It fails the
   work only for something that must be fixed; smaller findings are in the result.
4. On a fail from either, the report goes back to the coder, then the checks
   start again from the tester. After `max_rounds` (3) failed rounds the run stops
   and says so.
5. After both pass, the **documenter** updates the docs.

The roles work one at a time in your workspace, not on a copy. When the run
ends you get the outcome, the changed files and the cost, and the result is
attached to your next message. `/diff` shows the changes. `/undo` reverts what
all the roles edited in one step, but not changes made by shell commands. You
can't steer a team while it works: use `/queue` for a follow-up, or `/stop`.

#### Changing the pipeline

`+role` and `-role` before the goal change one run:

```
/team add CSV export                      # coder → tester → reviewer → documenter
/team -documenter fix the login bug       # leave a role out
/team +security add file uploads          # add a role of your own
/team -coder the CSV export from today    # check and document existing work
/team -- -v prints the version            # a goal that starts with - or +
```

`/roles reviewer off` changes the usual team and is remembered; `/roles reviewer
on` puts it back. The order you type roles in doesn't matter: the coder goes
first, then the checks, then the documenter. Without a coder, a failed check
ends the run, because nobody can fix it. Without a tester or reviewer, the result
says that the work was not checked.

A pass is good evidence, not proof. Read the diff before you ship it.

### Permissions

| Role | Edit files | Run commands |
|---|---|---|
| `coder` | any | yes |
| `tester` | test files only | yes |
| `documenter` | `*.md`, `*.mdx`, `*.rst`, `docs/` | no |
| `reviewer` | none | no |

The file limits are enforced on the edit tools. A shell command can still write
anywhere, so sutracoder compares the workspace before and after each role and
warns you about files a role changed outside its limits. Supervised mode and
the confirmations for dangerous commands apply to roles too.

### Models and limits

Roles use the session's model unless you choose another. A different model for
the tester is worth it, because it won't share the coder's blind spots:

```
/roles                                                   # list roles and models
/roles tester deepinfra/deepseek-ai/DeepSeek-V4-Flash    # remembered
/roles tester default                                    # back to the session's
```

Always write the model as `provider/model`. The same can go in the config, which
wins over a remembered choice the next time you start:

```toml
[roles.tester]
model = "deepinfra/deepseek-ai/DeepSeek-V4-Flash"

[team]
roles = ["coder", "tester", "reviewer", "documenter"]
max_rounds = 3
max_cost_usd = 2.0     # the run stops here; 0 = no limit
max_tokens = 4000000   # also covers models without a known price
```

The run can pass a limit by the one call already in progress. `/cost` includes
what roles spend, priced at each model's own rate.

### Your own roles

Copy a file from `brand/roles/` in the repo to `~/.config/sutracoder/roles/` (or
`.sutracoder/roles/` in a project) and edit it. A file with the same name
replaces the built-in role:

```markdown
---
description: tries to break a change by writing and running tests
model: deepinfra/deepseek-ai/DeepSeek-V4-Flash   # optional
tools: [read, edit, shell]                       # read is always on
stage: check                                     # when /team runs it
write: ["**/*_test.go", "**/testdata/**"]        # optional: only these files
max_turns: 40
---
Instructions for the role…
```

A mistake in a role file is reported and stops the run; the built-in role is not
used in its place.

A file with a new name is a new role. Its `stage` says when `/team` runs it, once
you add it with `+name` or `/roles name on`:

| `stage` | When | Notes |
|---|---|---|
| `code` | first | needs `edit`; one per team |
| `check` | after the coder, tests before reviews | asked for a pass or fail verdict; with `shell` it must run something |
| `finish` | once every check has passed | limit its files with `write`: nobody checks its work |

A role without a `stage` can't join a team.
