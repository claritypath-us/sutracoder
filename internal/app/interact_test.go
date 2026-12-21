package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"sutracoder/internal/agent"
	"sutracoder/internal/config"
)

// fakeAPI is an OpenAI-compatible endpoint that requires "Bearer want" (when
// want is set) and answers each chat request with reply(request).
type fakeAPI struct {
	srv      *httptest.Server
	needsKey bool
	mu       sync.Mutex
	chats    []map[string]any
}

func newFakeAPI(t *testing.T, want string, reply func(req map[string]any) string) *fakeAPI {
	t.Helper()
	f := &fakeAPI{needsKey: want != ""}
	authorized := func(w http.ResponseWriter, r *http.Request) bool {
		if want != "" && r.Header.Get("Authorization") != "Bearer "+want {
			http.Error(w, `{"error":"invalid api key"}`, http.StatusUnauthorized)
			return false
		}
		return true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if authorized(w, r) {
			_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
		}
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.chats = append(f.chats, req)
		f.mu.Unlock()
		text, _ := json.Marshal(reply(req))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":`+string(text)+`},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":5}}`+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// requests returns the chat requests received so far.
func (f *fakeAPI) requests() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.chats...)
}

// lastUser returns the content of the last user message of a chat request.
func lastUser(req map[string]any) string {
	msgs, _ := req["messages"].([]any)
	for i := len(msgs) - 1; i >= 0; i-- {
		if m, _ := msgs[i].(map[string]any); m["role"] == "user" {
			s, _ := m["content"].(string)
			return s
		}
	}
	return ""
}

// interactiveApp builds a TUI-mode App whose "myapi" provider points at api.
func interactiveApp(t *testing.T, api *fakeAPI) *App {
	t.Helper()
	cfg := isolatedConfig(t)
	t.Setenv("MYAPI_KEY", "")
	cfg.Provider = "myapi"
	cfg.Model = "m1"
	// A keyless fake is a local endpoint (no key needed); one that checks a
	// key is a remote provider.
	cfg.Providers = map[string]config.ProviderConfig{"myapi": {BaseURL: api.srv.URL + "/v1", APIKeyEnv: "MYAPI_KEY", Local: !api.needsKey}}
	return New(cfg, nil, nil, Options{SystemPrompt: "sys"})
}

// answerPrompts consumes events until the run ends, answering each prompt
// with answer(prompt).
func answerPrompts(t *testing.T, a *App, answer func(p *agent.Prompt) agent.PromptReply) []agent.Event {
	t.Helper()
	var seen []agent.Event
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ev := <-a.Events():
			seen = append(seen, ev)
			if ev.Kind == agent.EventPrompt {
				ev.Prompt.Reply <- answer(ev.Prompt)
			}
			if ev.Kind == agent.EventRunEnd {
				return seen
			}
		case <-deadline:
			t.Fatalf("timed out; events: %+v", seen)
		}
	}
}

// systemText joins the EventSystem lines seen.
func systemText(evs []agent.Event) string {
	var b strings.Builder
	for _, ev := range evs {
		if ev.Kind == agent.EventSystem {
			b.WriteString(ev.Text + "\n")
		}
		if ev.Kind == agent.EventError && ev.Err != nil {
			b.WriteString("error: " + ev.Err.Error() + "\n")
		}
	}
	return b.String()
}

// TestConnectPromptsForMissingKeyAndSaves asks for a missing key, rejects a
// wrong one, saves the right one owner-only, and resolves it next time.
func TestConnectPromptsForMissingKeyAndSaves(t *testing.T) {
	api := newFakeAPI(t, "good-key", func(map[string]any) string { return "ok" })
	a := interactiveApp(t, api)

	a.HandleCommand("/connect myapi")
	evs := answerPrompts(t, a, func(p *agent.Prompt) agent.PromptReply {
		if !p.Secret {
			t.Fatalf("expected a secret prompt, got %+v", p)
		}
		return agent.PromptReply{Value: "bad-key", OK: true}
	})
	if a.Connected() || !strings.Contains(systemText(evs), "rejected that key") {
		t.Fatalf("bad key accepted: %s", systemText(evs))
	}
	if _, ok := a.creds.Get("myapi"); ok {
		t.Fatal("rejected key was saved")
	}

	a.HandleCommand("/connect myapi")
	evs = answerPrompts(t, a, func(*agent.Prompt) agent.PromptReply { return agent.PromptReply{Value: "good-key", OK: true} })
	if !a.Connected() {
		t.Fatalf("not connected: %s", systemText(evs))
	}
	if strings.Contains(systemText(evs), "good-key") {
		t.Fatal("the key was echoed to the transcript")
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(a.creds.Path)
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("credentials file mode: %v %v", st, err)
		}
	}
	spec, pc, _ := a.resolveSpec("myapi")
	if _, src, err := a.resolveKey(context.Background(), spec, pc); err != nil || src.Kind != "saved" {
		t.Fatalf("saved key not resolved: %v %+v", err, src)
	}
	t.Setenv("MYAPI_KEY", "env-key")
	if _, src, _ := a.resolveKey(context.Background(), spec, pc); src.Kind != "env" {
		t.Fatalf("env must win over a saved key, got %+v", src)
	}
	if out, _ := a.HandleCommand("/logout myapi"); !strings.Contains(out, "removed") {
		t.Fatalf("logout = %q", out)
	}
}

// TestConnectPickerOffersProviders shows the picker for a bare /connect and
// treats esc as cancel.
func TestConnectPickerOffersProviders(t *testing.T) {
	api := newFakeAPI(t, "", func(map[string]any) string { return "ok" })
	a := interactiveApp(t, api)
	a.HandleCommand("/connect")
	var offered []string
	evs := answerPrompts(t, a, func(p *agent.Prompt) agent.PromptReply {
		for _, o := range p.Options {
			offered = append(offered, o.Value)
		}
		return agent.PromptReply{OK: false}
	})
	joined := strings.Join(offered, ",")
	if !strings.Contains(joined, "llamacpp") || !strings.Contains(joined, "myapi") {
		t.Fatalf("picker options = %s", joined)
	}
	if !strings.Contains(systemText(evs), "cancelled") || a.Connected() {
		t.Fatalf("cancel did not cancel: %s", systemText(evs))
	}

	a.HandleCommand("/connect")
	answerPrompts(t, a, func(p *agent.Prompt) agent.PromptReply {
		if len(p.Options) == 0 {
			t.Fatalf("unexpected prompt %+v", p)
		}
		return agent.PromptReply{Value: "myapi", OK: true}
	})
	if !a.Connected() || a.Provider() != "myapi" {
		t.Fatalf("picker choice not connected: %s %v", a.Provider(), a.Connected())
	}
}

// TestQueueRunsGoalsInOrder starts the next queued goal when a run ends.
func TestQueueRunsGoalsInOrder(t *testing.T) {
	api := newFakeAPI(t, "", func(map[string]any) string { return "done" })
	a := interactiveApp(t, api)
	a.mu.Lock()
	a.queue = []string{"second goal"}
	a.mu.Unlock()
	a.Submit("first goal")
	answerPrompts(t, a, func(*agent.Prompt) agent.PromptReply { return agent.PromptReply{} })
	answerPrompts(t, a, func(*agent.Prompt) agent.PromptReply { return agent.PromptReply{} })
	reqs := api.requests()
	if len(reqs) != 2 || lastUser(reqs[0]) != "first goal" || lastUser(reqs[1]) != "second goal" {
		t.Fatalf("queued goal did not run second: %d requests", len(reqs))
	}
	if out, _ := a.HandleCommand("/queue"); !strings.Contains(out, "empty") {
		t.Fatalf("queue not drained: %q", out)
	}
}

// TestOptimizerShortensLongPrompts sends the rewritten prompt to the agent
// and credits the saving.
func TestOptimizerShortensLongPrompts(t *testing.T) {
	api := newFakeAPI(t, "", func(req map[string]any) string {
		if _, hasTools := req["tools"]; !hasTools {
			return "Fix the off-by-one in @calc.go."
		}
		return "fixed"
	})
	a := interactiveApp(t, api)
	_ = os.WriteFile(a.Workspace()+"/calc.go", []byte("package calc\n"), 0o644)
	a.HandleCommand("/optimize on")
	long := "Hi there! So, I was wondering if you could please maybe take a look at @calc.go, because I think, " +
		strings.Repeat("honestly and truly, ", 30) + "there is an off-by-one error somewhere in it. Thanks so much!"
	a.Submit(long)
	answerPrompts(t, a, func(*agent.Prompt) agent.PromptReply { return agent.PromptReply{} })
	reqs := api.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d", len(reqs))
	}
	sent := lastUser(reqs[1])
	if !strings.HasPrefix(sent, "Fix the off-by-one in @calc.go.") || !strings.Contains(sent, `<file path="calc.go">`) {
		t.Fatalf("agent got %q", sent)
	}
	if a.Status().SavedTokens <= 0 {
		t.Fatal("optimizer saving not credited")
	}
}

// TestKeepsVerbatim rejects rewrites that drop mentions or code blocks.
func TestKeepsVerbatim(t *testing.T) {
	orig := "please fix @a.go\n```\nx := 1\n```\nthanks"
	if !keepsVerbatim(orig, "Fix @a.go:\n```\nx := 1\n```") {
		t.Fatal("faithful rewrite rejected")
	}
	if keepsVerbatim(orig, "Fix a.go: x := 1") || keepsVerbatim(orig, "Fix @a.go") {
		t.Fatal("lossy rewrite accepted")
	}
}
