package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRereadUnchangedIsSkipped answers an identical re-read of an unchanged
// file with a short note, and reads in full again after a change or
// ForgetReads.
func TestRereadUnchangedIsSkipped(t *testing.T) {
	e := newTestEngine(t)
	path := filepath.Join(e.Root, "a.go")
	if err := os.WriteFile(path, []byte(strings.Repeat("line\n", 50)), 0o644); err != nil {
		t.Fatal(err)
	}
	first := mustRun(t, e, "read_file", map[string]any{"path": "a.go"})
	if !strings.HasPrefix(first.Stdout, "1\tline\n") {
		t.Fatalf("first read = %q", first.Stdout[:20])
	}
	second := mustRun(t, e, "read_file", map[string]any{"path": "a.go", "start_line": 10, "end_line": 20})
	if !strings.Contains(second.Stdout, "unchanged") || e.ReadSavings() == 0 {
		t.Fatalf("sub-range re-read not skipped: %q", second.Stdout)
	}

	if r := mustRun(t, e, "edit_file", map[string]any{"path": "a.go", "search_block": "line\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\nline\n", "replace_block": "changed\n"}); r.Status != StatusSuccess {
		t.Fatalf("edit failed: %+v", r)
	}
	if third := mustRun(t, e, "read_file", map[string]any{"path": "a.go"}); !strings.Contains(third.Stdout, "changed") {
		t.Fatalf("read after edit was skipped: %q", third.Stdout)
	}
	e.ForgetReads()
	if fourth := mustRun(t, e, "read_file", map[string]any{"path": "a.go"}); strings.Contains(fourth.Stdout, "unchanged") {
		t.Fatalf("read after ForgetReads was skipped: %q", fourth.Stdout)
	}
}

// TestEditToleratesTrailingWhitespace applies a block that differs from the
// file only in trailing spaces, and reports the actual text on a miss.
func TestEditToleratesTrailingWhitespace(t *testing.T) {
	e := newTestEngine(t)
	path := filepath.Join(e.Root, "b.go")
	if err := os.WriteFile(path, []byte("func a() {   \n\treturn 1\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := mustRun(t, e, "edit_file", map[string]any{"path": "b.go", "search_block": "func a() {\n\treturn 1", "replace_block": "func a() {\n\treturn 2"})
	if res.Status != StatusSuccess {
		t.Fatalf("trailing-space edit failed: %+v", res)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "func a() {\n\treturn 2\n}\n" {
		t.Fatalf("file = %q", data)
	}
	miss := mustRun(t, e, "edit_file", map[string]any{"path": "b.go", "search_block": "func a() {\n\treturn 3", "replace_block": "x"})
	if miss.Status != StatusFailure || !strings.Contains(miss.Stderr, "actual text there:") || !strings.Contains(miss.Stderr, "2\t\treturn 2") {
		t.Fatalf("miss hint lacks the actual text: %q", miss.Stderr)
	}
}

// TestPlanEchoIsCompact keeps the update_plan observation to counts.
func TestPlanEchoIsCompact(t *testing.T) {
	e := newTestEngine(t)
	res := mustRun(t, e, "update_plan", map[string]any{"items": []map[string]any{
		{"text": "a long first step description", "status": "done"},
		{"text": "second", "status": "in_progress"},
		{"text": "third", "status": "pending"},
	}})
	if res.Stdout != "plan updated: 3 items (1 done, 1 in_progress, 1 pending)" {
		t.Fatalf("plan echo = %q", res.Stdout)
	}
}

// TestReadOnlyEngineAndTaskTool checks the sub-agent tool set and the task
// tool's argument handling.
func TestReadOnlyEngineAndTaskTool(t *testing.T) {
	ro := NewReadOnlyEngine(t.TempDir(), 0)
	for _, n := range ro.Names() {
		if !IsReadOnly(n) {
			t.Fatalf("read-only engine offers %s", n)
		}
	}
	e := newTestEngine(t)
	e.Register(&TaskTool{Run: func(_ context.Context, desc, prompt string) (string, error) {
		return desc + ": " + prompt, nil
	}})
	if r := mustRun(t, e, "task", map[string]any{"description": "find x", "prompt": "where is x?"}); r.Status != StatusSuccess || r.Stdout != "find x: where is x?" {
		t.Fatalf("task = %+v", r)
	}
	if r := mustRun(t, e, "task", map[string]any{"prompt": " "}); r.Status != StatusFailure {
		t.Fatalf("empty prompt accepted: %+v", r)
	}
}

// TestStringifiedArgsAreCoerced accepts "true" / "12" for boolean and
// integer parameters instead of failing the call.
func TestStringifiedArgsAreCoerced(t *testing.T) {
	e := newTestEngine(t)
	if err := os.WriteFile(filepath.Join(e.Root, "c.go"), []byte("a\na\nb\nc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := mustRun(t, e, "edit_file", map[string]any{"path": "c.go", "search_block": "a", "replace_block": "z", "replace_all": "true"})
	if r.Status != StatusSuccess || !strings.Contains(r.Stdout, "2 replacements") {
		t.Fatalf("stringified bool not coerced: %+v", r)
	}
	r = mustRun(t, e, "read_file", map[string]any{"path": "c.go", "start_line": "3", "end_line": "3"})
	if r.Status != StatusSuccess || !strings.HasPrefix(r.Stdout, "3\tb\n") {
		t.Fatalf("stringified ints not coerced: %+v", r)
	}
	if got := coerceArgs(map[string]any{"properties": map[string]any{"n": map[string]any{"type": "integer"}}}, json.RawMessage(`{"n":"many"}`)); string(got) != `{"n":"many"}` {
		t.Fatalf("unrepairable value changed: %s", got)
	}
}
