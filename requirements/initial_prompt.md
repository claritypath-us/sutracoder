# Project Specification: Sutracoder (Go Edition)
**Goal:** Build a high-performance, agentic CLI coding harness in Go. The tool operates in an iterative "Plan-Act-Observe-Correct" loop, allowing an LLM to explore a codebase, edit files, and execute shell commands to achieve a user-defined goal — under hard resource bounds and explicit safety rules.

**Branding:** The product, binary, module, and config namespace are all `sutracoder`. The splash wordmark is plain text; bitmap logos (`brand/logo/`) are used only on GitHub and in the docs, never embedded in the binary. User documentation lives in `docs/USER_GUIDE.md`.

## 1. Technical Stack (Strict Requirements)
- **Language:** Go 1.26+ (latest stable; for performance and static binary compilation). Note: the Charm/modernc dependency tree currently requires a 1.26 toolchain, so the effective minimum is 1.26 even though 1.24 was the original target.
- **TUI Framework:** `Bubble Tea` (by Charm.sh) for the main loop, `Lip Gloss` for styling, and `Bubbles` for UI components.
- **LLM Integration:** Standard `net/http` behind a `Provider` interface with two wire adapters — **OpenAI-compatible** (chat completions, SSE) and **Anthropic Messages** (SSE, prompt caching). Providers are *data*: a preset registry (`internal/provider/registry.go`) plus `[providers.<name>]` config tables plus the models.dev catalog. Built-in presets:
  - **Local:** `llamacpp` (**default**, `http://127.0.0.1:8080/v1`, router mode — the loaded model and its `--ctx-size` are discovered from `/v1/models`; optional `LLAMACPP_API_KEY`), `ollama` (honours `$OLLAMA_HOST`). Local providers are probed before connecting.
  - **PAYG / subscription APIs:** `deepinfra`, `opencode-go`, `opencode` (Zen), `openrouter`, `groq`, `together`, `fireworks`, `deepseek`, `mistral`, `gemini`, `xai`, `cerebras`, `ollama-cloud`, `openai`, `anthropic`.
  - Any OpenAI-compatible endpoint is added by config (base URL, key ref, extra headers, limits, `tool_mode`), never by code.
  - **Model metadata:** context window, max output, pricing and reasoning-echo field come from the models.dev catalog (`~/.cache/opencode/models.json` or `~/.cache/sutracoder/models.json`; `/models refresh` downloads it), then the server's reported context, then config overrides.
  - **Text tool mode:** auto-selected for llama.cpp when `/props` reports `chat_template_caps.supports_tools: false` (overridable via `tool_mode` / `/toolmode`), and for any provider when the server refuses a request because the model does not support tools (the request is resent as text, the user is told, the model is remembered for the process; an explicit native choice is never overridden); for models/templates without native function calling, tools are described in the system prompt and Hermes-style `<tool_call>{json}</tool_call>` blocks are parsed back; text-encoded calls in any mode are rescued — Hermes blocks, replies that are only JSON call objects, fenced or line-level `{json}` / `name {json}` calls — accepting only names of offered tools; JSON-looking reply prefixes are held from the stream until classified. Invented `<tool_response>` text from the model is cut and answered with a bounded correction (2 per run). Inline `<think>` reasoning is split from content.
  - No heavy frameworks. Adapters normalize wire formats into one internal `ToolCall` / `Message` model.
- **Persistence:** `modernc.org/sqlite` (a CGO-free SQLite port) to ensure the binary is statically linked and portable.
- **File I/O:** Standard `os` and `io` packages; `bufio` for efficient reads.
- **Dependencies:** Every third-party module must justify its footprint; prefer the standard library.

## 2. Core Architecture: The Agentic Loop
An **iterative event loop** (not recursive — no unbounded stack growth). Per turn:
1. **Plan:** The LLM maintains a structured task list (Checklist) via the `update_plan` tool. The checklist is state held by the harness, rendered live in the TUI.
2. **Act:** The LLM selects a Tool to call via JSON function calling.
3. **Observe:** The harness executes the tool, captures STDOUT/STDERR (truncated per §3A), and records the observation.
4. **Correct:** The observation is fed back to the LLM. On failure, the LLM updates its plan and attempts a different approach.

