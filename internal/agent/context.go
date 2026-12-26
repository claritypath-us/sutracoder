package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"sutracoder/internal/branding"
	"sutracoder/internal/provider"
	"sutracoder/internal/store"
	"sutracoder/internal/tools"
)

// contextFillRatio is the fraction of the context window at which
// summarization triggers (brand.yaml agent.compact_ratio).
func contextFillRatio() float64 {
	if r := branding.Current().Agent.CompactRatio; r > 0 && r < 1 {
		return r
	}
	return 0.8
}

// summarizeKeepRecent is the minimum number of most-recent messages kept raw
// when summarizing older history.
func summarizeKeepRecent() int {
	if n := branding.Current().Agent.CompactKeepRecent; n > 0 {
		return n
	}
	return 6
}

// Compact forces summarization of older history now (the /compact command).
// It returns the estimated token counts before and after.
func (l *Loop) Compact(ctx context.Context) (before, after int, err error) {
	before = estimateTokens(l.messages)
	if err := l.manageContext(ctx, true); err != nil {
		return before, before, err
	}
	return before, estimateTokens(l.messages), nil
}

// currentTokens estimates the prompt size: the last provider-measured prompt
// plus a character estimate for messages appended since.
func (l *Loop) currentTokens() int {
	l.mu.Lock()
	measured, base := l.contextTokens, l.estimateBase
	l.mu.Unlock()
	if measured <= 0 || base > len(l.messages) {
		return estimateTokens(l.messages)
	}
	return measured + estimateTokens(l.messages[base:])
}

// pruneRatio is the context fill fraction at which old tool outputs are
// stubbed out (brand.yaml agent.prune_ratio; never above compact ratio).
func pruneRatio() float64 {
	r := branding.Current().Agent.PruneRatio
	if r <= 0 || r >= 1 || r > contextFillRatio() {
		return contextFillRatio()
	}
	return r
}

// pruneProtectRatio is the share of the window whose newest tool output is
// kept verbatim (brand.yaml agent.prune_protect_ratio).
func pruneProtectRatio() float64 {
	if r := branding.Current().Agent.PruneProtectRatio; r > 0 && r < 1 {
		return r
	}
	return 0.25
}

// promptBudget is the part of the window available to the prompt: the
// context limit minus room reserved for the completion.
func (l *Loop) promptBudget() int {
	l.mu.Lock()
	limit := l.contextLimitLocked()
	reserve := l.limits.MaxOutput
	l.mu.Unlock()
	if reserve <= 0 {
		reserve = 8192
	}
	return limit - min(reserve, limit/2)
}

// manageContext keeps the prompt within the model's window in two stages,
// cheapest first:
//
//  1. Prune: once the prompt passes pruneRatio of the budget, old tool
//     outputs (and the bulky arguments of old write/edit calls) are replaced
//     by one-line stubs. No model call is needed, and the newest outputs stay
//     verbatim, so this usually frees enough room on its own.
//  2. Compact: if the prompt still passes contextFillRatio (or force is set),
//     the oldest messages are replaced by a provider-written summary. The
//     split point lands on a user/assistant boundary so a tool result is
//     never separated from its call. A failed summary degrades to dropping
//     the oldest messages so the loop never stalls on windowing.
//
// Both stages rewrite history only when a threshold is crossed, so the
// prompt prefix stays byte-stable (and provider-cacheable) between them.
func (l *Loop) manageContext(ctx context.Context, force bool) error {
	budget := l.promptBudget()
	if !force && l.currentTokens() > int(float64(budget)*pruneRatio()) {
		if saved := l.pruneToolOutputs(int(float64(budget) * pruneProtectRatio())); saved > 0 {
			l.emit(Event{Kind: EventCompacted, Text: fmt.Sprintf("pruned old tool output (~%s tokens freed)", fmtTokens(saved))})
		}
	}
	threshold := int(float64(budget) * contextFillRatio())
	if !force && l.currentTokens() <= threshold {
		return nil
	}
	midEnd := splitPoint(l.messages, summarizeKeepRecent())
	if midEnd <= 1 {
		if force {
			return fmt.Errorf("conversation too short to compact")
		}
		return nil
	}
	older := l.messages[1:midEnd]
	l.emitState(StateCompacting)
	before := estimateTokens(l.messages)
	summary, err := l.summarize(ctx, older)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		l.log.Warn("summarization failed; dropping oldest turns instead", "err", err)
		tail := l.messages[midEnd:]
		l.messages = append([]provider.Message{l.messages[0]}, tail...)
		l.afterRewrite(before)
		l.persistCompaction(nil, tail)
		l.emit(Event{Kind: EventCompacted, Text: fmt.Sprintf("dropped %d old messages (summary failed: %v)", midEnd-1, err)})
		return nil
	}
	summaryMsg := provider.Message{
		Role:    provider.RoleUser,
		Content: "<context_summary>\n" + summary + "\n</context_summary>\n(Earlier conversation was compacted into the summary above; the most recent turns follow. Continue the task.)",
	}
	tail := l.messages[midEnd:]
	l.messages = append([]provider.Message{l.messages[0], summaryMsg}, tail...)
	l.afterRewrite(before)
	l.persistCompaction(&summaryMsg, tail)
	l.emit(Event{Kind: EventCompacted, Text: fmt.Sprintf("compacted %d messages into a summary", midEnd-1)})
	return nil
}

