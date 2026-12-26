package app

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"sutracoder/internal/agent"
	"sutracoder/internal/branding"
	"sutracoder/internal/config"
	"sutracoder/internal/provider"
)

// optimizerRetry is how long a failed search for a local server is
// remembered, so its absence does not slow every message down.
const optimizerRetry = 5 * time.Minute

// optimizerModel caches the local model found for the optimizer.
type optimizerModel struct {
	target modelTarget
	ok     bool
	tried  time.Time
}

// optimizerName describes an optimize_model setting.
func optimizerName(setting string) string {
	switch setting {
	case "", config.OptimizeLocal:
		return "a local model"
	case config.OptimizeSession:
		return "the session's model"
	}
	return setting
}

// optimizerTarget returns the model that rewrites prompts. With the default
// "local" setting it is never a paid one: when no local server answers there
// is no optimizer, since paying to shorten a prompt defeats the purpose.
func (a *App) optimizerTarget(ctx context.Context) (modelTarget, bool) {
	a.mu.Lock()
	setting := a.cfg.OptimizeModel
	cached := a.opt
	a.mu.Unlock()
	session := a.sessionTarget()
	if setting == config.OptimizeSession || session.local && (setting == "" || setting == config.OptimizeLocal) {
		return session, session.prov != nil
	}
	if cached.ok || !cached.tried.IsZero() && time.Since(cached.tried) < optimizerRetry {
		return cached.target, cached.ok
	}
	refs := []string{setting}
	if setting == "" || setting == config.OptimizeLocal {
		refs = a.localServers()
	}
	found := optimizerModel{tried: time.Now()}
	for _, ref := range refs {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		t, err := a.resolveTarget(pctx, ref)
		cancel()
		if err == nil {
			found.target, found.ok = t, true
			break
		}
		a.log.Info("optimizer model unavailable", "model", ref, "err", err)
	}
	if ctx.Err() != nil {
		return modelTarget{}, false
	}
	a.mu.Lock()
	a.opt = found
	a.mu.Unlock()
	if !found.ok {
		a.emit(agent.Event{Kind: agent.EventSystem, Text: "prompt optimizer skipped: " + optimizerName(setting) + " is not reachable (tried " + strings.Join(refs, ", ") + "); your message is sent as typed"})
	}
	return found.target, found.ok
}

// localServers lists llama.cpp and Ollama providers, llama.cpp first. Other
// local providers may be proxies to paid models, so they are left out.
func (a *App) localServers() []string {
	var llama, ollama []string
	for _, n := range a.knownProviders(false) {
		spec, _, err := a.resolveSpec(n)
		if err != nil || !spec.Local {
			continue
		}
		switch spec.Flavor {
		case provider.FlavorLlamaCPP:
			llama = append(llama, n)
		case provider.FlavorOllama:
			ollama = append(ollama, n)
		}
	}
	return append(llama, ollama...)
}

// optimizePrompt rewrites text into fewer tokens with a tool-less call when
// the optimizer is on and text is long enough. It returns text unchanged on
// any failure, when the rewrite is not meaningfully shorter, or when it lost
// something that must survive (see keepsVerbatim).
func (a *App) optimizePrompt(ctx context.Context, text string) string {
	a.mu.Lock()
	on := a.cfg.OptimizePrompts
	a.mu.Unlock()
	sys := strings.TrimSpace(branding.Current().OptimizePrompt)
	if !on || sys == "" || len(text) < optimizeMinChars() {
		return text
	}
	a.emit(agent.Event{Kind: agent.EventState, State: agent.StateThinking})
	t, ok := a.optimizerTarget(ctx)
	if !ok {
		return text
	}
	maxTokens := len(text)/3 + 128
	if t.local {
		maxTokens += 2048 // free, and small reasoning models think first
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	resp, err := t.prov.Complete(cctx, provider.Request{
		Messages:  []provider.Message{{Role: provider.RoleSystem, Content: sys}, {Role: provider.RoleUser, Content: text}},
		Model:     t.model,
		MaxTokens: maxTokens,
	}, nil)
	if err != nil {
		a.log.Info("prompt optimizer skipped", "model", t.String(), "err", err)
		if ctx.Err() == nil {
			a.mu.Lock()
			a.opt = optimizerModel{} // look again next time
			a.mu.Unlock()
			a.emit(agent.Event{Kind: agent.EventSystem, Text: "prompt optimizer skipped (" + t.String() + ": " + shortErr(err) + "); your message is sent as typed"})
		}
		return text
	}
	a.billSide(t, resp.Usage)
	a.mu.Lock()
	a.optUsage = a.optUsage.Add(resp.Usage)
	a.mu.Unlock()
	out := strings.TrimSpace(resp.Message.Content)
	before, after := len(text)/4, len(out)/4
	if out == "" || resp.Truncated() || after >= before*9/10 || !keepsVerbatim(text, out) {
		a.log.Info("prompt optimizer rewrite not used", "model", t.String(), "before", before, "after", after)
		return text
	}
	a.mu.Lock()
	a.optSaved += before - after
	a.mu.Unlock()
	a.emit(agent.Event{Kind: agent.EventSystem, Text: fmt.Sprintf("✂ prompt optimized by %s ~%s → ~%s tokens (−%d%%): %s",
		t, kTokens(before), kTokens(after), (before-after)*100/max(before, 1), firstLine(out, 80))})
	return out
}

// exactRe matches words a rewrite must not change: anything with a digit,
// slash or underscore (paths, numbers, identifiers), and `quoted` spans.
var exactRe = regexp.MustCompile("`[^`\n]+`|[\\w./:-]*[\\d/_][\\w./:-]*")

// keepsVerbatim reports whether every @mention, fenced code block, path,
// number and identifier of the original survives in the rewrite. Small local
// models drop details, and the agent would never know.
func keepsVerbatim(orig, rewrite string) bool {
	for _, m := range mentionRe.FindAllStringSubmatch(orig, -1) {
		if !strings.Contains(rewrite, "@"+m[2]) {
			return false
		}
	}
	parts := strings.Split(orig, "```")
	for i := 1; i < len(parts); i += 2 {
		if !strings.Contains(rewrite, strings.TrimSpace(parts[i])) {
			return false
		}
	}
	for i := 0; i < len(parts); i += 2 {
		for _, w := range exactRe.FindAllString(parts[i], -1) {
			if w = strings.Trim(w, "`.:-/"); w != "" && !strings.Contains(rewrite, w) {
				return false
			}
		}
	}
	return true
}