**Loop bounds (hard limits, configurable):**
- `max_turns` (default 100, per run): turns before the loop halts and control returns to the user.
- `max_tokens_budget` (default 0 = unlimited; cumulative per run): tracked from provider `usage` fields; halt on exceed.
- Limits are per run (one user message), so a long session never deadlocks on an exhausted budget; hitting one is a non-fatal `ErrLimit` and the user can `/continue`.
- **Doom-loop guard:** making the identical tool call three times in a row injects a warning telling the model to change approach.
- On any hard limit, the loop stops cleanly with a status message; it never silently continues.

**Error taxonomy — two distinct classes:**
- `ToolError` (recoverable): command failed, file missing, malformed arguments. Returned to the LLM as an observation so it can self-correct.
- `FatalError` (loop-stopping): provider auth failure, rate-limit exhaustion after retries, malformed tool-call protocol responses, context-overflow that summarization cannot resolve. These stop the loop and surface to the user; they are never fed back as observations.

**Provider resilience:** Exponential backoff with jitter for 408/429/5xx/overloaded responses and transient network errors (bounded retries, honouring `Retry-After`). A stalled stream (no bytes for 5 min) is cancelled and retried. History is sanitized before each request: tool calls without results get synthetic `INTERRUPTED` results and orphan results are dropped, so an interrupted session always resumes. Streaming responses are mandatory — tokens stream incrementally into the TUI Log panel; a non-streaming fallback is not required for v1.

**Cancellation:** Every tool execution runs under a `context.Context`. The user can interrupt mid-turn (Stop command / Ctrl+C): the in-flight tool is cancelled, partial output is kept as an observation marked `[interrupted]`, and the loop returns to the user. Cancellation is checked between turns and inside long-running tool internals (streaming copy loops, etc.).

## 3. Module Specifications

### A. The Tool Engine (The "Hands")
A `Tool` interface (`Name`, `Description`, `JSONSchema`, `Execute(ctx, args) -> (result, error)`). The LLM has access to:

- **`update_plan(items: [{text, status}])`** — Replaces the agent's checklist. `status ∈ {pending, in_progress, done, failed}`. This is the sole data source for the Plan panel.
- **`ls_recursive(path)`** — Tree view of the directory structure. Skips `node_modules`, `.git`, and other well-known vendor/cache dirs by default; depth-limited (default 4 levels).
- **`glob(pattern, path?)`** — File-name search with `**` and `{a,b}` support, newest first, capped at 300.
- **`grep_search(query, path?, glob?, ignore_case?)`** — Fast regex search. Binary selection order: `ripgrep` → `grep` → pure-Go fallback (`filepath.WalkDir` + `regexp`). Result count capped.
- **`read_file(path, start_line?, end_line?)`** — Line-ranged reads. Defaults to the first 2000 lines. Output hard-capped (see truncation policy) with a `[lines a-b of N]` footer naming the next `start_line`; binary files are refused; large files are paged by the LLM with subsequent calls.
- **`write_file(path, content)`** — Creates or overwrites a file. Creates parent directories as needed, preserves file mode, returns a diff preview. Used for new files and full rewrites.
- **`edit_file(path, search_block, replace_block)`** — Precise search-replace. **Atomic and race-aware:** read file → assert `search_block` appears exactly once → write via temp file + rename. Optional `replace_all`; CRLF-tolerant. If the block is absent or ambiguous, return a `ToolError` with a near-miss hint; never blind-write. Returns a diff preview.
- **Undo checkpoints:** `write_file`/`edit_file` record each file's original content per user message; `/undo` restores them (last 20 checkpoints).
- **Parallelism:** read-only tools requested in one turn run concurrently (bounded); results keep call order.
- **`execute_shell(command, timeout_sec?)`** — Runs via `os/exec` in the workspace root. See §3D for safety rules.
- **`complete_goal(summary)`** — Special tool called when the objective is verified. Ends the loop; the summary is persisted with the session.
- **`task(prompt, description?)`** — Delegates a focused research question to a read-only sub-agent (fresh context, tools: `ls_recursive`, `glob`, `grep_search`, `read_file`, `load_skill`; no store persistence) bounded by brand `agent.task_max_turns` (default 25; 0 removes the tool). Only the sub-agent's final answer is returned; its usage is billed to the parent session. A sub-agent that answers without any tool call is nudged once to ground its answer in files it reads. Read-only, so parallel.

