// Package config loads configuration from the brand's defaults, an optional
// TOML file, and <PREFIX>_* environment variables (PREFIX is the brand's
// env_prefix, SUTRACODER by default). Precedence is flags > env > file >
// last-used state > brand defaults (flags are applied by the caller
// afterward; state via ApplyState).
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"

	"sutracoder/internal/branding"
)

// Names of presets in the embedded brand's providers.yaml. Behaviour never
// keys off these names (presets carry a flavor instead); they exist for
// tests and docs. Any other name is valid if it resolves through a preset,
// a [providers.<name>] table, or the models.dev catalog.
const (
	// ProviderLlamaCPP is the embedded default: a local llama.cpp server at
	// http://127.0.0.1:8080/v1 (OpenAI-compatible, no key).
	ProviderLlamaCPP  = "llamacpp"
	ProviderOpenAI    = "openai"
	ProviderAnthropic = "anthropic"
	ProviderOllama    = "ollama"
)

// Agent modes.
const (
	ModeAutonomous = "autonomous"
	ModeSupervised = "supervised"
)

// NormalizeProvider maps a provider alias (providers.yaml aliases) to its
// canonical name.
func NormalizeProvider(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if canon, ok := branding.Current().Providers.Aliases[name]; ok {
		return canon
	}
	return name
}

// ProviderConfig is a [providers.<name>] table. It either overrides a
// built-in preset (e.g. pointing ollama at a LAN host) or defines a new
// OpenAI-compatible or Anthropic endpoint.
type ProviderConfig struct {
	// Kind is the wire protocol: "openai" (default) or "anthropic".
	Kind string `toml:"kind"`
	// BaseURL is the API root (…/v1 for OpenAI-compatible endpoints).
	BaseURL string `toml:"base_url"`
	// APIKeyEnv names the environment variable holding the key.
	APIKeyEnv string `toml:"api_key_env"`
	// VaultKey is the key's name in the vault (default KEY_<NAME>).
	VaultKey string `toml:"vault_key"`
	// APIKey is a secret reference: "env:NAME", "vault:context/KEY", or
	// "vault:KEY" (searched in vault_contexts). Literal keys are accepted
	// but discouraged.
	APIKey string `toml:"api_key"`
	// Model is the provider's default model.
	Model string `toml:"model"`
	// Headers are extra request headers; values accept the same secret
	// references as APIKey (e.g. Modal-Key = "vault:buddhi/MODAL_KEY").
	Headers map[string]string `toml:"headers"`
	// Local marks an endpoint on this machine/LAN: no key required and a
	// reachability probe runs before connecting.
	Local bool `toml:"local"`
	// ContextLimit overrides the context window for this provider's models.
	ContextLimit int `toml:"context_limit"`
	// MaxOutputTokens overrides the completion cap for this provider.
	MaxOutputTokens int `toml:"max_output_tokens"`
	// NoStreamUsage omits stream_options for backends that reject it.
	NoStreamUsage bool `toml:"no_stream_usage"`
	// ReasoningField echoes prior reasoning under this assistant field.
	ReasoningField string `toml:"reasoning_field"`
	// Models is a static model list shown by /models.
	Models []string `toml:"models"`
	// ToolMode is "native" (default: the API's function calling) or "text"
	// (tools described in the prompt, <tool_call> blocks parsed from the
	// reply) for models/templates without native tool support.
	ToolMode string `toml:"tool_mode"`
	// Flavor enables server-specific probing for a custom endpoint:
	// "llamacpp" (loaded model, context size, template tool support) or
	// "ollama". Presets set it in providers.yaml.
	Flavor string `toml:"flavor"`
}

// RoleConfig is a [roles.<name>] table.
type RoleConfig struct {
	// Model is the role's "provider/model" ("" = the role file's choice).
	Model string `toml:"model"`
	// MaxTurns overrides the role's model-call limit when positive.
	MaxTurns int `toml:"max_turns"`
}

// TeamConfig is the [team] table: who /team runs, and the limits of one
// /team or /review run.
type TeamConfig struct {
	// Roles is the usual line-up of /team.
	Roles []string `toml:"roles"`
	// MaxRounds is how many rounds of checks may fail before the run stops.
	MaxRounds int `toml:"max_rounds"`
	// MaxCostUSD stops the run once it has spent this much (0 = no limit).
	MaxCostUSD float64 `toml:"max_cost_usd"`
	// MaxTokens stops the run after this many tokens (0 = no limit). It also
	// covers models without a known price.
	MaxTokens int `toml:"max_tokens"`
}

// Values of OptimizeModel with a special meaning.
const (
	// OptimizeLocal uses a local server and never a paid model.
	OptimizeLocal = "local"
	// OptimizeSession uses the session's own model.
	OptimizeSession = "session"
)

