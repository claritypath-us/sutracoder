package app

import (
	"strings"
	"testing"
)

// TestContextCommand: a scope given with a message applies once, a scope on
// its own stays, and nothing is lost.
func TestContextCommand(t *testing.T) {
	srv := newScriptedServer(t, nil)
	a := teamApp(t, srv, nil)
	send := func(line string) string {
		t.Helper()
		if strings.HasPrefix(line, "/") {
			if _, err := runCommand(t, a, line); err != nil {
				t.Fatal(err)
			}
		} else {
			a.Submit(line)
			waitRunEnd(t, a)
		}
		reqs := srv.requests("session")
		return reqs[len(reqs)-1].all
	}
	send("alpha")
	if got := send("/context none beta"); strings.Contains(got, "alpha") || !strings.Contains(got, "beta") {
		t.Fatalf("none sent: %s", got)
	}
	if got := send("gamma"); !strings.Contains(got, "alpha") || !strings.Contains(got, "beta") {
		t.Fatalf("one-off scope stuck: %s", got)
	}
	if out, _ := a.HandleCommand("/context goal"); !strings.Contains(out, "only the session's first message") {
		t.Fatalf("set: %s", out)
	}
	if got := send("delta"); !strings.Contains(got, "alpha") || strings.Contains(got, "gamma") {
		t.Fatalf("goal sent: %s", got)
	}
	if out, _ := a.HandleCommand("/context"); !strings.Contains(out, "● goal") || !strings.Contains(out, "tool calls and output") {
		t.Fatalf("breakdown: %s", out)
	}
	if out, _ := a.HandleCommand("/context nope"); !strings.Contains(out, "usage") {
		t.Fatalf("bad scope: %s", out)
	}
}