// afterRewrite updates accounting after history was summarized or dropped:
// the provider-measured size is stale, files read earlier are no longer
// visible to the model, and the saving is credited.
func (l *Loop) afterRewrite(before int) {
	l.resetMeasurement()
	l.engine.ForgetReads()
	if saved := before - estimateTokens(l.messages); saved > 0 {
		l.mu.Lock()
		l.savedTokens += saved
		l.mu.Unlock()
	}
}

// prunedMarker starts every stub that replaced an old tool output.
const prunedMarker = "[pruned]"

// pruneMinBytes is the smallest output worth replacing with a stub.
const pruneMinBytes = 600

// pruneExempt tools carry distilled content that is costly to recreate.
var pruneExempt = map[string]bool{"load_skill": true, "task": true, "update_plan": true}

// pruneToolOutputs replaces tool outputs older than the newest protect
// tokens with one-line stubs, and shrinks the bulky arguments of old
// write_file/edit_file calls the same way. The status line of each result is
// kept so the model still knows what succeeded. It returns the estimated
// tokens freed.
func (l *Loop) pruneToolOutputs(protect int) int {
	seen, saved := 0, 0
	for i := len(l.messages) - 1; i > 0; i-- {
		m := &l.messages[i]
		switch m.Role {
		case provider.RoleTool:
			size := len(m.Content) / 4
			if seen < protect {
				seen += size
				continue
			}
			if pruneExempt[m.Name] || len(m.Content) < pruneMinBytes || strings.Contains(m.Content, prunedMarker) {
				continue
			}
			status, _, _ := strings.Cut(m.Content, "\n")
			stub := fmt.Sprintf("%s\n%s %s output (%d lines) removed to save context; run the tool again if you still need it.\n",
				status, prunedMarker, m.Name, strings.Count(m.Content, "\n"))
			saved += (len(m.Content) - len(stub)) / 4
			m.Content = stub
		case provider.RoleAssistant:
			if seen < protect {
				continue
			}
			for k := range m.ToolCalls {
				saved += shrinkCallArgs(&m.ToolCalls[k])
			}
		}
	}
	if saved > 0 {
		l.mu.Lock()
		l.savedTokens += saved
		if l.contextTokens > saved {
			l.contextTokens -= saved
		}
		l.mu.Unlock()
		l.engine.ForgetReads()
	}
	return saved
}

// bulkyArgs names the argument fields of mutating tools that can be large.
var bulkyArgs = map[string][]string{
	"write_file": {"content"},
	"edit_file":  {"search_block", "replace_block"},
}

// shrinkCallArgs replaces large string arguments of an old write/edit call
// with a size note, keeping the JSON valid. It returns the tokens freed.
func shrinkCallArgs(tc *provider.ToolCall) int {
	fields, ok := bulkyArgs[tc.Name]
	if !ok || len(tc.Arguments) < pruneMinBytes {
		return 0
	}
	var args map[string]any
	if json.Unmarshal([]byte(tc.Arguments), &args) != nil {
		return 0
	}
	changed := false
	for _, f := range fields {
		if v, ok := args[f].(string); ok && len(v) > pruneMinBytes/2 {
			args[f] = fmt.Sprintf("%s %d bytes, %d lines", prunedMarker, len(v), strings.Count(v, "\n")+1)
			changed = true
		}
	}
	if !changed {
		return 0
	}
	b, err := json.Marshal(args)
	if err != nil {
		return 0
	}
	saved := (len(tc.Arguments) - len(b)) / 4
	tc.Arguments = string(b)
	return max(saved, 0)
}

// compactionMarker tags the stored summary turn so resume rebuilds the
// compacted conversation instead of the full original history.
const compactionMarker = "context_compaction"

