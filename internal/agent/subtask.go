package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"sutracoder/internal/config"
	"sutracoder/internal/provider"
	"sutracoder/internal/tools"
)

// Subtask describes one read-only sub-agent run (the task tool).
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
}

// SubtaskResult is what a sub-agent produced.
type SubtaskResult struct {
	// Answer is the sub-agent's final message.
	Answer string
	// Usage is the tokens the sub-agent spent (bill it to the parent).
	Usage provider.Usage
	// ToolCalls counts the tools the sub-agent ran.
	ToolCalls int
}

// subtaskNudge corrects a sub-agent that answered without using any tool.
const subtaskNudge = "[harness] You answered without reading any file, so that answer is a guess. Use glob, grep_search or read_file now to find the real code, then answer from what you read."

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
	sink := func(ev Event) {
		switch ev.Kind {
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
	if err == nil && res.ToolCalls == 0 && ctx.Err() == nil {
		// An answer without a single read is a guess about code the
		// sub-agent has never seen (small models do this). Insist once.
		lastText = ""
		err = loop.Continue(ctx, subtaskNudge)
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
