package agent

import (
	"encoding/json"
	"math"
	"strings"

	"sutracoder/internal/config"
	"sutracoder/internal/provider"
)

// scopedRun holds what a run with a narrowed context left out. The loop works
// on a short message list meanwhile; endScope puts the full history back.
type scopedRun struct {
	// hidden is the full conversation before the run's message.
	hidden []provider.Message
	// start is where the run's own messages begin in l.messages.
	start int
	// compacted marks that the short list was summarized during the run.
	compacted bool
}

// SetContextScope chooses how much earlier conversation the next runs send
// (config.Context*). Call only while idle.
func (l *Loop) SetContextScope(scope string) { l.scope = scope }

// beginScope narrows the conversation for a run whose message is at index i.
// It returns the estimated tokens left out.
func (l *Loop) beginScope(i int) int {
	if l.scope == "" || l.scope == config.ContextFull || i <= 1 || i >= len(l.messages) {
		return 0
	}
	before := estimateTokens(l.messages)
	hidden := append([]provider.Message(nil), l.messages[:i]...)
	short := append([]provider.Message{l.messages[0]}, narrow(l.messages[1:i], l.scope)...)
	l.scoped = &scopedRun{hidden: hidden, start: len(short)}
	l.messages = append(short, l.messages[i:]...)
	l.resetMeasurement()
	// Files read earlier are out of view: a re-read must be answered in full.
	l.engine.ForgetReads()
	saved := max(before-estimateTokens(l.messages), 0)
	l.mu.Lock()
	l.savedTokens += saved
	l.mu.Unlock()
	return saved
}

// endScope restores the full conversation, followed by what the run added.
func (l *Loop) endScope() {
	s := l.scoped
	if s == nil {
		return
	}
	l.scoped = nil
	l.messages = append(s.hidden, l.messages[s.start:]...)
	// The measured size was that of the short list: keep it for display, but
	// never use it to judge the full one.
	l.mu.Lock()
	l.estimateBase = math.MaxInt
	l.mu.Unlock()
	if s.compacted {
		// The store must rebuild this list, not the unsummarized one.
		l.persistCompaction(nil, l.messages[1:])
	}
}

// narrow returns the part of earlier messages a scope still sends.
func narrow(msgs []provider.Message, scope string) []provider.Message {
	var out []provider.Message
	for _, m := range msgs {
		switch m.Role {
		case provider.RoleUser:
			if strings.HasPrefix(m.Content, "[harness]") {
				continue
			}
			if scope == config.ContextGoal {
				return []provider.Message{m}
			}
			if scope == config.ContextChat {
				out = append(out, m)
			}
		case provider.RoleAssistant:
			if scope != config.ContextChat {
				continue
			}
			if text := finalAnswer(m); text != "" {
				out = append(out, provider.Message{Role: provider.RoleAssistant, Content: text})
			}
		}
	}
	return out
}

// finalAnswer returns the text of a message that ended a run ("" for a step
// on the way: its text only announces the tool calls).
func finalAnswer(m provider.Message) string {
	if len(m.ToolCalls) == 0 {
		return strings.TrimSpace(m.Content)
	}
	for _, tc := range m.ToolCalls {
		if tc.Name == "complete_goal" {
			var args struct {
				Summary string `json:"summary"`
			}
			_ = json.Unmarshal([]byte(tc.Arguments), &args)
			return strings.TrimSpace(m.Content + "\n" + args.Summary)
		}
	}
	return ""
}

// ContextParts estimates, in tokens, what the conversation consists of.
type ContextParts struct {
	// Fixed is the system prompt and the tool definitions, sent every time.
	Fixed int
	// User is your messages with attached files; Answers the final replies.
	User, Answers int
	// Tools is tool calls and their output, with the text announcing them.
	Tools int
	// Next is the earlier conversation the next message sends, per scope.
	Next map[string]int
}

// ContextParts measures the conversation (idle only).
func (l *Loop) ContextParts() ContextParts {
	p := ContextParts{Next: map[string]int{}}
	if len(l.messages) == 0 {
		return p
	}
	p.Fixed = estimateTokens(l.messages[:1])
	for _, s := range toolSpecs(l.engine) {
		p.Fixed += (len(s.Name) + len(s.Description) + len(s.JSONSchema)) / 4
	}
	rest := l.messages[1:]
	for _, m := range rest {
		n := estimateTokens([]provider.Message{m})
		switch {
		case m.Role == provider.RoleUser:
			p.User += n
		case m.Role == provider.RoleAssistant && len(m.ToolCalls) == 0:
			p.Answers += n
		default:
			p.Tools += n
		}
	}
	for _, s := range config.ContextScopes {
		if s == config.ContextFull {
			p.Next[s] = estimateTokens(rest)
		} else {
			p.Next[s] = estimateTokens(narrow(rest, s))
		}
	}
	return p
}
