package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"sutracoder/internal/agent"
	"sutracoder/internal/catalog"
	"sutracoder/internal/config"
	"sutracoder/internal/provider"
	"sutracoder/internal/vault"
)

// catalogData lazily loads the models.dev catalog once (it is ~6 MB, so it is
// parsed only when first needed: connect, /models, /cost).
func (a *App) catalogData() *catalog.Catalog {
	a.catOnce.Do(func() {
		a.cat, a.catErr = catalog.Load(catalog.DefaultPaths()...)
		if a.catErr != nil {
			a.log.Info("catalog unavailable", "err", a.catErr)
		}
	})
	return a.cat
}

// resolveSpec merges built-in preset, catalog entry, and [providers.<name>]
// config into one connectable Spec plus the config table that applied.
func (a *App) resolveSpec(name string) (provider.Spec, config.ProviderConfig, error) {
	name = config.NormalizeProvider(name)
	a.mu.Lock()
	cfg := a.cfg
	startup := a.startupProvider
	a.mu.Unlock()

	spec, known := provider.Preset(name)
	if !known {
		if cp, ok := a.catalogData().Provider(name); ok {
			if !cp.OpenAICompatible() {
				return spec, config.ProviderConfig{}, fmt.Errorf("catalog provider %q has no OpenAI-compatible endpoint; define [providers.%s] with base_url", name, name)
			}
			spec = provider.Spec{Name: name, Kind: provider.KindOpenAI, BaseURL: cp.API, KeyEnv: cp.Env, Description: cp.Name}
			known = true
		}
	}
	pc, hasPC := cfg.Providers[name]
	if !known && !hasPC {
		return spec, pc, fmt.Errorf("unknown provider %q — see /providers, or add [providers.%s] to %s", name, name, configHint(cfg))
	}
	spec.Name = name
	if hasPC {
		if pc.Kind != "" {
			spec.Kind = pc.Kind
		}
		if pc.BaseURL != "" {
			spec.BaseURL = pc.BaseURL
		}
		if pc.APIKeyEnv != "" {
			spec.KeyEnv = append([]string{pc.APIKeyEnv}, spec.KeyEnv...)
		}
		if pc.VaultKey != "" {
			spec.VaultKey = pc.VaultKey
		}
		if pc.Local {
			spec.Local = true
		}
		if pc.Model != "" {
			spec.DefaultModel = pc.Model
		}
		if pc.NoStreamUsage {
			spec.NoStreamUsage = true
		}
		if pc.Flavor != "" {
			spec.Flavor = pc.Flavor
		}
		if len(pc.Headers) > 0 {
			spec.Headers = pc.Headers
		}
	}
	if spec.Kind == "" {
		spec.Kind = provider.KindOpenAI
	}
	if spec.Flavor == provider.FlavorOllama && spec.HostEnv != "" && (!hasPC || pc.BaseURL == "") {
		if h := ollamaHostURL(os.Getenv(spec.HostEnv)); h != "" {
			spec.BaseURL = h
		}
	}
	if cfg.BaseURL != "" && name == startup {
		spec.BaseURL = cfg.BaseURL
	}
	if spec.BaseURL == "" && spec.Kind == provider.KindOpenAI {
		return spec, pc, fmt.Errorf("provider %q has no base_url", name)
	}
	return spec, pc, nil
}

// ollamaHostURL turns $OLLAMA_HOST ("host:port", "http://host:port") into an
// OpenAI-compatible base URL.
func ollamaHostURL(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	if !strings.Contains(h, "://") {
		h = "http://" + h
	}
	u, err := url.Parse(h)
	if err != nil || u.Host == "" {
		return ""
	}
	if u.Port() == "" {
		u.Host += ":11434"
	}
	if u.Hostname() == "0.0.0.0" {
		u.Host = "127.0.0.1:" + u.Port()
	}
	return strings.TrimSuffix(u.String(), "/") + "/v1"
}

// configHint names the config file for error messages.
func configHint(cfg config.Config) string {
	if cfg.ConfigPath != "" {
		return cfg.ConfigPath
	}
	return config.DefaultConfigPath()
}

// errNoKey reports that no credential resolved for a provider that needs
// one; the interactive /connect flow answers it by prompting for the key.
type errNoKey struct {
	provider string
	envs     []string
	vaultKey string
	contexts []string
	// down is why the vault could not be asked (nil when it answered).
	down error
}

