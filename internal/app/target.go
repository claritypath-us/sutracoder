package app

import (
	"context"
	"fmt"
	"sync"
	"time"

	"sutracoder/internal/agent"
	"sutracoder/internal/catalog"
	"sutracoder/internal/provider"
)

// modelTarget is a connected model that is not necessarily the session's:
// what a role or the prompt optimizer runs on.
type modelTarget struct {
	prov     provider.Provider
	provider string
	model    string
	limits   agent.Limits
	// info prices the model when priced.
	info   catalog.Model
	priced bool
	// local marks a server on this machine or LAN, which costs nothing.
	local bool
}

// String names the target as provider/model.
func (t modelTarget) String() string { return t.provider + "/" + t.model }

// sessionTarget is the session's own connection. Call it once connected.
func (a *App) sessionTarget() modelTarget {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.modelInfo.Cost
	return modelTarget{
		prov: a.prov, provider: a.cfg.Provider, model: a.cfg.Model, limits: a.limits,
		info: a.modelInfo, priced: a.hasInfo && !a.spec.Local && (c.Input > 0 || c.Output > 0), local: a.spec.Local,
	}
}

// resolveTarget connects to ref, "provider/model" ("" = the session's model;
// a bare provider name uses its default model). The session's own connection
// is not touched.
func (a *App) resolveTarget(ctx context.Context, ref string) (modelTarget, error) {
	session := a.sessionTarget()
	if ref == "" || ref == session.String() {
		return session, nil
	}
	name, model := splitProviderModel(ref)
	spec, pc, err := a.resolveSpec(name)
	if err != nil {
		return modelTarget{}, fmt.Errorf("model %q: %w (write it as provider/model)", ref, err)
	}
	raw, err := a.buildProvider(ctx, spec, pc)
	if err != nil {
		return modelTarget{}, err
	}
	var served []string
	if spec.Local || model == "" && spec.DefaultModel == "" {
		pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		served, err = listModels(pctx, raw)
		cancel()
		if err != nil && isConnErr(err) {
			return modelTarget{}, fmt.Errorf("%s unreachable at %s: %v%s", spec.Name, spec.BaseURL, shortErr(err), localHint(spec))
		}
	}
	if model == "" {
		model = spec.DefaultModel
	}
	if model == "" {
		model = pickModel(ctx, spec, served)
	}
	if model == "" {
		return modelTarget{}, fmt.Errorf("no model known for %s: write it as %s/<model>", name, name)
	}
	limits, info, has := a.resolveLimits(ctx, spec, pc, model)
	mode, _ := a.chooseToolMode(ctx, spec, pc, model)
	return modelTarget{
		prov:     a.wrapToolMode(raw, spec.Name, mode, pc.ToolMode != ""),
		provider: spec.Name, model: model, limits: limits, info: info, local: spec.Local,
		priced: has && !spec.Local && (info.Cost.Input > 0 || info.Cost.Output > 0),
	}, nil
}

// cost prices usage on this target. known is false when neither the catalog
// nor locality says what it costs.
func (t modelTarget) cost(u provider.Usage) (usd float64, known bool) {
	if t.priced {
		return t.info.CostUSD(u.PromptTokens, u.CompletionTokens, u.CacheReadTokens, u.CacheWriteTokens), true
	}
	return 0, t.local
}

// billSide adds usage spent outside the main conversation, priced at the
// target's own rates, to the session totals.
func (a *App) billSide(t modelTarget, u provider.Usage) {
	usd, known := t.cost(u)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sideUsage = a.sideUsage.Add(u)
	a.sideCost += usd
	if !known {
		a.sideUnpriced = true
	}
}

// errBudget reports that a run reached its spending or token limit.
type errBudget struct{ reason string }

// Error implements error.
func (e *errBudget) Error() string { return e.reason }

// meter adds up what one /team or /review run spends across its roles.
type meter struct {
	maxUSD    float64
	maxTokens int

	mu       sync.Mutex
	usd      float64
	tokens   int
	unpriced bool
}

// over returns an errBudget once a limit is reached.
func (m *meter) over() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.maxUSD > 0 && m.usd >= m.maxUSD:
		return &errBudget{fmt.Sprintf("spending limit reached ($%.2f; raise max_cost_usd in [team])", m.maxUSD)}
	case m.maxTokens > 0 && m.tokens >= m.maxTokens:
		return &errBudget{fmt.Sprintf("token limit reached (%s; raise max_tokens in [team])", kTokens(m.maxTokens))}
	}
	return nil
}

// add records one call.
func (m *meter) add(t modelTarget, u provider.Usage) {
	usd, known := t.cost(u)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.usd += usd
	m.tokens += u.PromptTokens + u.CompletionTokens
	m.unpriced = m.unpriced || !known
}

// String summarizes the spend.
func (m *meter) String() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := fmt.Sprintf("%s tokens · ≈ $%.4f", kTokens(m.tokens), m.usd)
	if m.unpriced {
		s += " (plus models without a listed price)"
	}
	return s
}

// meteredProvider refuses calls once the meter is over its limit and bills
// every finished call. A run can exceed the limit by at most the calls already
// in flight.
type meteredProvider struct {
	target modelTarget
	meter  *meter
	bill   func(modelTarget, provider.Usage)
}

// Name implements provider.Provider.
func (p *meteredProvider) Name() string { return p.target.prov.Name() }

// Complete implements provider.Provider.
func (p *meteredProvider) Complete(ctx context.Context, req provider.Request, onDelta func(provider.Event) error) (*provider.Response, error) {
	if err := p.meter.over(); err != nil {
		return nil, err
	}
	resp, err := p.target.prov.Complete(ctx, req, onDelta)
	if err == nil {
		p.meter.add(p.target, resp.Usage)
		p.bill(p.target, resp.Usage)
	}
	return resp, err
}
