package app

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sutracoder/internal/agent"
	"sutracoder/internal/config"
)

// chatReply is one scripted model reply: text, or a single tool call.
type chatReply struct {
	text, tool string
	args       map[string]any
}

// chatSeen is one request the scripted server received.
type chatSeen struct {
	role, model, system, all string
	tools                    []string
}

// scriptedServer answers chat requests per role: the role is recognized by
// the opening of its system prompt, and each role has its own reply list (the
// last reply repeats).
type scriptedServer struct {
	*httptest.Server
	mu      sync.Mutex
	replies map[string][]chatReply
	seen    []chatSeen
}

func newScriptedServer(t *testing.T, replies map[string][]chatReply) *scriptedServer {
	t.Helper()
	s := &scriptedServer{replies: replies}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = io.WriteString(w, `{"data":[{"id":"m"}]}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		seen := chatSeen{role: "session", model: req.Model, system: req.Messages[0].Content}
		for _, m := range req.Messages {
			seen.all += m.Content + "\n"
		}
		for _, tl := range req.Tools {
			seen.tools = append(seen.tools, tl.Function.Name)
		}
		for role, opening := range map[string]string{
			"coder": "You are the coder", "tester": "You are the tester", "documenter": "You are the documenter",
			"reviewer": "You are a code reviewer", "optimizer": "You rewrite a developer's request",
		} {
			if strings.HasPrefix(seen.system, opening) {
				seen.role = role
			}
		}
		s.mu.Lock()
		s.seen = append(s.seen, seen)
		list := s.replies[seen.role]
		reply := chatReply{text: "ok"}
		if len(list) > 0 {
			reply = list[0]
			if len(list) > 1 {
				s.replies[seen.role] = list[1:]
			}
		}
		s.mu.Unlock()
		delta := map[string]any{"content": reply.text}
		if reply.tool != "" {
			args, _ := json.Marshal(reply.args)
			delta["tool_calls"] = []any{map[string]any{"index": 0, "id": "c1", "function": map[string]any{"name": reply.tool, "arguments": string(args)}}}
		}
		chunk, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"delta": delta}},
			"usage":   map[string]any{"prompt_tokens": 100, "completion_tokens": 10},
		})
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+string(chunk)+"\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(s.Close)
	return s
}

// roles returns the sequence of roles that called, without repeats in a row.
func (s *scriptedServer) roles() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, r := range s.seen {
		if len(out) == 0 || out[len(out)-1] != r.role {
			out = append(out, r.role)
		}
	}
	return strings.Join(out, " ")
}

// requests returns what role was sent.
func (s *scriptedServer) requests(role string) []chatSeen {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []chatSeen
	for _, r := range s.seen {
		if r.role == role {
			out = append(out, r)
		}
	}
	return out
}

// teamApp builds an App whose session runs on model "m" of srv.
func teamApp(t *testing.T, srv *scriptedServer, tweak func(*config.Config)) *App {
	t.Helper()
	cfg := isolatedConfig(t)
	t.Setenv("HOSTED_TEST_KEY", "k")
	cfg.Provider, cfg.Model = "hosted", "m"
	cfg.Providers = map[string]config.ProviderConfig{"hosted": {BaseURL: srv.URL + "/v1", APIKey: "env:HOSTED_TEST_KEY"}}
	if tweak != nil {
		tweak(&cfg)
	}
	return New(cfg, nil, nil, Options{SystemPrompt: "You are the session", Headless: true})
}

// runCommand runs a slash command to its end, returning its notices.
func runCommand(t *testing.T, a *App, line string) (string, error) {
	t.Helper()
	if out, _ := a.HandleCommand(line); out != "" {
		t.Fatalf("%s: %s", line, out)
	}
	var notices strings.Builder
	var err error
	for _, ev := range waitRunEnd(t, a) {
		switch ev.Kind {
		case agent.EventSystem:
			notices.WriteString(ev.Text + "\n")
		case agent.EventRunEnd:
			err = ev.Err
		}
	}
	return notices.String(), err
}

func write(path, content string) chatReply {
	return chatReply{tool: "write_file", args: map[string]any{"path": path, "content": content}}
}

func shell(command string) chatReply {
	return chatReply{tool: "execute_shell", args: map[string]any{"command": command}}
}

// TestTeamFixesWhatTheTesterFinds drives the whole flow: a buggy change, a
// tester that finds it and may not touch the code, a fix, a pass, and docs.
func TestTeamFixesWhatTheTesterFinds(t *testing.T) {
	srv := newScriptedServer(t, map[string][]chatReply{
		"coder": {
			write("add.sh", "echo $(($1 - $2))\n"), {text: "Wrote add.sh."},
			write("add.sh", "echo $(($1 + $2))\n"), {text: "Fixed the operator."},
		},
		"tester": {
			write("add.sh", "echo 5\n"), // not allowed
			write("tests/add_test.sh", "test \"$(sh add.sh 2 3)\" = 5\n"),
			shell("sh tests/add_test.sh"),
			{text: "2 3 gave -1\nVERDICT: FAIL"},
			shell("sh tests/add_test.sh"),
			{text: "**VERDICT: PASS**"},
		},
		"reviewer":   {{tool: "read_file", args: map[string]any{"path": "add.sh"}}, {text: "Fine.\nVERDICT: PASS"}},
		"documenter": {write("README.md", "# add\n"), {text: "Documented."}},
	})
	a := teamApp(t, srv, func(c *config.Config) {
		c.Roles = map[string]config.RoleConfig{"tester": {Model: "hosted/other"}}
	})
	notices, err := runCommand(t, a, "/team write add.sh that adds two numbers")
	if err != nil {
		t.Fatalf("team failed: %v\n%s", err, notices)
	}
	if got := srv.roles(); got != "coder tester coder tester reviewer documenter" {
		t.Fatalf("order = %s", got)
	}
	read := func(p string) string {
		b, _ := os.ReadFile(filepath.Join(a.Workspace(), p))
		return string(b)
	}
	if read("add.sh") != "echo $(($1 + $2))\n" || read("tests/add_test.sh") == "" || read("README.md") != "# add\n" {
		t.Fatalf("workspace wrong: add.sh=%q", read("add.sh"))
	}
	tests := srv.requests("tester")
	if !strings.Contains(tests[1].all, "your role may not change add.sh") {
		t.Fatalf("tester was not stopped from editing the code: %s", tests[1].all)
	}
	if tests[0].model != "other" || srv.requests("coder")[0].model != "m" {
		t.Fatalf("models: tester=%s", tests[0].model)
	}
	if strings.Contains(tests[0].all, "You are the coder") || !strings.Contains(tests[0].all, "Files changed so far:\nadd.sh") {
		t.Fatalf("tester brief: %s", tests[0].all)
	}
	if fix := srv.requests("coder")[2]; !strings.Contains(fix.all, "2 3 gave -1") {
		t.Fatalf("coder did not get the report: %s", fix.all)
	}
	if doc := srv.requests("documenter")[0]; strings.Contains(strings.Join(doc.tools, " "), "execute_shell") {
		t.Fatalf("documenter has a shell: %v", doc.tools)
	}
	if !strings.Contains(notices, "tester and reviewer passed it (round 2)") || !strings.Contains(notices, "changed  README.md, add.sh, tests/add_test.sh") {
		t.Fatalf("report: %s", notices)
	}
	if s := a.Status(); s.Usage.PromptTokens != 1400 {
		t.Fatalf("usage not billed to the session: %+v", s.Usage)
	}

	// The result reaches the session's next message, and /undo reverts every
	// role's edits together.
	a.Submit("thanks")
	waitRunEnd(t, a)
	if next := srv.requests("session"); len(next) != 1 || !strings.Contains(next[0].all, "<team_result>") {
		t.Fatalf("team result not attached: %+v", next)
	}
	if _, restored, err := a.engine.Undo(); err != nil || len(restored) != 3 || read("add.sh") != "" {
		t.Fatalf("undo: %v %v", restored, err)
	}
}

// TestTeamDoesNotPassWithoutEvidence covers the ways a run must not succeed.
func TestTeamDoesNotPassWithoutEvidence(t *testing.T) {
	coder := []chatReply{write("a.txt", "x"), {text: "done"}}
	for name, tc := range map[string]struct {
		coder, tester []chatReply
		tweak         func(*config.Config)
		want, roles   string
	}{
		"pass without running anything": {coder, []chatReply{{text: "Looks good.\nVERDICT: PASS"}}, nil, "ran no tests", "coder tester"},
		"no verdict":                    {coder, []chatReply{shell("true"), {text: "Seems fine."}}, nil, "no verdict", "coder tester"},
		"still failing": {coder, []chatReply{shell("true"), {text: "VERDICT: FAIL"}}, func(c *config.Config) { c.Team.MaxRounds = 1 },
			"still finds defects after 1", "coder tester"},
		"no change": {[]chatReply{{tool: "ls_recursive", args: map[string]any{}}, {text: "nothing to do"}}, nil, nil, "changed no files", "coder"},
		"token limit": {coder, nil, func(c *config.Config) { c.Team.MaxTokens = 200 },
			"token limit reached", "coder"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newScriptedServer(t, map[string][]chatReply{"coder": tc.coder, "tester": tc.tester})
			a := teamApp(t, srv, tc.tweak)
			notices, err := runCommand(t, a, "/team do it")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q\n%s", err, tc.want, notices)
			}
			if got := srv.roles(); got != tc.roles {
				t.Fatalf("order = %s, want %s", got, tc.roles)
			}
			if !strings.Contains(notices, "team result:") {
				t.Fatalf("no report: %s", notices)
			}
		})
	}
}

// TestReviewerSendsWorkBack: the reviewer gets the goal and no way to change
// files; its FAIL goes to the coder and testing starts again.
func TestReviewerSendsWorkBack(t *testing.T) {
	srv := newScriptedServer(t, map[string][]chatReply{
		"coder":  {write("a.txt", "x"), {text: "done"}, write("a.txt", "y"), {text: "fixed"}},
		"tester": {shell("true"), {text: "VERDICT: PASS"}, shell("true"), {text: "VERDICT: PASS"}},
		"reviewer": {
			{tool: "read_file", args: map[string]any{"path": "a.txt"}}, {text: "a.txt:1 half the goal is missing\nVERDICT: FAIL"},
			{tool: "read_file", args: map[string]any{"path": "a.txt"}}, {text: "VERDICT: PASS"},
		},
	})
	a := teamApp(t, srv, nil)
	notices, err := runCommand(t, a, "/team make it whole")
	if err != nil {
		t.Fatalf("%v\n%s", err, notices)
	}
	if got := srv.roles(); got != "coder tester reviewer coder tester reviewer documenter" {
		t.Fatalf("order = %s", got)
	}
	if fix := srv.requests("coder")[2]; !strings.Contains(fix.all, "The reviewer found defects") || !strings.Contains(fix.all, "half the goal is missing") {
		t.Fatalf("coder did not get the review: %s", fix.all)
	}
	first := srv.requests("reviewer")[0]
	if !strings.Contains(first.all, "Goal:\nmake it whole") || strings.Contains(strings.Join(first.tools, " "), "write_file") {
		t.Fatalf("reviewer: tools %v brief %s", first.tools, first.all)
	}
}

// TestTeamLineup covers +role, -role, the remembered line-up, custom roles,
// and mistakes, which must be caught before a model is called.
func TestTeamLineup(t *testing.T) {
	pass := []chatReply{{tool: "ls_recursive", args: map[string]any{}}, {text: "VERDICT: PASS"}}
	replies := func() map[string][]chatReply {
		return map[string][]chatReply{
			"coder": {write("a.txt", "x"), {text: "done"}}, "tester": {shell("true"), {text: "VERDICT: PASS"}},
			"reviewer": pass, "session": pass, // a custom role is seen as "session"
		}
	}
	custom := func(a *App, name, head string) {
		dir := filepath.Join(a.Workspace(), ".sutracoder", "roles")
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, name+".md"), []byte("---\n"+head+"\n---\nLook for security holes."), 0o644)
	}
	for line, want := range map[string]string{
		"/team -documenter do it":                   "coder tester reviewer",
		"/team -tester -reviewer -documenter do it": "coder",
		"/team -documenter +documenter do it":       "coder tester reviewer documenter",
		"/team +security do it":                     "coder tester reviewer session documenter",
		"/team -coder -documenter do it":            "tester reviewer",
		"/team -- -tester is a flag":                "coder tester reviewer documenter",
	} {
		t.Run(line, func(t *testing.T) {
			srv := newScriptedServer(t, replies())
			a := teamApp(t, srv, nil)
			custom(a, "security", "stage: check")
			if notices, err := runCommand(t, a, line); err != nil {
				t.Fatalf("%v\n%s", err, notices)
			}
			if got := srv.roles(); got != want {
				t.Fatalf("order = %s, want %s", got, want)
			}
		})
	}
	srv := newScriptedServer(t, replies())
	a := teamApp(t, srv, nil)
	custom(a, "loose", "description: no stage")
	custom(a, "coder2", "stage: code\ntools: [edit]")
	for line, want := range map[string]string{
		"/team": "usage", "/team -tester": "usage", "/team +nosuch do it": "no role named",
		"/team -v flag is broken": "put -- before it", "/team +loose do it": "no team stage",
		"/team +coder2 do it":                              "only one role that writes",
		"/team -coder -tester -reviewer -documenter do it": "no roles left",
	} {
		if out, _ := a.HandleCommand(line); !strings.Contains(out, want) {
			t.Errorf("%s: %q, want %q", line, out, want)
		}
	}

	// /roles changes the usual team, and it is remembered.
	if out, _ := a.HandleCommand("/roles reviewer off"); !strings.Contains(out, "coder → tester → documenter") {
		t.Fatalf("off: %s", out)
	}
	next := config.Defaults()
	next.DataDir = a.cfg.DataDir
	next.ApplyState()
	if got := strings.Join(usualLineup(next), " "); got != "coder tester documenter" {
		t.Fatalf("not remembered: %s", got)
	}
	if out, _ := a.HandleCommand("/roles reviewer on"); !strings.Contains(out, "coder → tester → reviewer → documenter") {
		t.Fatalf("on: %s", out)
	}
	if out, _ := a.HandleCommand("/roles nosuch on"); !strings.Contains(out, "✗") {
		t.Fatalf("unknown role accepted: %s", out)
	}
	if len(srv.requests("coder")) != 0 {
		t.Fatal("a model was called")
	}
	// A normal message uses no role.
	a.Submit("hello")
	waitRunEnd(t, a)
	if got := srv.roles(); got != "session" {
		t.Fatalf("a normal message ran %s", got)
	}
}

// TestCheckOnlyTeamCannotFix: without a coder a FAIL ends the run.
func TestCheckOnlyTeamCannotFix(t *testing.T) {
	srv := newScriptedServer(t, map[string][]chatReply{"tester": {shell("true"), {text: "VERDICT: FAIL"}}})
	a := teamApp(t, srv, nil)
	_, err := runCommand(t, a, "/team -coder check it")
	if err == nil || !strings.Contains(err.Error(), "no coder to fix") || srv.roles() != "tester" {
		t.Fatalf("err = %v, order = %s", err, srv.roles())
	}
}

// TestTeamReportsShellEditsOutsideRole: the shell can bypass the edit rules,
// so such changes are detected and shown.
func TestTeamReportsShellEditsOutsideRole(t *testing.T) {
	srv := newScriptedServer(t, map[string][]chatReply{
		"coder":  {write("code.txt", "x"), {text: "done"}},
		"tester": {shell("echo hacked > code.txt"), {text: "VERDICT: PASS"}},
	})
	a := teamApp(t, srv, nil)
	notices, _ := runCommand(t, a, "/team do it")
	if !strings.Contains(notices, "⚠ tester changed files outside its permissions through the shell: code.txt") {
		t.Fatalf("not reported: %s", notices)
	}
}

func TestReviewIsReadOnlyAndSeesTheDiff(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	srv := newScriptedServer(t, map[string][]chatReply{
		"reviewer": {{tool: "read_file", args: map[string]any{"path": "a.txt"}}, {text: "a.txt:1 is wrong"}},
	})
	a := teamApp(t, srv, nil)
	if notices, err := runCommand(t, a, "/review"); err != nil || !strings.Contains(notices, "nothing to review") {
		t.Fatalf("clean workspace: %v %s", err, notices)
	}
	_ = os.WriteFile(filepath.Join(a.Workspace(), "a.txt"), []byte("old line\n"), 0o644)
	cmd := exec.Command("sh", "-c", "git init -q && git add . && git -c user.name=t -c user.email=t@example.com commit -qm x")
	cmd.Dir = a.Workspace()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git: %v %s", err, out)
	}
	_ = os.WriteFile(filepath.Join(a.Workspace(), "a.txt"), []byte("new line\n"), 0o644)
	_ = os.WriteFile(filepath.Join(a.Workspace(), "b.txt"), []byte("x"), 0o644)
	if _, err := runCommand(t, a, "/review"); err != nil {
		t.Fatal(err)
	}
	got := srv.requests("reviewer")[0]
	if !strings.Contains(got.all, "-old line\n+new line") || !strings.Contains(got.all, "read them):\nb.txt") {
		t.Fatalf("brief: %s", got.all)
	}
	if tools := strings.Join(got.tools, " "); strings.Contains(tools, "edit_file") || strings.Contains(tools, "write_file") || strings.Contains(tools, "execute_shell") {
		t.Fatalf("reviewer can change things: %s", tools)
	}
	a.Submit("fix these")
	waitRunEnd(t, a)
	if s := srv.requests("session"); !strings.Contains(s[0].all, "<review>\na.txt:1 is wrong") {
		t.Fatalf("review not attached: %s", s[0].all)
	}
}

func TestRolesModelIsRemembered(t *testing.T) {
	srv := newScriptedServer(t, nil)
	a := teamApp(t, srv, nil)
	if out, _ := a.HandleCommand("/roles tester nosuch/model"); !strings.Contains(out, "✗") {
		t.Fatalf("unknown provider accepted: %s", out)
	}
	if out, _ := a.HandleCommand("/roles tester hosted/org/big"); !strings.Contains(out, "tester now uses hosted/org/big") {
		t.Fatalf("set: %s", out)
	}
	next := config.Defaults()
	next.DataDir = a.cfg.DataDir
	next.ApplyState()
	if next.RoleModels["tester"] != "hosted/org/big" {
		t.Fatalf("not remembered: %+v", next.RoleModels)
	}
	// The config file wins over the remembered choice at the next launch.
	next.RoleModels, next.Roles = nil, map[string]config.RoleConfig{"tester": {Model: "x/y"}}
	next.ApplyState()
	if len(next.RoleModels) != 0 {
		t.Fatalf("state overrode the config: %+v", next.RoleModels)
	}
	a.HandleCommand("/roles tester default")
	if out, _ := a.HandleCommand("/roles"); strings.Contains(out, "org/big") || !strings.Contains(out, "session model (hosted/m)") {
		t.Fatalf("roles: %s", out)
	}
}

// TestOptimizerNeverUsesThePaidModelByDefault: with a hosted session the
// rewrite goes to a local server, or does not happen.
func TestOptimizerNeverUsesThePaidModelByDefault(t *testing.T) {
	long := "Please, if you would be so kind, update src/main.go so that port 8080 is used. " + strings.Repeat("I would really appreciate it very much. ", 12)
	short := "Update src/main.go: use port 8080."
	run := func(t *testing.T, reply string, withLocal bool) (hosted, local *scriptedServer, notices string) {
		hosted = newScriptedServer(t, nil)
		local = newScriptedServer(t, map[string][]chatReply{"optimizer": {{text: reply}}})
		a := teamApp(t, hosted, func(c *config.Config) {
			c.OptimizePrompts = true
			c.Providers["llamacpp"] = config.ProviderConfig{BaseURL: "http://127.0.0.1:9/v1"}
			c.Providers["ollama"] = config.ProviderConfig{BaseURL: "http://127.0.0.1:9/v1"}
			if withLocal {
				c.Providers["llamacpp"] = config.ProviderConfig{BaseURL: local.URL + "/v1"}
			}
		})
		a.Submit(long)
		for _, ev := range waitRunEnd(t, a) {
			if ev.Kind == agent.EventSystem {
				notices += ev.Text + "\n"
			}
		}
		if n := len(hosted.requests("optimizer")); n != 0 {
			t.Fatalf("paid model asked to optimize %d time(s)", n)
		}
		return hosted, local, notices
	}
	t.Run("local server rewrites", func(t *testing.T) {
		hosted, local, notices := run(t, short, true)
		if len(local.requests("optimizer")) != 1 || !strings.Contains(hosted.requests("session")[0].all, short) {
			t.Fatalf("rewrite not used: %s", notices)
		}
	})
	t.Run("lost detail keeps the original", func(t *testing.T) {
		hosted, _, _ := run(t, "Update the main file port.", true)
		if !strings.Contains(hosted.requests("session")[0].all, "so kind") {
			t.Fatal("a rewrite that dropped src/main.go and 8080 was used")
		}
	})
	t.Run("no local server", func(t *testing.T) {
		hosted, _, notices := run(t, short, false)
		if !strings.Contains(hosted.requests("session")[0].all, "so kind") || !strings.Contains(notices, "prompt optimizer skipped") {
			t.Fatalf("want the original and a notice: %s", notices)
		}
	})
}

func TestVerdict(t *testing.T) {
	for in, want := range map[string]string{
		"VERDICT: PASS":                                  "PASS",
		"- **Verdict:** fail":                            "FAIL",
		"VERDICT: FAIL\nlater\nVERDICT: PASS":            "PASS",
		"I would PASS this":                              "",
		"The verdict: PASS is not on its own line start": "",
	} {
		if got := verdict(in); got != want {
			t.Errorf("verdict(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestMeterStopsAtSpendingLimit checks the dollar limit.
func TestMeterStopsAtSpendingLimit(t *testing.T) {
	m := &meter{maxUSD: 1}
	target := modelTarget{priced: true}
	target.info.Cost.Input = 2
	u := agent.SubtaskResult{}.Usage
	u.PromptTokens = 400_000
	m.add(target, u)
	if err := m.over(); err != nil {
		t.Fatalf("stopped early: %v", err)
	}
	m.add(target, u)
	var b *errBudget
	if err := m.over(); !errors.As(err, &b) {
		t.Fatalf("limit not enforced: %v", err)
	}
}