// Error implements error.
func (e *errNoKey) Error() string {
	where := "the vault is not configured"
	switch {
	case e.down != nil:
		where = e.down.Error()
	case len(e.contexts) > 0 && vault.Default() != nil:
		where = fmt.Sprintf("not in vault contexts %s as %s", strings.Join(e.contexts, ", "), e.vaultKey)
	}
	return fmt.Sprintf("no API key for %s (%s): set %s, add %s to the vault, or enter it at the /connect prompt",
		e.provider, where, strings.Join(e.envs, " / "), e.vaultKey)
}

// resolveKey finds the API key for spec, in order: an explicit api_key
// reference, the environment, a key saved from the /connect prompt, then
// (remote providers only) the vault contexts. Local providers never touch
// the vault unless configured to, so startup stays instant when it is
// unreachable.
func (a *App) resolveKey(ctx context.Context, spec provider.Spec, pc config.ProviderConfig) (string, vault.Source, error) {
	contexts := a.cfg.VaultContexts
	if pc.APIKey != "" {
		v, err := vault.ResolveRef(ctx, pc.APIKey, contexts)
		if err != nil {
			return "", vault.Source{}, fmt.Errorf("providers.%s.api_key: %w", spec.Name, err)
		}
		return v, vault.Source{Kind: "config", Name: "api_key"}, nil
	}
	for _, n := range spec.KeyEnv {
		if v := strings.TrimSpace(os.Getenv(n)); n != "" && v != "" {
			return v, vault.Source{Kind: "env", Name: n}, nil
		}
	}
	if v, ok := a.creds.Get(spec.Name); ok {
		return v, vault.Source{Kind: "saved", Name: a.creds.Path}, nil
	}
	if spec.Local {
		return "", vault.Source{}, nil
	}
	v, src := vault.Resolve(ctx, spec.KeyEnv, spec.VaultKeys(), contexts)
	if v == "" {
		return "", src, &errNoKey{provider: spec.Name, envs: spec.KeyEnv, vaultKey: spec.VaultKeys()[0], contexts: contexts, down: vault.Down()}
	}
	return v, src, nil
}

// locateKey reports where spec's key comes from without fetching a vault
// value (vault keys are found through the context listings), for
// /providers and /auth.
func (a *App) locateKey(ctx context.Context, spec provider.Spec, pc config.ProviderConfig) (vault.Source, error) {
	if pc.APIKey != "" {
		if strings.HasPrefix(pc.APIKey, "vault:") {
			// A pinned vault reference must still be checked by value.
			_, src, err := a.resolveKey(ctx, spec, pc)
			return src, err
		}
		return vault.Source{Kind: "config", Name: "api_key"}, nil
	}
	for _, n := range spec.KeyEnv {
		if n != "" && strings.TrimSpace(os.Getenv(n)) != "" {
			return vault.Source{Kind: "env", Name: n}, nil
		}
	}
	if _, ok := a.creds.Get(spec.Name); ok {
		return vault.Source{Kind: "saved", Name: a.creds.Path}, nil
	}
	if spec.Local {
		return vault.Source{}, nil
	}
	contexts := a.cfg.VaultContexts
	if src, ok := vault.Locate(ctx, spec.VaultKeys(), contexts); ok {
		return src, nil
	}
	return vault.Source{}, &errNoKey{provider: spec.Name, envs: spec.KeyEnv, vaultKey: spec.VaultKeys()[0], contexts: contexts, down: vault.Down()}
}

// quickKeySource reports where spec's key would come from without any
// network I/O (no vault lookup), for the provider picker.
func (a *App) quickKeySource(spec provider.Spec, pc config.ProviderConfig) string {
	switch {
	case pc.APIKey != "":
		return "key: config"
	case spec.Local:
		return "local"
	}
	for _, n := range spec.KeyEnv {
		if n != "" && strings.TrimSpace(os.Getenv(n)) != "" {
			return "key: $" + n
		}
	}
	if _, ok := a.creds.Get(spec.Name); ok {
		return "key: saved"
	}
	if vault.Default() == nil {
		return "key needed"
	}
	switch src, found, known := vault.Peek(spec.VaultKeys(), a.cfg.VaultContexts); {
	case found:
		return "key: vault " + src.Name
	case known:
		return "key needed (not in vault)"
	}
	return "key: vault, else prompt"
}

