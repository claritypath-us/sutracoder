package tools

import (
	"context"
	"encoding/json"
	"strings"
)

// TaskRunner runs one read-only sub-agent on prompt and returns its final
// answer. The controller supplies it (it owns the provider and accounting).
type TaskRunner func(ctx context.Context, description, prompt string) (string, error)

// TaskTool implements task(description, prompt): it delegates a focused
// research question to a sub-agent with a fresh context and read-only
// tools. Only the sub-agent's final answer enters the caller's context, so
// broad exploration costs the main conversation a few hundred tokens rather
// than every file read along the way. It is read-only, so several task calls
// in one turn run in parallel.
type TaskTool struct {
	// Run executes the sub-agent.
	Run TaskRunner
}

// Name implements Tool.
func (t *TaskTool) Name() string { return "task" }

// Description implements Tool.
func (t *TaskTool) Description() string {
	return "Delegate a focused, read-only research question to a sub-agent with its own fresh context (it can glob, grep, ls and read, but not edit or run commands). " +
		"Only its final answer is returned to you, so use it for exploration that would otherwise take many reads (\"where is X handled and how?\", \"list every caller of Y\"). " +
		"Give a self-contained prompt with what to find and what to report. Several task calls in one turn run in parallel."
}

// JSONSchema implements Tool.
func (t *TaskTool) JSONSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"description": map[string]any{"type": "string", "description": "3-6 word label shown to the user"},
			"prompt":      map[string]any{"type": "string", "description": "Self-contained question: what to find, where to look, what to report"},
		},
		"required": []string{"prompt"},
	}
}

// Execute implements Tool.
func (t *TaskTool) Execute(ctx context.Context, args json.RawMessage) Result {
	var a struct {
		Description string `json:"description"`
		Prompt      string `json:"prompt"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return failf("invalid arguments", "invalid arguments: %v", err)
	}
	if strings.TrimSpace(a.Prompt) == "" {
		return fail("prompt must not be empty")
	}
	if t.Run == nil {
		return fail("sub-agents are unavailable in this session")
	}
	answer, err := t.Run(ctx, a.Description, a.Prompt)
	if ctx.Err() != nil {
		return Result{Status: StatusInterrupted, Stdout: answer}
	}
	if err != nil {
		res := failf("sub-agent failed", "sub-agent failed: %v", err)
		res.Stdout = answer
		return res
	}
	return Result{Status: StatusSuccess, Stdout: answer}
}
