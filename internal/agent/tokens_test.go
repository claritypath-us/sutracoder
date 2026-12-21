package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sutracoder/internal/provider"
	"sutracoder/internal/tools"
)

// bigOutput is a tool observation large enough to be worth pruning.
func bigOutput(tag string) string {
	return "status: SUCCESS\n" + strings.Repeat(tag+" line of file content\n", 200)
}

// TestPruneKeepsNewestAndStubsOld replaces old tool outputs and old
// write_file contents with stubs while the newest output stays verbatim.
func TestPruneKeepsNewestAndStubsOld(t *testing.T) {
	engine := tools.NewEngine(t.TempDir())
	loop := New(testConfig(), &provider.FakeProvider{}, engine, nil, nil, nil)
	content := strings.Repeat("package x // filler\n", 100)
	writeArgs, _ := json.Marshal(map[string]any{"path": "a.go", "content": content})
	loop.messages = []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleUser, Content: "go"},
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "w", Name: "write_file", Arguments: string(writeArgs)}}},
		{Role: provider.RoleTool, ToolCallID: "w", Name: "write_file", Content: "status: SUCCESS\ncreated a.go"},
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "r1", Name: "read_file", Arguments: `{"path":"old.go"}`}}},
		{Role: provider.RoleTool, ToolCallID: "r1", Name: "read_file", Content: bigOutput("old")},
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "r2", Name: "read_file", Arguments: `{"path":"new.go"}`}}},
		{Role: provider.RoleTool, ToolCallID: "r2", Name: "read_file", Content: bigOutput("new")},
	}
	saved := loop.pruneToolOutputs(len(bigOutput("new")) / 4)
	if saved <= 0 {
		t.Fatal("nothing pruned")
	}
	if got := loop.messages[5].Content; !strings.Contains(got, prunedMarker) || !strings.HasPrefix(got, "status: SUCCESS\n") {
		t.Fatalf("old output not stubbed with status kept: %q", got)
	}
	if loop.messages[7].Content != bigOutput("new") {
		t.Fatal("newest output was pruned")
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(loop.messages[2].ToolCalls[0].Arguments), &args); err != nil {
		t.Fatalf("pruned arguments are not valid JSON: %v", err)
	}
	if c, _ := args["content"].(string); !strings.HasPrefix(c, prunedMarker) || args["path"] != "a.go" {
		t.Fatalf("write_file args not shrunk correctly: %v", args)
	}
	if loop.Stats().SavedTokens != saved {
		t.Fatalf("saved tokens not credited: %d vs %d", loop.Stats().SavedTokens, saved)
	}
	if again := loop.pruneToolOutputs(len(bigOutput("new")) / 4); again != 0 {
		t.Fatalf("second prune re-stubbed stubs: %d", again)
	}
}

// TestManageContextPrunesBeforeSummarizing frees room without a model call
// when pruning is enough.
func TestManageContextPrunesBeforeSummarizing(t *testing.T) {
	engine := tools.NewEngine(t.TempDir())
	fake := &provider.FakeProvider{Responses: []*provider.Response{provider.ScriptedText("summary")}}
	loop := New(testConfig(), fake, engine, nil, nil, nil)
	loop.SetLimits(Limits{ContextLimit: 6000, MaxOutput: 1000})
	loop.messages = []provider.Message{{Role: provider.RoleSystem, Content: "sys"}, {Role: provider.RoleUser, Content: "go"}}
	for i := range 6 {
		id := string(rune('a' + i))
		loop.messages = append(loop.messages,
			provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: id, Name: "read_file", Arguments: `{}`}}},
			provider.Message{Role: provider.RoleTool, ToolCallID: id, Name: "read_file", Content: bigOutput(id)})
	}
	if err := loop.manageContext(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if len(fake.Requests) != 0 {
		t.Fatalf("summarizer called although pruning sufficed (%d requests)", len(fake.Requests))
	}
	if loop.currentTokens() > int(float64(loop.promptBudget())*contextFillRatio()) {
		t.Fatalf("still over the compaction threshold after pruning: %d", loop.currentTokens())
	}
}

