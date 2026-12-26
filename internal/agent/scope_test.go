package agent

import (
	"context"
	"strings"
	"testing"

	"sutracoder/internal/config"
	"sutracoder/internal/provider"
	"sutracoder/internal/tools"
)

// scopeHistory is a finished first run: a goal, a step with big output, an answer.
func scopeHistory() []provider.Message {
	return []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleUser, Content: "the goal"},
		{Role: provider.RoleAssistant, Content: "let me look", ToolCalls: []provider.ToolCall{{ID: "r", Name: "read_file", Arguments: `{"path":"a"}`}}},
		{Role: provider.RoleTool, ToolCallID: "r", Name: "read_file", Content: bigOutput("old")},
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "d", Name: "complete_goal", Arguments: `{"summary":"first answer"}`}}},
		{Role: provider.RoleTool, ToolCallID: "d", Name: "complete_goal", Content: "status: SUCCESS"},
		{Role: provider.RoleUser, Content: "second question"},
		{Role: provider.RoleAssistant, Content: "second answer"},
	}
}

// contents joins message texts for comparison.
func contents(msgs []provider.Message) string {
	var out []string
	for _, m := range msgs {
		out = append(out, m.Content)
	}
	return strings.Join(out, "|")
}

// TestContextScopes checks what each scope sends, and that the full history
// is back afterwards.
func TestContextScopes(t *testing.T) {
	for scope, want := range map[string]string{
		config.ContextChat: "sys|the goal|first answer|second question|second answer|now",
		config.ContextGoal: "sys|the goal|now",
		config.ContextNone: "sys|now",
	} {
		t.Run(scope, func(t *testing.T) {
			fake := &provider.FakeProvider{Responses: []*provider.Response{provider.ScriptedText("third"), provider.ScriptedText("fourth")}}
			loop := New(testConfig(), fake, tools.NewEngine(t.TempDir()), nil, nil, nil)
			loop.messages = scopeHistory()
			loop.SetContextScope(scope)
			if err := loop.Continue(context.Background(), "now"); err != nil {
				t.Fatal(err)
			}
			if got := contents(fake.Requests[0].Messages); got != want {
				t.Fatalf("sent %q, want %q", got, want)
			}
			full := contents(scopeHistory()) + "|now|third"
			if got := contents(loop.Messages()); got != full {
				t.Fatalf("history not restored: %q", got)
			}
			if loop.Stats().SavedTokens < 500 {
				t.Fatalf("saving not credited: %d", loop.Stats().SavedTokens)
			}
			if got := loop.currentTokens(); got < estimateTokens(loop.messages) {
				t.Fatalf("full size underestimated: %d", got)
			}
			loop.SetContextScope(config.ContextFull)
			if err := loop.Continue(context.Background(), "again"); err != nil {
				t.Fatal(err)
			}
			if got := contents(fake.Requests[1].Messages); got != full+"|again" {
				t.Fatalf("full context lost something: %q", got)
			}
		})
	}
}

// TestCompactionInsideScopeKeepsHiddenHistory: compacting a narrowed run must
// not lose the part that was left out.
func TestCompactionInsideScopeKeepsHiddenHistory(t *testing.T) {
	loop := New(testConfig(), &provider.FakeProvider{Responses: []*provider.Response{provider.ScriptedText("summary")}}, tools.NewEngine(t.TempDir()), nil, nil, nil)
	loop.messages = scopeHistory()
	n := len(loop.messages)
	loop.messages = append(loop.messages, provider.Message{Role: provider.RoleUser, Content: "now"})
	loop.SetContextScope(config.ContextNone)
	loop.beginScope(n)
	for range 10 {
		loop.messages = append(loop.messages, provider.Message{Role: provider.RoleAssistant, Content: "step"})
	}
	if _, _, err := loop.Compact(context.Background()); err != nil {
		t.Fatal(err)
	}
	loop.endScope()
	got := contents(loop.Messages())
	if !strings.HasPrefix(got, contents(scopeHistory())+"|<context_summary>") || strings.Count(got, "sys|") != 1 {
		t.Fatalf("history = %q", got)
	}
}

// TestScopedCompactionSurvivesResume: a session compacted during a narrowed
// run resumes as the live one was.
func TestScopedCompactionSurvivesResume(t *testing.T) {
	st, _ := newTestStore(t)
	fake := &provider.FakeProvider{Responses: []*provider.Response{provider.ScriptedText("one"), provider.ScriptedText("SUMMARY")}}
	loop := New(testConfig(), fake, tools.NewEngine(t.TempDir()), st, nil, nil)
	if err := loop.Start(context.Background(), "sys", "first"); err != nil {
		t.Fatal(err)
	}
	add := func(role, text string) {
		m := provider.Message{Role: role, Content: text}
		loop.messages = append(loop.messages, m)
		loop.persistMessage(m, nil)
	}
	add(provider.RoleUser, "aside")
	loop.SetContextScope(config.ContextNone)
	loop.beginScope(len(loop.messages) - 1)
	for range 10 {
		add(provider.RoleAssistant, "step")
	}
	if _, _, err := loop.Compact(context.Background()); err != nil {
		t.Fatal(err)
	}
	loop.endScope()
	other := New(testConfig(), fake, tools.NewEngine(t.TempDir()), st, nil, nil)
	if err := other.Load(loop.SessionID(), "sys"); err != nil {
		t.Fatal(err)
	}
	if got, want := contents(other.Messages()), contents(loop.Messages()); got != want || !strings.Contains(got, "SUMMARY") {
		t.Fatalf("resumed %q\nlive    %q", got, want)
	}
}