**Output truncation policy (all tools):** Each tool result is hard-capped (default 30 KB, UTF-8 safe). Over the cap, keep the head and tail with a `[truncated N bytes]` marker so the agent knows more exists and can page/filter.

**Token economy (all tools):** observations carry no redundant bytes. `read_file` line numbers are unpadded; a re-read of an unchanged range already in view returns a one-line note (memory cleared on edit, pruning, compaction and new sessions); `update_plan` returns counts, not the plan; shell output is stripped of ANSI escapes and `\r` progress redraws and folds 3+ identical lines; `edit_file` tolerates trailing-whitespace-only differences when the match is unique and, on a miss, returns the file's actual lines near the match so the model can retry without a re-read.

### B. TUI Dashboard (The "Eyes")
The tool launches straight into an interactive REPL — the opencode/claude-code
development model. No provider connection is required to start; providers
connect lazily on first use or via `/connect`.

Bubble Tea Model-Update-View, opencode/Claude Code style:
- **Transcript:** single scrolling pane rendering streaming assistant markdown, collapsible reasoning (`Ctrl+T`), tool calls with collapsible output (`Ctrl+O`) and coloured diffs, system/command feedback. Rendering is cached per block and wraps with ANSI-aware width.
- **Plan sidebar:** live checklist driven by `update_plan`, shown beside the transcript when the terminal is ≥100 columns wide (inline otherwise).
- **Status bar:** spinner + state (Connecting/Thinking/Streaming/Executing/Compacting/Idle/Stopped), `provider/model`, context use %, estimated cost, mode, session id.
- **Input:** multi-line textarea (`Enter` submits, `Alt+Enter`/`Ctrl+J` newline), persisted history, completion popup for `/commands` and `@paths`. Free text starts a goal (idle) or continues the session; during a run it is queued and injected at the next turn boundary. `!cmd` runs a shell command and adds its output to context; `@path` attaches a file or directory listing; `//` escapes a literal leading slash.
- **Approvals:** inline prompt — `y` once, `a` always for this tool this session, `n` deny.
- **Pickers and key entry:** the controller can ask the UI a question (`EventPrompt`): a filterable picker (provider, model; typed text accepted when unmatched) or a masked text entry (API keys). Headless mode never prompts.
- **Slash commands** (registry in `internal/app/commands.go`, shared with headless mode): `/help`, `/status`, `/connect [prov[/model]]` (`/provider`, `/login`; no argument opens the provider picker, then a model picker), `/providers`, `/model` (no argument: picker), `/models [tools] [name] [filter] | refresh` (native tool support first, then price at 3:1 input:output, unpriced last; `~` marks metadata from another provider's entry; the `/model` picker uses the same order), `/toolmode`, `/mode`, `/auth [set|remove] [prov]`, `/logout`, `/queue`, `/goal`, `/plan`, `/team`, `/review`, `/roles`, `/context`, `/optimize`, `/new`, `/clear`, `/sessions`, `/resume <id>`, `/continue`, `/retry`, `/undo`, `/compact`, `/cost`, `/diff`, `/export`, `/init`, `/instructions`, `/workspace` (`/cd`), `/thinking`, `/config`, `/commands`, `/stop`, `/quit`. State-changing commands are refused during a run. `/connect` is asynchronous and reports via the transcript.
- **Custom commands:** markdown templates from `.sutracoder/commands`, `.opencode/command(s)`, `.claude/commands` and their `~/.config` / `~/.claude` equivalents; `$ARGUMENTS`, `$1`–`$9`; `sub/name.md` → `/sub:name`.
- **Keys:** `Esc`/`Ctrl+S` stop; `Ctrl+C` stop → clear → double-press quit; `Ctrl+D` quit; `Ctrl+L` redraw; mouse wheel/`PgUp`/`PgDn`/`Shift+↑↓`/`Ctrl+Home`/`Ctrl+End` scroll, also while an approval or picker is open.
- Must render correctly at 80×24 minimum.

### C. Context & State Manager
- **Session Store:** SQLite tables for sessions and turns (prompt → assistant message → tool call → observation → usage). Schema versioned with simple migrations.
- **Session Resume:** `sutracoder --resume <id-prefix>` / `--continue` reloads history (replaying the transcript) and continues; a session whose last message is from the user is retried. `sutracoder --sessions` lists recent sessions by last activity. SQLite runs in WAL mode.
- **Context Windowing:** two stages, cheapest first. (1) **Prune** at `agent.prune_ratio` (0.6) of the prompt budget: tool outputs older than the newest `agent.prune_protect_ratio` (0.25) of the window, and the bulky arguments of old `write_file`/`edit_file` calls, are replaced by one-line stubs that keep the status line (`load_skill`, `task`, `update_plan` results exempt); no model call. (2) **Compact** at `agent.compact_ratio` (0.8) (or on `/compact`): the oldest turns are replaced by a provider-generated summary; the split point never separates a tool call from its result. History is rewritten only when a threshold is crossed, so the prompt prefix stays provider-cacheable between rewrites. A compaction is persisted as a marker turn followed by a copy of the kept tail (idx −1), so resume rebuilds exactly the compacted conversation. Token counting uses the provider `usage` field as ground truth, with a local estimator (chars/4 style) for pre-flight checks. Estimated savings (pruning, compaction, skipped re-reads, optimizer) are shown in `/cost` and the status bar.
- **Context scope:** `/context [full|chat|goal|none] [message]` (config `context_scope`, default `full`) sets how much earlier conversation a message is sent with: everything; user messages and final answers; the first user message; nothing. With a message it applies once. It narrows the list only while the run lasts: the full history is restored afterwards and stays in the store, also when the narrowed run was compacted. The steps of the current run are always sent. Without arguments it shows the estimated size of each part.
- **Prompt optimizer (optional):** with `optimize_prompts` / `/optimize on`, user prompts of at least `agent.optimize_min_chars` (400) are first rewritten by a tool-less call (brand `prompts.optimize`) into fewer tokens. `optimize_model` picks the model: `local` (default: the session if local, else the first reachable llama.cpp or Ollama provider; never a paid model, skipped with a notice when none answers), `session`, or `provider/model`. The rewrite is used only when ≥10% shorter, not truncated, and it preserves every `@mention`, fenced code block, path, number and identifier; tokens saved and optimizer cost are tracked. Mentions and `!command` context are attached after optimization, never rewritten.
- **Agent roles:** a role is a markdown file (`roles/<name>.md` in the project, config or brand folder; first wins) whose frontmatter sets `description`, `model` (`provider/model`, empty = session), `tools` (`read` always, `edit`, `shell`), `stage` (`code`, `check`, `finish`; empty = not usable in a team), `write` globs and `max_turns`; the body is its system prompt. Unknown keys and broken files are errors, never a fallback. Each run is a fresh, unpersisted loop on its own engine: `write` globs are enforced on the edit tools (links resolved), approvals and `/undo` go through the session's engine, and a before/after snapshot reports shell changes outside the globs. Model choice: `/roles` (remembered in `state.json`), then `[roles.<name>]`, then the file; config wins over remembered at startup.
- **`/review`:** the read-only `reviewer` gets the uncommitted diff plus the session goal and an optional request; its answer is attached to the next message.
- **`/team [+role | -role]... <goal>`:** default line-up `coder` → `tester` → `reviewer` → `documenter` (brand `agent.team_roles`, then `/roles <name> on|off` remembered in `state.json`; `[team] roles` in the config wins at startup), changed per run by leading `+role`/`-role` (`--` ends them). Order is by stage: at most one `code` role, `check` roles, `finish` roles; strictly one at a time in the workspace. Each check must end with `VERDICT: PASS|FAIL`, and one with `shell` must have run a command; anything else is not a pass. A FAIL goes to the coder and all checks restart; without a coder it ends the run. The reviewer has no shell and gets the uncommitted diff. Line-up mistakes are refused before any model call. Roles never affect normal messages. All models are connected before the first call. Limits per run (`[team]`): `max_rounds` 3, `max_cost_usd` 2, `max_tokens` 4M, checked before every call. A run that does not pass ends in an error (pauses the queue, non-zero headless exit). Usage is billed to the session at each model's own price.
- **Goal queue:** `/queue <goal>` runs goals sequentially in the session, each when the previous run ends; a failed or stopped run pauses the queue (`/queue run` resumes). Typing during a run steers it (injected at the next turn boundary). `/goal` and `/plan` report progress.
- **Project instructions:** `~/.config/sutracoder/AGENTS.md`, then `AGENTS.md` (else `CLAUDE.md`) in each directory from the git root down to the workspace, then config `instructions` files are appended to the system prompt (24 KB per file, 64 KB total), together with an environment section (workspace, platform, shell, date, git presence, model).
- **System Prompt:** Versioned editable template file (`internal/prompt/system.md`), baked in as an embed.FS default but overridable via `--system-prompt` or config. Tuning this file is the primary agent-quality lever; it must not be hardcoded in source.

### D. Safety & Control
- **Execution Modes:**
  - `Autonomous`: tools run automatically, but `execute_shell` commands matching the **denylist** (e.g. `rm -rf`, `git push --force`, `sudo`, `mkfs`, writes outside the workspace root) still require `[Y/n]` confirmation.
  - `Supervised`: every `execute_shell` and `edit_file`/`write_file` call requires `[Y/n]` confirmation.
- **Shell safety:** Per-command timeout (default 120s, max 30 min, killable — the command runs in its own process group so the whole tree dies); non-interactive env (`PAGER=cat` etc.); working directory pinned to the workspace root (path args in all tools resolved and confined there — `..` escapes rejected); output capped per §3A.
- **Graceful Exit:** Ctrl+C → Bubble Tea `tea.Quit` path cancels the root context, waits for in-flight tool teardown (bounded), then closes the SQLite DB.

### E. Interaction Emission (for the downstream self-improvement engine)
Sutracoder is the interaction source for a separate, background **self-improving execution engine** (see `recursive-learn.md`, developed independently). Sutracoder's only obligation is to *emit* its interactions in a machine-readable form that engine can ingest. Learning capabilities (vector memory, heuristic distillation, retrieval) are **out of scope here** — a separate project consumes this data.

- **Structured tool results:** Every tool returns `{status: SUCCESS|FAILURE|INTERRUPTED, stdout, stderr, returncode?, duration_ms, truncated}` — the same feedback shape the downstream engine's `ExecutionSandbox` expects. Shell tools populate `returncode`; read-only tools leave it absent.
- **JSONL sidecar (primary emission surface):** Each completed tool interaction is appended as one JSON object per line to `~/.local/share/sutracoder/interactions/<session_id>.jsonl`. Append-only; an async consumer can `tail -f` / poll it. One record per interaction:
  ```json
  {
    "schema": 1, "session_id": "…", "turn": 7, "ts": "RFC3339",
    "goal": "…", "tool": "edit_file", "args": { … },
    "status": "FAILURE", "stdout": "…", "stderr": "…", "returncode": 1,
    "duration_ms": 12, "truncated": false,
    "tool_error": "search_block not found", "corrected": true,
    "tokens_prompt": 1200, "tokens_completion": 80,
    "session_status": "running|completed|stopped"
  }
  ```
  `corrected` is set on an interaction when a subsequent turn revisits the same task after a failure (the self-correction signal). `args` and `tool_error` are the "generated action" and "precise error trace" the downstream distillation loop needs.
- **SQLite (secondary):** The same structured fields are also stored in the `turns` table so the data survives compaction and is queryable.
- **Schema stability:** The record shape above is a contract; bump `schema` on breaking changes. Emission is fire-and-forget — a failure to write the JSONL log must never interrupt the agent loop (degrade to diagnostics log only).
- **Do not** embed heuristics, embeddings, or retrieval in Sutracoder; that is the consuming engine's job.

## 4. User Stories

**Happy path — "Find the bug in the payment logic and fix it."**
1. **Plan:** `update_plan(["Search for payment", "Read payment.go", "Run tests", "Fix bug"])`.
2. **Act:** `grep_search("Payment")` → finds `internal/pay/processor.go`.
3. **Observe:** `read_file` shows a missing error check on a network call.
4. **Act:** `edit_file` adds the error handling.
5. **Observe:** `execute_shell("go test ./...")` → `FAIL: test_PaymentTimeout`.
6. **Correct:** Agent updates the plan, mocks the server, reruns tests → pass.
7. **Completion:** `complete_goal("Fixed missing error check; added timeout mock; all tests pass")`.

**Fatal path — provider rate limit mid-task.**
1. Agent is 12 turns in; provider returns 429.
2. Harness retries with exponential backoff (3 attempts).
3. Attempts exhausted → `FatalError` → loop halts, state persisted, status bar shows `Stopped: rate limited`.
4. User can `--resume` the session later; no data loss, no runaway retry loop.

## 5. Config, Secrets & Diagnostics
- **Config:** Provider, model, base URL, limits, and mode from a config file (`~/.config/sutracoder/config.toml`) with env-var overrides (`SUTRACODER_*`). Precedence: flags > env > file > defaults. Data lives in `~/.local/share/sutracoder/` (SQLite DB, diagnostics log).
- **Default provider is `llamacpp`** at `http://127.0.0.1:8080/v1` (the local llama.cpp server, no key required). Providers connect **lazily** — the TUI always starts even when no server is up; the first submit (or `/connect`) pings `/health` and reports any failure in the log panel without crashing (no silent fallback to other providers — the user opts in with `/connect openai` or `--provider`).
- **API Keys:** Resolved per provider from its env vars first, then a key saved from the `/connect` prompt (local providers stop here), then the vault. Env names come from the preset (e.g. `LLAMACPP_API_KEY`, `DEEPINFRA_API_KEY`, `OPENCODE_API_KEY`, `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`); the vault key follows the ecosystem's `KEY_<PROVIDER>` convention (upper-cased name, `-`/`.` → `_`; a preset's `vault_key` overrides it, e.g. `KEY_DEEP_INFRA`), with the env names tried after it as legacy vault names. Config `api_key` and header values are references (`env:NAME`, `$NAME`, `vault:context/KEY`, `vault:KEY`), never literals. Never hardcoded, never logged.
- **Prompted keys:** when no key resolves on connect (or first submit) in the TUI, the user is asked for it in a masked input; it is checked against the provider's model list (an auth rejection is not saved) and saved to `<data dir>/<paths.credentials_file>` (default `credentials.json`), written atomically with mode 0600 — never to `config.toml`, never logged or echoed. `/auth set|remove` manage it. The vault is read-only, so typed keys cannot go there.
- **Vault integration:** the central edgevault Cloudflare Worker vault (read-only v2 API, bearer token): `GET /v1/secrets/<context>` lists key names (`{"keys": [...]}`; a missing context lists empty), `GET /v1/secrets/<context>/<KEY>` returns the record (`{"value": ...}`), `GET /health` reports the version. Each context is listed once per process and a value is fetched only for a listed key; availability checks (`/providers`, the picker) use listings only. Status handling: 401 marks the vault down with a token message, 403 (context not granted to this token) skips the context, 404 is a miss; error bodies are `{"detail": ...}`. If listing fails without the vault being down, keys are probed directly. Contexts are explicit and tried in the configured order (`vault_contexts`, default `["sutracoder", "default"]`). `VAULT_URL`/`VAULT_TOKEN` are read from the environment or, as a fallback, `~/.config/sutracoder/vault.env`; the app's own token, `<PREFIX>_VAULT_TOKEN` (`SUTRACODER_VAULT_TOKEN`), wins over the shared `VAULT_TOKEN` in both places. Lookups are lazy (on connect), cached per process, short-timeout, and a vault outage short-circuits further lookups — it degrades to "provider not configured", never to a hang.
- **State:** the last provider/model pair is remembered in `state.json` in the data dir and restored at startup unless a flag, env var or config pins the provider.
- **Diagnostics:** Structured logs (slog) to `~/.local/share/sutracoder/sutracoder.log` (not the TUI log panel) capturing every tool call, raw provider request/response metadata (never keys), and loop decisions — for debugging agent behavior post-hoc.