// TestCompactionSurvivesResume rebuilds a compacted session as the model
// saw it: system, summary, kept tail, then later turns — not the full
// original history.
func TestCompactionSurvivesResume(t *testing.T) {
	st, _ := newTestStore(t)
	engine := tools.NewEngine(t.TempDir())
	var responses []*provider.Response
	for range 5 {
		responses = append(responses, provider.ScriptedText("answer"))
	}
	fake := &provider.FakeProvider{Responses: responses}
	loop := New(testConfig(), fake, engine, st, nil, nil)
	if err := loop.Start(context.Background(), "sys", "first"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"second", "third", "fourth"} {
		if err := loop.Continue(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	fake.Responses = []*provider.Response{provider.ScriptedText("SUMMARY")}
	if _, _, err := loop.Compact(context.Background()); err != nil {
		t.Fatal(err)
	}
	live := loop.Messages()

	other := New(testConfig(), fake, tools.NewEngine(t.TempDir()), st, nil, nil)
	if err := other.Load(loop.SessionID(), "sys"); err != nil {
		t.Fatal(err)
	}
	got := other.Messages()
	if len(got) != len(live) {
		t.Fatalf("resumed %d messages, live had %d:\n%+v", len(got), len(live), got)
	}
	for i := range live {
		if got[i].Role != live[i].Role || got[i].Content != live[i].Content {
			t.Fatalf("message %d differs: %q/%q vs %q/%q", i, got[i].Role, got[i].Content, live[i].Role, live[i].Content)
		}
	}
	if !strings.Contains(got[1].Content, "SUMMARY") {
		t.Fatalf("summary not second: %q", got[1].Content)
	}
	if other.Turn() != loop.Turn() {
		t.Fatalf("replayed tail double-counted calls: %d vs %d", other.Turn(), loop.Turn())
	}
}

// TestSubtaskReturnsFinalAnswer runs a read-only sub-agent that reads a
// file, and bills its usage.
func TestSubtaskReturnsFinalAnswer(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	read := provider.ScriptedToolCall("r", "read_file", map[string]any{"path": "a.txt"})
	read.Usage = provider.Usage{PromptTokens: 100, CompletionTokens: 10}
	answer := provider.ScriptedText("a.txt:1 says hello")
	answer.Usage = provider.Usage{PromptTokens: 120, CompletionTokens: 8}
	fake := &provider.FakeProvider{Responses: []*provider.Response{read, answer}}
	res, err := RunSubtask(context.Background(), Subtask{
		Provider: fake, Config: testConfig(), Engine: tools.NewReadOnlyEngine(dir, 0),
		SystemPrompt: "research", MaxTurns: 5,
	}, "what does a.txt say?")
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "a.txt:1 says hello" || res.ToolCalls != 1 {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage.PromptTokens != 220 || res.Usage.CompletionTokens != 18 {
		t.Fatalf("usage = %+v", res.Usage)
	}
	for _, spec := range fake.Requests[0].Tools {
		if spec.Name == "write_file" || spec.Name == "execute_shell" || spec.Name == "task" {
			t.Fatalf("sub-agent was offered mutating tool %s", spec.Name)
		}
	}
}

// TestSubtaskTurnLimitReturnsPartial reports partial findings at the limit.
func TestSubtaskTurnLimitReturnsPartial(t *testing.T) {
	step := provider.ScriptedToolCall("g", "glob", map[string]any{"pattern": "*"})
	step.Message.Content = "looking around"
	fake := &provider.FakeProvider{Responses: []*provider.Response{step}}
	res, err := RunSubtask(context.Background(), Subtask{
		Provider: fake, Config: testConfig(), Engine: tools.NewReadOnlyEngine(t.TempDir(), 0),
		SystemPrompt: "research", MaxTurns: 2,
	}, "find it")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Answer, "looking around") || !strings.Contains(res.Answer, "2-turn limit") {
		t.Fatalf("answer = %q", res.Answer)
	}
}

// TestSubtaskNudgesToolLessAnswer insists once when a sub-agent answers
// without reading anything, and returns the grounded answer.
func TestSubtaskNudgesToolLessAnswer(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &provider.FakeProvider{Responses: []*provider.Response{
		provider.ScriptedText("it probably says goodbye"),
		provider.ScriptedToolCall("r", "read_file", map[string]any{"path": "a.txt"}),
		provider.ScriptedText("a.txt:1 says hello"),
	}}
	res, err := RunSubtask(context.Background(), Subtask{
		Provider: fake, Config: testConfig(), Engine: tools.NewReadOnlyEngine(dir, 0),
		SystemPrompt: "research", MaxTurns: 5,
	}, "what does a.txt say?")
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "a.txt:1 says hello" {
		t.Fatalf("answer = %q", res.Answer)
	}
	if last := fake.Requests[1].Messages; !strings.Contains(last[len(last)-1].Content, "without reading") {
		t.Fatal("no nudge sent")
	}
}
