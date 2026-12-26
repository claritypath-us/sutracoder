# Sutracoder — Project Rules

## Stack

These rules replace any stack defaults inherited from a parent folder's `AGENTS.md`.

- **Branding (white-label):** everything user-visible is data in `brand/` (embedded via `go:embed`, loaded by `internal/branding`, overlaid by `--brand-dir` / `<PREFIX>_BRAND_DIR` / `<config dir>/brand/`): identity and binary name, env prefix, config/data/project paths, splash wordmark (plain-text boxed block letters in `splash.logo`; the bitmap logos in `brand/logo/` are for GitHub and docs only, never embedded), theme colors, provider presets and default (`brand/providers.yaml`), prompts (`brand/prompts/`), runtime defaults, tool limits, bundled skills, roles and commands. Never hardcode a product name, path, env var name, color or preset in Go: read `branding.Current()`. The stock brand must reproduce `sutracoder` exactly (`internal/branding` tests pin it). The Go module path stays `sutracoder`. Reference: `docs/WHITE_LABEL.md`.
- **Language:** Go 1.26+ (static binary, CGO-free; `modernc.org/sqlite`). Dependency tree requires a 1.26 toolchain.
- **TUI:** Bubble Tea / Lip Gloss / Bubbles.
- **LLM access:** `net/http` behind a `Provider` interface with two wire adapters (OpenAI-compatible, Anthropic Messages). Providers are data, not code: presets live in `brand/providers.yaml` (llamacpp default, ollama, deepinfra, opencode-go, opencode, openrouter, groq, together, fireworks, deepseek, mistral, gemini, xai, cerebras, ollama-cloud, openai, anthropic); anything else resolves via `[providers.<name>]` config tables or the models.dev catalog. Default provider is **`llamacpp`** at `http://127.0.0.1:8080/v1` (router mode; models discovered from `/v1/models`, no key by default). Add a provider by adding a preset, not a new adapter, unless the wire protocol differs. Server-specific behaviour keys off a preset's `flavor` (llamacpp, ollama), never its name.
- **Package management:** Go modules only — no `uv`, no `pyproject.toml`, no `requirements.txt`.
- **APIs:** CLI + library, not FastAPI endpoints. Each tool and provider adapter still carries full doc comments (Go style).
- **Formatting/linting:** `gofmt` + `go vet` + `golangci-lint`.

## Secrets

- API keys come from the provider's env vars first, then a key the user typed at the `/connect` prompt (saved by `internal/credentials` to `<data dir>/credentials.json`, mode 0600, never to `config.toml`; local providers stop here), then the edgevault vault (read-only v2 API, so typed keys cannot go there): the key is named `KEY_<PROVIDER>` (preset `vault_key` overrides; env names tried after as legacy), each context is listed once (`GET $VAULT_URL/v1/secrets/<context>`, `Bearer $VAULT_TOKEN`) and a value fetched only for a listed key; 401 stops all lookups, 403 skips the context. Contexts tried: `sutracoder` then `default` (config `vault_contexts`; always explicit, no implicit fallback). `VAULT_URL`/`VAULT_TOKEN` come from env or the brand's `vault_env_file` (stock `~/.config/sutracoder/vault.env`); the app's own `<PREFIX>_VAULT_TOKEN` wins over `VAULT_TOKEN`. Config `api_key` / header values are references (`env:NAME`, `vault:ctx/KEY`), never literal secrets. Never hardcode, log, or commit keys.

## Scope

- Spec of record: `requirements/initial_prompt.md`. Change the spec before the code diverges from it.
- User docs: `README.md` (overview) and `docs/USER_GUIDE.md` (full guide). Any change to commands, keys, flags, config keys, brand keys, providers or file locations updates the guide (and `docs/WHITE_LABEL.md` for brand keys) in the same change.
- Headless-first: the `AgentLoop` and its golden tests are the source of truth; the TUI (`internal/tui`) and headless `-p` mode are thin consumers of `app` events. Slash commands live in the `internal/app/commands.go` registry so both surfaces share them.
- Skills follow the Agent Skills format (`<name>/SKILL.md` with `name`/`description` frontmatter), live in `internal/skills`, are advertised in the system prompt and loaded on demand by the read-only `load_skill` tool.
- Agent roles (`/team`, `/review`) are data in `brand/roles/*.md`, loaded by `internal/roles` and run by `internal/app/team.go` in the order set by `internal/app/pipeline.go`. Permissions belong in the engine (`tools.NewRoleEngine`), never only in the prompt.
- Startup must stay instant: no network, `$PATH` scans, or catalog parsing at init (see `third_party/clipboard`).

## Docs are for anyone

- The repo is public. Tracked files never name a maintainer's own folders, machines, hosts or accounts: use `~/.config/sutracoder/…`, "the cloned folder" and example addresses.
- Maintainer notes go in `docs/internal/`, which git ignores. (`internal/` is Go code.)
- Releases: push a `vX.Y.Z` tag; CI tests it and publishes the archives named in the user guide's install section. Keep `.goreleaser.yaml` names and that section in step.
