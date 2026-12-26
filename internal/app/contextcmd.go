package app

import (
	"fmt"
	"slices"
	"strings"

	"sutracoder/internal/config"
)

// scopeHelp says what each context scope sends.
var scopeHelp = map[string]string{
	config.ContextFull: "everything",
	config.ContextChat: "your messages and the final answers, no tool output",
	config.ContextGoal: "only the session's first message",
	config.ContextNone: "nothing earlier",
}

// cmdContext shows what fills the context, sets how much of it later messages
// send, or sends one message with less.
func (a *App) cmdContext(args []string, raw string) (string, bool) {
	if len(args) == 0 {
		return a.contextText(), false
	}
	scope := strings.ToLower(args[0])
	if !slices.Contains(config.ContextScopes, scope) {
		return "usage: /context [full|chat|goal|none] [message] — with a message it applies to that message only", false
	}
	if message := strings.TrimSpace(strings.TrimSpace(raw)[len(args[0]):]); message != "" {
		a.submit(message, scope)
		return "", false
	}
	a.mu.Lock()
	a.cfg.ContextScope = scope
	a.mu.Unlock()
	return fmt.Sprintf("context %s: each message is now sent with %s. Nothing is deleted; /context full brings it all back", scope, scopeHelp[scope]), false
}

// contextText renders the size of the conversation by kind.
func (a *App) contextText() string {
	a.mu.Lock()
	current := firstNonBlank(a.cfg.ContextScope, config.ContextFull)
	a.mu.Unlock()
	var b strings.Builder
	loop := a.currentLoop()
	active := loop != nil && loop.Active()
	next := map[string]int{}
	if active {
		p := loop.ContextParts()
		next = p.Next
		b.WriteString("this conversation (estimated tokens; each model call sends it again)\n")
		for _, row := range []struct {
			name string
			n    int
		}{{"instructions and tools", p.Fixed}, {"your messages", p.User}, {"answers", p.Answers}, {"tool calls and output", p.Tools}} {
			fmt.Fprintf(&b, "  %-24s %s\n", row.name, kTokens(row.n))
		}
	}
	b.WriteString("earlier conversation sent with each message\n")
	for _, s := range config.ContextScopes {
		mark, size := " ", ""
		if s == current {
			mark = "●"
		}
		if active {
			size = "~" + kTokens(next[s])
		}
		fmt.Fprintf(&b, "  %s %-5s %-8s %s\n", mark, s, size, scopeHelp[s])
	}
	b.WriteString("/context <scope> sets it · /context <scope> <message> uses it for one message · /new starts over")
	return b.String()
}
