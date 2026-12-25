package provider

import (
	"context"
	"testing"
)

func TestNoToolSupport(t *testing.T) {
	for _, tc := range []struct {
		code int
		body string
		want bool
	}{
		{400, `{"error":{"message":"Tool calling is not supported for model: mistralai/Mistral-Small-24B-Instruct-2501"}}`, true},
		{400, `{"error":{"message":"registry.ollama.ai/library/gemma:7b does not support tools"}}`, true},
		{404, `{"error":{"message":"No endpoints found that support tool use."}}`, true},
		{400, "`tool calling` is not supported with this model", true},
		{400, `"auto" tool choice requires --enable-auto-tool-choice and --tool-call-parser to be set`, true},
		{500, "tools param requires --jinja flag", true},
		{400, `{"error":"context length exceeded"}`, false},
		{400, `invalid tools[0].function.parameters`, false},
		{401, "this key does not support tools", false},
		{429, "tool calling is not supported on this tier right now", false},
	} {
		if got := (&StatusError{StatusCode: tc.code, Body: tc.body}).NoToolSupport(); got != tc.want {
			t.Errorf("HTTP %d %q: NoToolSupport = %v, want %v", tc.code, tc.body, got, tc.want)
		}
	}
}

func TestAutoToolProviderFallsBackOncePerModel(t *testing.T) {
	refusal := &StatusError{StatusCode: 400, Body: "Tool calling is not supported for model: m"}
	call := ScriptedText(`<tool_call>{"name":"read_file","arguments":{"path":"x"}}</tool_call>`)
	fake := &FakeProvider{Responses: []*Response{call}, Errs: map[int]error{0: refusal}}
	var switched []string
	p := &AutoToolProvider{Inner: fake, OnFallback: func(m string) { switched = append(switched, m) }}
	req := Request{
		Model:    "m",
		Messages: []Message{{Role: RoleUser, Content: "go"}},
		Tools:    []ToolSpec{{Name: "read_file", JSONSchema: map[string]any{"type": "object"}}},
	}
	complete := func() *Response {
		t.Helper()
		resp, err := p.Complete(context.Background(), req, nil)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if resp := complete(); len(resp.Message.ToolCalls) != 1 {
		t.Fatalf("text call not parsed after fallback: %+v", resp)
	}
	fake.Responses = []*Response{ScriptedText("done")}
	complete()
	req.Model = "other"
	complete()

	// native m (refused), text m, text m again, native other.
	var native []bool
	for _, r := range fake.Requests {
		native = append(native, len(r.Tools) > 0)
	}
	if len(native) != 4 || !native[0] || native[1] || native[2] || !native[3] {
		t.Fatalf("native tools per request = %v", native)
	}
	if len(switched) != 1 || switched[0] != "m" {
		t.Fatalf("fallback notices = %v", switched)
	}
}

func TestAutoToolProviderKeepsOtherErrors(t *testing.T) {
	fake := &FakeProvider{
		Responses: []*Response{ScriptedText("x")},
		Errs:      map[int]error{0: &StatusError{StatusCode: 400, Body: "context length exceeded"}},
	}
	p := &AutoToolProvider{Inner: fake}
	_, err := p.Complete(context.Background(), Request{Tools: []ToolSpec{{Name: "a"}}}, nil)
	if err == nil || len(fake.Requests) != 1 {
		t.Fatalf("err=%v requests=%d, want the original error and no resend", err, len(fake.Requests))
	}
}