- **White-label brand:** every user-visible identity element is data, not code — product/display/binary name, env prefix, config/data/project paths, splash wordmark and credit, TUI theme colors, provider presets, aliases and default provider, system/init/compact prompts, runtime defaults, instruction-file names, tool limits, bundled skills and slash commands. They live as YAML + markdown in `brand/`, embedded at build time, and a runtime brand folder (`--brand-dir`, `<PREFIX>_BRAND_DIR`, `<config dir>/brand/`) overlays it key-by-key and file-by-file. The user config remains TOML; brand `defaults` seed it. Brand files never hold secrets.
- **Skills:** Agent Skills (`<name>/SKILL.md`, YAML `name`/`description`) discovered from project, user and brand folders; names and descriptions are listed in the system prompt and the read-only `load_skill` tool returns a skill's instructions or a resource file on demand. `/skills` lists, `/skill <name> [request]` forces one.

## 6. Testing & Distribution (Exit Criteria)
- **Unit tests:** Every tool; truncation, path-confinement, and denylist logic covered explicitly.
- **Golden-loop tests:** The `AgentLoop` runs against a fake `Provider` scripted with canned tool calls; assertions on final state, plan contents, and error-taxonomy handling. This suite must pass headless — the loop is developed and tested before the TUI exists.
- **TUI smoke test:** Layout renders at 80×24; viewport scrolling and interrupt path exercised via Bubble Tea's test helpers.
- **CI:** `go vet`, `gofmt` check, `go test ./...` on every push.
- **Distribution:** `goreleaser` produces static binaries (linux/darwin/windows) — static linking is a stated goal and must be verified (`file` / no dynamic deps).