// Context scopes: how much earlier conversation a message is sent with.
const (
	// ContextFull sends everything (after pruning and compaction).
	ContextFull = "full"
	// ContextChat sends your messages and the final answers, no tool output.
	ContextChat = "chat"
	// ContextGoal sends only the session's first message.
	ContextGoal = "goal"
	// ContextNone sends nothing earlier.
	ContextNone = "none"
)

// ContextScopes lists the scopes, most context first.
var ContextScopes = []string{ContextFull, ContextChat, ContextGoal, ContextNone}

// Config is the fully-resolved runtime configuration.
type Config struct {
	// Provider is the selected LLM provider name.
	Provider string `toml:"provider"`
	// Model overrides the provider's default model when non-empty.
	Model string `toml:"model"`
	// BaseURL overrides the selected provider's endpoint when non-empty.
	BaseURL string `toml:"base_url"`
	// Mode is "autonomous" or "supervised".
	Mode string `toml:"mode"`
	// MaxTurns caps provider calls per run (one submitted message).
	MaxTurns int `toml:"max_turns"`
	// MaxTokensBudget caps cumulative tokens per run (0 = unlimited).
	MaxTokensBudget int `toml:"max_tokens_budget"`
	// MaxToolOutputBytes caps every tool's output.
	MaxToolOutputBytes int `toml:"max_tool_output_bytes"`
	// ShellTimeoutSec bounds execute_shell.
	ShellTimeoutSec int `toml:"shell_timeout_sec"`
	// ContextLimit is the model's context window in tokens (0 = auto from
	// the catalog / server, falling back to 32k).
	ContextLimit int `toml:"context_limit"`
	// MaxOutputTokens caps each completion (0 = auto, falling back to 8192).
	MaxOutputTokens int `toml:"max_output_tokens"`
	// Temperature controls sampling (0 = provider default).
	Temperature float64 `toml:"temperature"`
	// Workspace is the default workspace root.
	Workspace string `toml:"workspace"`
	// DataDir holds the SQLite DB, diagnostics log, and interaction logs.
	DataDir string `toml:"data_dir"`
	// Shell is the interpreter for execute_shell and !commands.
	Shell string `toml:"shell"`
	// VaultContexts are the edgevault vault contexts searched, in order, for
	// provider keys. Contexts are explicit; "default" holds shared values.
	VaultContexts []string `toml:"vault_contexts"`
	// Instructions lists extra instruction files appended to the system
	// prompt (project AGENTS.md / CLAUDE.md are discovered automatically).
	Instructions []string `toml:"instructions"`
	// ShowThinking renders streamed chain-of-thought in the transcript.
	ShowThinking bool `toml:"show_thinking"`
	// OptimizePrompts rewrites long user prompts into fewer tokens before
	// they reach the agent (toggle with /optimize).
	OptimizePrompts bool `toml:"optimize_prompts"`
	// OptimizeModel is what rewrites them: "local" (default), "session", or
	// a "provider/model".
	OptimizeModel string `toml:"optimize_model"`
	// ContextScope is how much earlier conversation each message is sent
	// with: full, chat, goal or none (change it with /context).
	ContextScope string `toml:"context_scope"`
	// Roles holds [roles.<name>] overrides.
	Roles map[string]RoleConfig `toml:"roles"`
	// Team sets up /team and limits /team and /review runs.
	Team TeamConfig `toml:"team"`
	// RoleModels are the models chosen with /roles, remembered in the state
	// file. They win over Roles.
	RoleModels map[string]string `toml:"-"`
	// TeamRoles is the line-up chosen with /roles, remembered in the state
	// file (nil = Team.Roles).
	TeamRoles []string `toml:"-"`
	// Providers holds [providers.<name>] overrides and custom endpoints.
	Providers map[string]ProviderConfig `toml:"providers"`
	// ConfigPath is the resolved path of the loaded config file (empty if none).
	ConfigPath string `toml:"-"`
	// providerPinned records that file/env chose the provider explicitly, so
	// the last-used state must not override it.
	providerPinned bool
	// teamRolesPinned does the same for [team] roles.
	teamRolesPinned bool
}

