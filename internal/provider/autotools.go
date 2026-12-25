package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// noToolMarkers are the phrases servers use to refuse a request because the
// model (or its deployment) cannot take native tools. Compared lowercase with
// backticks removed.
var noToolMarkers = []string{
	"tool calling is not supported", // DeepInfra, Groq
	"does not support tool",         // Ollama ("tools"), others ("tool calling", "tool use")
	"doesn't support tool",
	"do not support tool",
	"does not support function calling",
	"function calling is not supported",
	"function calling is not enabled",
	"tools are not supported",
	"tool use is not supported",
	"support tool use",                   // OpenRouter: "No endpoints found that support tool use"
	"requires --enable-auto-tool-choice", // vLLM started without a tool parser
	"tools param requires --jinja",       // llama.cpp started without --jinja
}

// NoToolSupport reports whether the error says the model cannot take native
// tools, so the same request can succeed in the text tool protocol.
func (e *StatusError) NoToolSupport() bool {
	if e.IsAuth() || e.StatusCode == 402 || e.StatusCode == 429 {
		return false
	}
	body := strings.ReplaceAll(strings.ToLower(e.Body), "`", "")
	for _, m := range noToolMarkers {
		if strings.Contains(body, m) {
			return true
		}
	}
	return false
}

// AutoToolProvider offers tools natively and, when the server answers that a
// model does not support them, resends the request in the text tool protocol.
// The outcome is remembered per model, so only the first request pays for the
// refusal. It is safe for concurrent use (sub-agents share it).
type AutoToolProvider struct {
	// Inner is the wrapped native provider.
	Inner Provider
	// OnFallback, when set, is called once per model that is switched to
	// text, before the request is resent.
	OnFallback func(model string)

	mu       sync.Mutex
	textOnly map[string]bool
}

// Name reports the inner provider's name.
func (p *AutoToolProvider) Name() string { return p.Inner.Name() }

// ListModels forwards to the inner provider when supported.
func (p *AutoToolProvider) ListModels(ctx context.Context) ([]string, error) {
	if ml, ok := p.Inner.(ModelLister); ok {
		return ml.ListModels(ctx)
	}
	return nil, fmt.Errorf("provider %s cannot list models", p.Inner.Name())
}

// Complete tries native tools first and falls back to text tool calls.
func (p *AutoToolProvider) Complete(ctx context.Context, req Request, onDelta func(Event) error) (*Response, error) {
	if len(req.Tools) == 0 {
		return p.Inner.Complete(ctx, req, onDelta)
	}
	text := &TextToolProvider{Inner: p.Inner}
	p.mu.Lock()
	known := p.textOnly[req.Model]
	p.mu.Unlock()
	if known {
		return text.Complete(ctx, req, onDelta)
	}
	// A refusal is an HTTP status, so nothing has been streamed yet.
	resp, err := p.Inner.Complete(ctx, req, onDelta)
	var st *StatusError
	if !errors.As(err, &st) || !st.NoToolSupport() {
		return resp, err
	}
	p.mu.Lock()
	first := !p.textOnly[req.Model]
	if p.textOnly == nil {
		p.textOnly = map[string]bool{}
	}
	p.textOnly[req.Model] = true
	p.mu.Unlock()
	if first && p.OnFallback != nil {
		p.OnFallback(req.Model)
	}
	return text.Complete(ctx, req, onDelta)
}