## 7. Implementation Roadmap (headless-first)
1. **Step 1:** Go module init; `Provider` interface + the OpenAI-compatible adapter (serves `llamacpp`, `openai`, and `ollama` via base-URL override) with streaming; then the `anthropic` adapter.
2. **Step 2:** Tool engine: `Tool` interface, the 8 tools, truncation policy, path confinement, denylist.
3. **Step 3:** `AgentLoop` headless: Plan → Act → Observe cycle, loop bounds, error taxonomy, cancellation. Golden-loop tests land here.
4. **Step 4:** Provider hardening: retry/backoff, usage accounting, `/health` preflight, vault-based key resolution.
5. **Step 5:** SQLite persistence + `--resume` / `--sessions`.
6. **Step 6:** Bubble Tea TUI: panels, streaming render, interrupt wiring, status bar.
7. **Step 7:** Config/secrets wiring, diagnostics file logging, system-prompt template extraction.
8. **Step 8:** CI + goreleaser; polish Lip Gloss styling.

**Headless mode:** `sutracoder -p "<prompt>"` (or `-p -` for stdin) runs one message without the TUI: the answer streams to stdout, tool activity to stderr (`-q` hides it), restricted actions are denied unless `--yes`. Exit code is non-zero on fatal errors. Combines with `--continue`/`--resume`.

**Performance:** startup does no network I/O, catalog parsing, or `$PATH` scans (the clipboard dependency is replaced by a lazy drop-in for this reason); `--version` returns in ~0 ms.

## 8. Out of Scope (v1)
- Multi-agent orchestration beyond the `task` sub-agent and the sequential, stage-ordered `/team` flow (no parallel writers, no agent-to-agent messaging, no model-driven delegation to writing agents).
- Plugin system for custom tools.
- MCP servers and LSP integration (candidates for v2).
- Windows-native shell quirks (target is WSL/Unix; the binary may compile for Windows but shell safety is validated on Unix).