// Defaults returns the brand's default configuration (brand.yaml defaults
// plus the providers.yaml default provider).
func Defaults() Config {
	b := branding.Current()
	d := b.Defaults
	return Config{
		Provider:           NormalizeProvider(b.Providers.Default),
		Mode:               d.Mode,
		MaxTurns:           d.MaxTurns,
		MaxTokensBudget:    d.MaxTokensBudget,
		MaxToolOutputBytes: d.MaxToolOutputBytes,
		ShellTimeoutSec:    d.ShellTimeoutSec,
		ContextLimit:       d.ContextLimit,
		MaxOutputTokens:    d.MaxOutputTokens,
		Temperature:        d.Temperature,
		Workspace:          ".",
		Shell:              d.Shell,
		VaultContexts:      append([]string(nil), b.VaultContexts...),
		Instructions:       append([]string(nil), d.Instructions...),
		ShowThinking:       d.ShowThinking,
		OptimizePrompts:    d.OptimizePrompts,
		OptimizeModel:      OptimizeLocal,
		ContextScope:       ContextFull,
		Team: TeamConfig{
			Roles:     append([]string(nil), b.Agent.TeamRoles...),
			MaxRounds: b.Agent.TeamMaxRounds, MaxCostUSD: b.Agent.TeamMaxCostUSD, MaxTokens: b.Agent.TeamMaxTokens,
		},
	}
}

var (
	autoShellOnce sync.Once
	autoShell     string
)

// ResolveShell returns shell when set, else bash from $PATH (what models
// expect), else sh. The $PATH lookup runs once, on first use, never at
// startup.
func ResolveShell(shell string) string {
	if shell != "" {
		return shell
	}
	autoShellOnce.Do(func() {
		autoShell = "sh"
		if p, err := exec.LookPath("bash"); err == nil {
			autoShell = p
		}
	})
	return autoShell
}

// Load resolves configuration: defaults → TOML file → env. A missing config
// file is not an error. Returns the resolved config and its source path.
func Load(explicitPath string) (Config, error) {
	cfg := Defaults()

	path := explicitPath
	if path == "" {
		if p, err := defaultConfigPath(); err == nil {
			path = p
		}
	}
	if path != "" {
		if data, err := os.ReadFile(path); err == nil {
			md, err := toml.Decode(string(data), &cfg)
			if err != nil {
				return cfg, fmt.Errorf("parse config %s: %w", path, err)
			}
			cfg.ConfigPath = path
			cfg.providerPinned = md.IsDefined("provider")
			cfg.teamRolesPinned = md.IsDefined("team", "roles")
		} else if explicitPath != "" {
			// An explicitly-requested config that is missing is an error.
			return cfg, fmt.Errorf("read config %s: %w", path, err)
		}
	}

	applyEnv(&cfg)
	cfg.Provider = NormalizeProvider(cfg.Provider)
	normalized := make(map[string]ProviderConfig, len(cfg.Providers))
	for name, pc := range cfg.Providers {
		normalized[NormalizeProvider(name)] = pc
	}
	cfg.Providers = normalized

	if cfg.DataDir == "" {
		cfg.DataDir = defaultDataDir()
	}
	if cfg.Workspace == "" {
		cfg.Workspace = "."
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// applyEnv overlays <PREFIX>_* environment variables onto cfg.
func applyEnv(cfg *Config) {
	b := branding.Current()
	set := func(key string, fn func(string)) {
		if v := strings.TrimSpace(os.Getenv(b.Env(key))); v != "" {
			fn(v)
		}
	}
	setInt := func(key string, dst *int) {
		set(key, func(v string) {
			if n, err := strconv.Atoi(v); err == nil {
				*dst = n
			}
		})
	}
	set("PROVIDER", func(v string) { cfg.Provider = v; cfg.providerPinned = true })
	set("MODEL", func(v string) { cfg.Model = v })
	set("BASE_URL", func(v string) { cfg.BaseURL = v })
	set("MODE", func(v string) { cfg.Mode = v })
	set("WORKSPACE", func(v string) { cfg.Workspace = v })
	set("DATA_DIR", func(v string) { cfg.DataDir = v })
	set("SHELL", func(v string) { cfg.Shell = v })
	set("OPTIMIZE_PROMPTS", func(v string) {
		if on, err := strconv.ParseBool(v); err == nil {
			cfg.OptimizePrompts = on
		}
	})
	set("CONTEXT_SCOPE", func(v string) { cfg.ContextScope = v })
	set("OPTIMIZE_MODEL", func(v string) { cfg.OptimizeModel = v })
	setInt("MAX_TURNS", &cfg.MaxTurns)
	setInt("MAX_TOKENS_BUDGET", &cfg.MaxTokensBudget)
	setInt("MAX_TOOL_OUTPUT_BYTES", &cfg.MaxToolOutputBytes)
	setInt("SHELL_TIMEOUT_SEC", &cfg.ShellTimeoutSec)
	setInt("CONTEXT_LIMIT", &cfg.ContextLimit)
	setInt("MAX_OUTPUT_TOKENS", &cfg.MaxOutputTokens)
	set("TEMPERATURE", func(v string) {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			cfg.Temperature = f
		}
	})
}

// Validate checks config invariants. Provider names are resolved lazily at
// connect time (they may come from the catalog), so only syntax is checked.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Provider) == "" {
		return fmt.Errorf("provider must not be empty")
	}
	switch c.Mode {
	case ModeAutonomous, ModeSupervised:
	default:
		return fmt.Errorf("unknown mode %q (want autonomous or supervised)", c.Mode)
	}
	for name, pc := range c.Providers {
		switch pc.Kind {
		case "", "openai", "anthropic":
		default:
			return fmt.Errorf("providers.%s: unknown kind %q (want openai or anthropic)", name, pc.Kind)
		}
		switch pc.Flavor {
		case "", "llamacpp", "ollama":
		default:
			return fmt.Errorf("providers.%s: unknown flavor %q (want llamacpp or ollama)", name, pc.Flavor)
		}
		switch pc.ToolMode {
		case "", "native", "text":
		default:
			return fmt.Errorf("providers.%s: unknown tool_mode %q (want native or text)", name, pc.ToolMode)
		}
	}
	if c.ContextScope != "" && !slices.Contains(ContextScopes, c.ContextScope) {
		return fmt.Errorf("unknown context_scope %q (want full, chat, goal or none)", c.ContextScope)
	}
	if c.MaxTurns <= 0 {
		return fmt.Errorf("max_turns must be positive")
	}
	if c.Team.MaxRounds < 0 || c.Team.MaxCostUSD < 0 || c.Team.MaxTokens < 0 {
		return fmt.Errorf("team limits must not be negative")
	}
	return nil
}