// persistCompaction records a compaction in the store: the summary (nil when
// the oldest turns were simply dropped) tagged with compactionMarker, then a
// copy of the kept tail. Replayed rows carry idx -1 so their usage is not
// counted twice. On resume, rebuildMessages restarts the conversation at the
// marker, reproducing exactly what the model saw.
func (l *Loop) persistCompaction(summary *provider.Message, tail []provider.Message) {
	if l.scoped != nil {
		// Only the short list was compacted. endScope stores the result
		// together with the history that was left out.
		l.scoped.start, l.scoped.compacted = 1, true
		return
	}
	id := l.SessionID()
	if l.store == nil || id == "" {
		return
	}
	content := ""
	if summary != nil {
		content = summary.Content
	}
	if err := l.store.AppendTurn(id, -1, provider.RoleUser, content, "", "", compactionMarker, "", nil); err != nil {
		l.log.Warn("persist compaction", "err", err)
		return
	}
	for _, m := range tail {
		var tcJSON string
		if len(m.ToolCalls) > 0 {
			if b, err := json.Marshal(m.ToolCalls); err == nil {
				tcJSON = string(b)
			}
		}
		var it *store.Interaction
		if m.Role == provider.RoleTool {
			status := tools.StatusSuccess
			if m.IsError {
				status = tools.StatusFailure
			}
			it = &store.Interaction{Status: status}
		}
		if err := l.store.AppendTurn(id, -1, m.Role, m.Content, tcJSON, m.ToolCallID, m.Name, m.Reasoning, it); err != nil {
			l.log.Warn("persist compaction tail", "err", err)
			return
		}
	}
}

// fmtTokens renders a token count compactly (12.3k).
func fmtTokens(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprintf("%d", n)
}

// resetMeasurement invalidates the provider-measured size after rewriting
// history, falling back to estimation until the next response.
func (l *Loop) resetMeasurement() {
	l.mu.Lock()
	l.contextTokens = 0
	l.estimateBase = 0
	l.mu.Unlock()
}

// splitPoint returns the index where the raw tail begins: at least keep
// messages from the end, moved earlier until it lands on a user message (or
// an assistant message) so tool results stay paired with their calls.
func splitPoint(msgs []provider.Message, keep int) int {
	idx := len(msgs) - keep
	for idx > 1 && msgs[idx].Role == provider.RoleTool {
		idx--
	}
	// Prefer a user boundary within reach so the tail starts cleanly.
	for j := idx; j > 1 && idx-j < 8; j-- {
		if msgs[j].Role == provider.RoleUser {
			return j
		}
	}
	if idx > 1 && msgs[idx].Role != provider.RoleTool {
		return idx
	}
	return 0
}

// summarize asks the provider to condense older messages into a running
// summary. It issues a tool-less completion so the model cannot act here.
func (l *Loop) summarize(ctx context.Context, older []provider.Message) (string, error) {
	var transcript strings.Builder
	for _, m := range older {
		switch m.Role {
		case provider.RoleSystem:
			continue
		case provider.RoleUser:
			transcript.WriteString("USER: " + m.Content + "\n\n")
		case provider.RoleAssistant:
			if m.Content != "" {
				transcript.WriteString("ASSISTANT: " + m.Content + "\n\n")
			}
			for _, tc := range m.ToolCalls {
				fmt.Fprintf(&transcript, "ASSISTANT called %s %s\n\n", tc.Name, firstLines(tc.Arguments, 10))
			}
		case provider.RoleTool:
			transcript.WriteString("TOOL RESULT: " + firstLines(m.Content, 30) + "\n\n")
		}
	}
	if transcript.Len() == 0 {
		return "", fmt.Errorf("nothing to summarize")
	}
	text := transcript.String()
	// Never let the summary request itself overflow the window.
	if maxChars := l.Stats().ContextLimit * 2; len(text) > maxChars && maxChars > 0 {
		text = "…(earliest part omitted)…\n" + text[len(text)-maxChars:]
	}
	l.mu.Lock()
	prov := l.prov
	l.mu.Unlock()
	req := provider.Request{
		Messages: []provider.Message{
			{Role: provider.RoleSystem, Content: strings.TrimSpace(branding.Current().CompactPrompt)},
			{Role: provider.RoleUser, Content: "Summarize this conversation:\n\n" + text},
		},
		Model:     l.cfg.Model,
		MaxTokens: 2048,
	}
	resp, err := prov.Complete(ctx, req, nil)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(resp.Message.Content) == "" {
		return "", fmt.Errorf("empty summary")
	}
	l.recordUsageNoContext(resp.Usage)
	return resp.Message.Content, nil
}

// recordUsageNoContext adds billing usage without touching the context-fill
// measurement (the summary call has a different prompt).
func (l *Loop) recordUsageNoContext(u provider.Usage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.usage = l.usage.Add(u)
}

// estimateTokens approximates token count as total characters / 4. This is a
// pre-flight heuristic; authoritative usage comes from provider responses.
func estimateTokens(msgs []provider.Message) int {
	total := 0
	for _, m := range msgs {
		total += len(m.Content)
		for _, tc := range m.ToolCalls {
			total += len(tc.Name) + len(tc.Arguments)
		}
		total += 16 // per-message overhead
	}
	return total / 4
}

// firstLines returns at most n lines of s, for compact summaries.
func firstLines(s string, n int) string {
	lines := strings.SplitN(s, "\n", n+1)
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n], "\n") + "\n…"
}
