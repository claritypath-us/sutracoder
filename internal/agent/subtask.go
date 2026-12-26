package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"sutracoder/internal/config"
	"sutracoder/internal/provider"
	"sutracoder/internal/tools"
)

// Subtask describes one sub-agent run (the task tool, or a role).
type Subtask struct {
	// Provider answers the sub-agent's turns (usually the session's).
	Provider provider.Provider
	// Config supplies model and sampling; MaxTurns is overridden.
	Config config.Config
	// Limits are the model's context and output bounds.
	Limits Limits
	// Engine holds the sub-agent's tools (tools.NewReadOnlyEngine).
	Engine *tools.Engine
	// SystemPrompt is the sub-agent's full system prompt.
	SystemPrompt string
	// MaxTurns bounds the run.
	MaxTurns int
	// Log receives diagnostics (nil = default logger).
	Log *slog.Logger
	// Progress, when set, is told the name of each tool the sub-agent runs.
	Progress func(tool string)
	// Events, when set, receives every event of the run.
	Events Sink
	// Check, when set, inspects the first answer and returns a correction to
	// send ("" = accept). It is asked once. The default insists on at least
	// one tool call.
	Check func(SubtaskResult) string
}

// SubtaskResult is what a sub-agent produced.
type SubtaskResult struct {
	// Answer is the sub-agent's final message.
	Answer string
	// Usage is the tokens the sub-agent spent (bill it to the parent).
	Usage provider.Usage
	// ToolCalls counts the tools the sub-agent ran.
	ToolCalls int
	// Ran counts finished calls per tool name, leaving out calls that never
	// ran (declined, forbidden, malformed).
	Ran map[string]int
}

// subtaskNudge corrects a sub-agent that answered without using any tool.
const subtaskNudge = "[harness] You answered without reading any file, so that answer is a guess. Use glob, grep_search or read_file now to find the real code, then answer from what you read."

// requireToolUse rejects an answer given without a single tool call: it is a
// guess about code the sub-agent has never seen (small models do this).
func requireToolUse(r SubtaskResult) string {
	if r.ToolCalls == 0 {
		return subtaskNudge
	}
	return ""
}

// RunSubtask runs prompt to completion in a fresh, unpersisted loop and
// returns the final answer. Hitting the turn limit is not an error: the last
// thing the sub-agent said is returned with a note, so the caller can still
// use partial findings.
func RunSubtask(ctx context.Context, st Subtask, prompt string) (SubtaskResult, error) {
	cfg := st.Config
	cfg.MaxTurns = max(st.MaxTurns, 1)
	cfg.MaxTokensBudget = 0
	var (
		res      SubtaskResult
		lastText string
	)
	res.Ran = map[string]int{}
	var mu sync.Mutex // parallel reads report from several goroutines
	sink := func(ev Event) {
		mu.Lock()
		defer mu.Unlock()
		if st.Events != nil {
			st.Events(ev)
		}
		switch ev.Kind {
		case EventToolEnd:
			// Shell commands always carry an exit code once they ran.
			if ev.ToolName != "execute_shell" || ev.Result.ReturnCode != nil {
				res.Ran[ev.ToolName]++
			}
		case EventAssistantText:
			if strings.TrimSpace(ev.Text) != "" {
				lastText = ev.Text
			}
		case EventToolStart:
			res.ToolCalls++
			if st.Progress != nil {
				st.Progress(ev.ToolName)
			}
		}
	}
	loop := New(cfg, st.Provider, st.Engine, nil, st.Log, sink)
	loop.SetLimits(st.Limits)
	err := loop.Start(ctx, st.SystemPrompt, prompt)
	if err == nil && ctx.Err() == nil {
		check := st.Check
		if check == nil {
			check = requireToolUse
		}
		res.Answer = strings.TrimSpace(lastText)
		if nudge := check(res); nudge != "" {
			lastText = ""
			err = loop.Continue(ctx, nudge)
		}
	}
	res.Usage = loop.Stats().Usage
	res.Answer = strings.TrimSpace(lastText)
	var lim ErrLimit
	switch {
	case err == nil:
	case errors.As(err, &lim):
		note := fmt.Sprintf("[sub-agent stopped at its %d-turn limit; findings may be incomplete]", cfg.MaxTurns)
		res.Answer = strings.TrimSpace(res.Answer + "\n\n" + note)
	default:
		return res, err
	}
	if res.Answer == "" {
		res.Answer = "(the sub-agent returned no answer)"
	}
	return res, nil
}