// DBPath returns the SQLite database path within the data dir.
func (c Config) DBPath() string { return filepath.Join(c.DataDir, branding.Current().Paths.DBFile) }

// LogPath returns the diagnostics log path within the data dir.
func (c Config) LogPath() string { return filepath.Join(c.DataDir, branding.Current().Paths.LogFile) }

// InteractionsDir returns the JSONL interaction-log directory.
func (c Config) InteractionsDir() string { return filepath.Join(c.DataDir, "interactions") }

// StatePath returns the last-used provider/model state file.
func (c Config) StatePath() string { return filepath.Join(c.DataDir, "state.json") }

// CredentialsPath returns the 0600 file holding API keys saved from the
// /connect prompt.
func (c Config) CredentialsPath() string {
	name := branding.Current().Paths.CredentialsFile
	if name == "" {
		name = "credentials.json"
	}
	return filepath.Join(c.DataDir, name)
}

// HistoryPath returns the prompt-history file used by the TUI.
func (c Config) HistoryPath() string { return filepath.Join(c.DataDir, "history.jsonl") }

// GlobalDir returns the brand config folder, e.g. ~/.config/sutracoder
// (config file, global AGENTS.md, commands/, skills/, brand/).
func GlobalDir() string { return branding.Current().ConfigHome() }

// DefaultConfigPath returns the user config file path inside GlobalDir.
func DefaultConfigPath() string {
	g := GlobalDir()
	if g == "" {
		return ""
	}
	return filepath.Join(g, branding.Current().Paths.ConfigFile)
}

func defaultConfigPath() (string, error) {
	if p := DefaultConfigPath(); p != "" {
		return p, nil
	}
	return "", fmt.Errorf("no home directory for the config file")
}

func defaultDataDir() string { return branding.Current().DataHome() }

// State is the last-used provider/model, remembered across launches the way
// opencode remembers the recent model.
type State struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// RoleModels maps a role to the model chosen with /roles.
	RoleModels map[string]string `json:"role_models,omitempty"`
	// TeamRoles is the /team line-up chosen with /roles.
	TeamRoles []string `json:"team_roles,omitempty"`
}

// ApplyState overlays the remembered provider/model unless config file or
// environment pinned the provider explicitly, and the remembered role models
// and team line-up except where the config file sets them.
func (c *Config) ApplyState() {
	b, err := os.ReadFile(c.StatePath())
	if err != nil {
		return
	}
	var s State
	if json.Unmarshal(b, &s) != nil {
		return
	}
	for role, model := range s.RoleModels {
		if c.Roles[role].Model != "" {
			continue
		}
		if c.RoleModels == nil {
			c.RoleModels = map[string]string{}
		}
		c.RoleModels[role] = model
	}
	if !c.teamRolesPinned && len(s.TeamRoles) > 0 {
		c.TeamRoles = s.TeamRoles
	}
	if c.providerPinned || s.Provider == "" {
		return
	}
	// Provider and model are remembered as a pair; mixing a remembered
	// provider with a model meant for another would not resolve.
	c.Provider = NormalizeProvider(s.Provider)
	c.Model = s.Model
}

// SaveState persists the current provider/model (best-effort).
func (c Config) SaveState() error {
	if err := os.MkdirAll(c.DataDir, 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(State{Provider: c.Provider, Model: c.Model, RoleModels: c.RoleModels, TeamRoles: c.TeamRoles})
	if err != nil {
		return err
	}
	tmp := c.StatePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.StatePath())
}