// resolveHeaders expands secret references in configured headers.
func (a *App) resolveHeaders(ctx context.Context, spec provider.Spec) (map[string]string, error) {
	if len(spec.Headers) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(spec.Headers))
	for k, ref := range spec.Headers {
		v, err := vault.ResolveRef(ctx, ref, a.cfg.VaultContexts)
		if err != nil {
			return nil, fmt.Errorf("header %s: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}

// buildProvider constructs the adapter for spec (no network I/O).
func (a *App) buildProvider(ctx context.Context, spec provider.Spec, pc config.ProviderConfig) (provider.Provider, error) {
	key, _, err := a.resolveKey(ctx, spec, pc)
	if err != nil {
		return nil, err
	}
	headers, err := a.resolveHeaders(ctx, spec)
	if err != nil {
		return nil, err
	}
	switch spec.Kind {
	case provider.KindAnthropic:
		return provider.NewAnthropic(provider.AnthropicConfig{Name: spec.Name, APIKey: key, BaseURL: spec.BaseURL, Model: spec.DefaultModel, Headers: headers}), nil
	default:
		return provider.NewOpenAI(provider.OpenAIConfig{
			Name: spec.Name, BaseURL: spec.BaseURL, APIKey: key, Headers: headers,
			DefaultModel: spec.DefaultModel, NoStreamUsage: spec.NoStreamUsage,
		}), nil
	}
}

// ensureConnected establishes the configured provider if it is not up. In
// the interactive UI a missing API key is asked for (and saved) instead of
// failing the first message.
func (a *App) ensureConnected(ctx context.Context) error {
	if a.Connected() {
		return nil
	}
	name := a.Provider()
	err := a.connect(ctx, name, a.Model())
	var nk *errNoKey
	if errors.As(err, &nk) && a.Interactive() && a.promptForKey(ctx, name) {
		err = a.connect(ctx, name, a.Model())
	}
	return err
}

// connect resolves, builds, probes, and installs provider name with model
// (empty = keep/derive a default). It updates the live loop and limits.
func (a *App) connect(ctx context.Context, name, model string) error {
	spec, pc, err := a.resolveSpec(name)
	if err != nil {
		return err
	}
	a.emit(agent.Event{Kind: agent.EventState, State: agent.StateConnecting})
	prov, err := a.buildProvider(ctx, spec, pc)
	if err != nil {
		return err
	}
	var served []string
	if spec.Local {
		// Probe local endpoints so a stopped server fails fast with a hint,
		// and discover the served models on the way.
		pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		served, err = listModels(pctx, prov)
		cancel()
		if err != nil && isConnErr(err) {
			return fmt.Errorf("%s unreachable at %s: %v%s", spec.Name, spec.BaseURL, shortErr(err), localHint(spec))
		}
	}
	fromPreset := false
	if model == "" && spec.DefaultModel != "" {
		// Only a built-in default may be replaced; a configured one is kept.
		model, fromPreset = spec.DefaultModel, pc.Model == ""
	}
	if (model == "" || fromPreset) && len(served) == 0 && !spec.Local {
		lctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		served, _ = listModels(lctx, prov)
		cancel()
	}
	// A built-in default can go stale as providers retire models: when the
	// endpoint's list is known and lacks it, pick a served model instead.
	if fromPreset && len(served) > 0 && !servesModel(served, model) {
		if alt := pickModel(ctx, spec, served); alt != "" {
			a.notify("%s does not serve the default %s; using %s (see /models)", spec.Name, model, alt)
			model = alt
		}
	}
	if model == "" {
		model = pickModel(ctx, spec, served)
	}
	if model == "" {
		return fmt.Errorf("no model selected for %s — use /models to list and /model <id> to choose", spec.Name)
	}
	if len(served) == 0 && len(pc.Models) > 0 {
		served = pc.Models
	}

	limits, info, hasInfo := a.resolveLimits(ctx, spec, pc, model)
	toolMode, textWhy := a.chooseToolMode(ctx, spec, pc, model)
	raw := prov
	prov = a.wrapToolMode(raw, spec.Name, toolMode, pc.ToolMode != "")
	a.mu.Lock()
	a.prov = prov
	a.rawProv = raw
	a.toolMode = toolMode
	a.toolModePinned = false
	a.spec = spec
	a.cfg.Provider = spec.Name
	a.cfg.Model = model
	a.limits = limits
	a.modelInfo, a.hasInfo = info, hasInfo
	if len(served) > 0 {
		a.models = served
	}
	cfg := a.cfg
	loop := a.loop
	a.mu.Unlock()
	if loop != nil {
		loop.SetProvider(prov)
		loop.SetModel(model)
		loop.SetLimits(limits)
	}
	if err := cfg.SaveState(); err != nil {
		a.log.Warn("save state", "err", err)
	}
	note := ""
	if textWhy != "" {
		note = " · text tool-calls (" + textWhy + ")"
	} else if toolMode == "text" {
		note = " · text tool-calls"
	}
	a.emit(agent.Event{Kind: agent.EventSystem, Text: fmt.Sprintf("✓ connected %s · %s · ctx %s · out %s%s", spec.Name, model, kTokens(limits.ContextLimit), kTokens(limits.MaxOutput), note)})
	a.emit(agent.Event{Kind: agent.EventState, State: agent.StateIdle})
	return nil
}

// listModels calls ListModels when the adapter supports it.
func listModels(ctx context.Context, p provider.Provider) ([]string, error) {
	if ml, ok := p.(provider.ModelLister); ok {
		return ml.ListModels(ctx)
	}
	return nil, fmt.Errorf("provider %s cannot list models", p.Name())
}

// pickModel chooses a default from the served list: for llama.cpp in router
// mode the currently loaded model, otherwise the only/first model.
func pickModel(ctx context.Context, spec provider.Spec, served []string) string {
	if len(served) == 0 {
		return ""
	}
	if spec.Flavor == provider.FlavorLlamaCPP {
		if m := llamaLoadedModel(ctx, spec.BaseURL); m != "" {
			return m
		}
	}
	for _, m := range served {
		if isChatModel(m) {
			return m
		}
	}
	return served[0]
}

// servesModel reports whether model is in served (Gemini-style "models/"
// prefixes ignored).
func servesModel(served []string, model string) bool {
	for _, m := range served {
		if m == model || strings.TrimPrefix(m, "models/") == model {
			return true
		}
	}
	return false
}

// isChatModel filters out embedding/speech/image/rerank ids that model
// lists mix in with chat models.
func isChatModel(id string) bool {
	l := strings.ToLower(id)
	for _, bad := range []string{"embed", "tts", "whisper", "transcribe", "image", "rerank", "moderation", "dall-e"} {
		if strings.Contains(l, bad) {
			return false
		}
	}
	return true
}

// llamaModel is one entry of a llama.cpp router's /v1/models listing.
type llamaModel struct {
	ID     string
	Loaded bool
	// Ctx is the --ctx-size the router launches the model with (0 = unknown).
	Ctx int
}

// llamaModels reads a llama.cpp router's model list with load status and
// launch arguments. Returns nil for non-router servers.
func llamaModels(ctx context.Context, base string) []llamaModel {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(base, "/")+"/models", nil)
	if err != nil {
		return nil
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	var payload struct {
		Data []struct {
			ID     string `json:"id"`
			Status *struct {
				Value string   `json:"value"`
				Args  []string `json:"args"`
			} `json:"status"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&payload) != nil {
		return nil
	}
	var out []llamaModel
	for _, d := range payload.Data {
		m := llamaModel{ID: d.ID}
		if d.Status != nil {
			m.Loaded = d.Status.Value == "loaded"
			for i := 0; i+1 < len(d.Status.Args); i++ {
				if a := d.Status.Args[i]; a == "--ctx-size" || a == "-c" {
					m.Ctx, _ = strconv.Atoi(d.Status.Args[i+1])
				}
			}
		}
		out = append(out, m)
	}
	return out
}

// llamaLoadedModel returns the router's currently loaded model, if any.
func llamaLoadedModel(ctx context.Context, base string) string {
	for _, m := range llamaModels(ctx, base) {
		if m.Loaded {
			return m.ID
		}
	}
	return ""
}

// llamaProps is what llama.cpp's /props reveals about a model.
type llamaProps struct {
	// Ctx is the context size (0 = unknown).
	Ctx int
	// ToolsKnown reports whether the server described its template's caps.
	ToolsKnown bool
	// SupportsTools is the template's native tool support (valid when ToolsKnown).
	SupportsTools bool
}

// fetchLlamaProps reads llama.cpp's /props (router mode takes ?model=). A
// zero value means the endpoint was unavailable.
func fetchLlamaProps(ctx context.Context, base, model string) llamaProps {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	root := strings.TrimSuffix(strings.TrimSuffix(base, "/"), "/v1")
	u := root + "/props"
	if model != "" {
		u += "?model=" + url.QueryEscape(model)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return llamaProps{}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return llamaProps{}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return llamaProps{}
	}
	var p struct {
		NCtx     int `json:"n_ctx"`
		Settings struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
		Caps *struct {
			SupportsTools bool `json:"supports_tools"`
		} `json:"chat_template_caps"`
	}
	if json.NewDecoder(resp.Body).Decode(&p) != nil {
		return llamaProps{}
	}
	out := llamaProps{Ctx: p.NCtx}
	if p.Settings.NCtx > 0 {
		out.Ctx = p.Settings.NCtx
	}
	if p.Caps != nil {
		out.ToolsKnown, out.SupportsTools = true, p.Caps.SupportsTools
	}
	return out
}

// chooseToolMode returns the tool protocol for model: the configured
// tool_mode if set, otherwise "text" when the server already refused native
// tools for the model or llama.cpp reports that its chat template cannot
// render tools (it would silently drop them), else "native". why explains a
// text mode that was detected rather than set.
func (a *App) chooseToolMode(ctx context.Context, spec provider.Spec, pc config.ProviderConfig, model string) (mode, why string) {
	if pc.ToolMode != "" {
		return pc.ToolMode, ""
	}
	a.mu.Lock()
	refused := a.noNativeTools[spec.Name+"/"+model]
	a.mu.Unlock()
	if refused {
		return "text", "model has no native tool support"
	}
	if spec.Flavor == provider.FlavorLlamaCPP {
		if p := fetchLlamaProps(ctx, spec.BaseURL, model); p.ToolsKnown && !p.SupportsTools {
			return "text", "template has no native tool support"
		}
	}
	return "native", ""
}

// wrapToolMode returns raw wrapped for mode. Native mode falls back to text
// when the server refuses tools for a model, unless the user chose native
// explicitly (tool_mode or /toolmode).
func (a *App) wrapToolMode(raw provider.Provider, name, mode string, explicit bool) provider.Provider {
	switch {
	case mode == "text":
		return &provider.TextToolProvider{Inner: raw}
	case explicit:
		return raw
	}
	return &provider.AutoToolProvider{Inner: raw, OnFallback: func(model string) { a.toolsRefused(name, model) }}
}

// toolsRefused records that provider name does not take native tools for
// model, and tells the user that text tool calls are used from here on.
func (a *App) toolsRefused(name, model string) {
	a.mu.Lock()
	a.noNativeTools[name+"/"+model] = true
	if a.cfg.Provider == name && a.cfg.Model == model {
		a.toolMode = "text"
	}
	a.mu.Unlock()
	a.notify("%s does not support native tool calls; switched to text tool calls (see /toolmode)", model)
}

// resolveLimits derives context window, output cap, and reasoning-echo field
// for model from config overrides, the catalog, and (llama.cpp) the server.
func (a *App) resolveLimits(ctx context.Context, spec provider.Spec, pc config.ProviderConfig, model string) (agent.Limits, catalog.Model, bool) {
	info, has := a.catalogData().Lookup(spec.CatalogKey(), model)
	lim := agent.Limits{}
	if has {
		lim.ContextLimit = info.Context
		lim.MaxOutput = info.Output
		lim.ReasoningEcho = info.ReasoningField
	}
	if spec.Flavor == provider.FlavorLlamaCPP {
		// Router mode reports each model's --ctx-size; a single-model server
		// reports n_ctx via /props.
		for _, m := range llamaModels(ctx, spec.BaseURL) {
			if m.ID == model && m.Ctx > 0 {
				lim.ContextLimit = m.Ctx
			}
		}
		if lim.ContextLimit == 0 {
			if n := fetchLlamaProps(ctx, spec.BaseURL, "").Ctx; n > 0 {
				lim.ContextLimit = n
			}
		}
	}
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	if cfg.ContextLimit > 0 {
		lim.ContextLimit = cfg.ContextLimit
	}
	if pc.ContextLimit > 0 {
		lim.ContextLimit = pc.ContextLimit
	}
	if cfg.MaxOutputTokens > 0 {
		lim.MaxOutput = cfg.MaxOutputTokens
	}
	if pc.MaxOutputTokens > 0 {
		lim.MaxOutput = pc.MaxOutputTokens
	}
	if pc.ReasoningField != "" {
		lim.ReasoningEcho = pc.ReasoningField
	}
	if lim.ContextLimit <= 0 {
		lim.ContextLimit = 32_000
	}
	switch {
	case lim.MaxOutput <= 0:
		lim.MaxOutput = 8192
	case lim.MaxOutput > 32_000:
		lim.MaxOutput = 32_000
	}
	// The completion shares the window with the prompt; keep room for it.
	if lim.MaxOutput > lim.ContextLimit/4 {
		lim.MaxOutput = max(lim.ContextLimit/4, 1024)
	}
	return lim, info, has
}

// setModel switches model on the current provider (re-deriving limits).
func (a *App) setModel(ctx context.Context, model string) error {
	a.mu.Lock()
	connected := a.prov != nil
	spec := a.spec
	a.mu.Unlock()
	if !connected {
		a.mu.Lock()
		a.cfg.Model = model
		cfg := a.cfg
		a.mu.Unlock()
		_ = cfg.SaveState()
		return nil
	}
	_, pc, _ := a.resolveSpec(spec.Name)
	limits, info, has := a.resolveLimits(ctx, spec, pc, model)
	mode, textWhy := a.chooseToolMode(ctx, spec, pc, model)
	a.mu.Lock()
	a.cfg.Model = model
	a.limits = limits
	a.modelInfo, a.hasInfo = info, has
	modeChanged := !a.toolModePinned && a.rawProv != nil && mode != a.toolMode
	if modeChanged {
		a.toolMode = mode
		a.prov = a.wrapToolMode(a.rawProv, spec.Name, mode, pc.ToolMode != "")
	}
	prov := a.prov
	loop := a.loop
	cfg := a.cfg
	a.mu.Unlock()
	if loop != nil {
		loop.SetModel(model)
		loop.SetLimits(limits)
		if modeChanged {
			loop.SetProvider(prov)
		}
	}
	if modeChanged {
		why := ""
		if textWhy != "" {
			why = " (" + textWhy + ")"
		}
		a.notify("tool mode: %s%s", mode, why)
	}
	_ = cfg.SaveState()
	return nil
}

// knownProviders lists every resolvable provider name: presets, config
// tables, and OpenAI-compatible catalog providers.
func (a *App) knownProviders(includeCatalog bool) []string {
	seen := map[string]bool{}
	var out []string
	add := func(n string) {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, n := range provider.PresetNames() {
		add(n)
	}
	a.mu.Lock()
	for n := range a.cfg.Providers {
		add(n)
	}
	a.mu.Unlock()
	if includeCatalog {
		if c := a.catalogData(); c != nil {
			var extra []string
			for id, p := range c.Providers {
				if p.OpenAICompatible() {
					extra = append(extra, id)
				}
			}
			sort.Strings(extra)
			for _, n := range extra {
				add(n)
			}
		}
	}
	return out
}

// isConnErr reports a connection-level failure (server not running).
func isConnErr(err error) bool {
	s := err.Error()
	return strings.Contains(s, "connection refused") || strings.Contains(s, "no such host") ||
		strings.Contains(s, "deadline exceeded") || strings.Contains(s, "i/o timeout") ||
		strings.Contains(s, "network is unreachable") || strings.Contains(s, "no route to host")
}

// localHint suggests how to start a local backend (the preset's hint).
func localHint(spec provider.Spec) string {
	if spec.Hint == "" {
		return ""
	}
	return " — " + spec.Hint
}

// shortErr renders an error on one line, clipped.
func shortErr(err error) string {
	s := strings.ReplaceAll(err.Error(), "\n", " ")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

// kTokens renders a token count compactly (12.3k).
func kTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%dk", n/1000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func firstOr(xs []string, def string) string {
	if len(xs) > 0 {
		return xs[0]
	}
	return def
}
