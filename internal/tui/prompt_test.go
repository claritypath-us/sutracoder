package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"sutracoder/internal/agent"
)

// TestPickerFiltersAndAnswers narrows options by typing and answers enter
// with the highlighted value, keeping keys away from the main input.
func TestPickerFiltersAndAnswers(t *testing.T) {
	m, ctrl := newModel(t)
	reply := make(chan agent.PromptReply, 1)
	m = apply(m, agent.Event{Kind: agent.EventPrompt, Prompt: &agent.Prompt{
		Title: "Connect to which provider?",
		Options: []agent.PromptOption{
			{Value: "llamacpp", Label: "llamacpp", Detail: "local"},
			{Value: "groq", Label: "groq", Detail: "key needed"},
			{Value: "openrouter", Label: "openrouter", Detail: "key: saved"},
		},
		Selected: "llamacpp",
		Reply:    reply,
	}})
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "Connect to which provider?") || !strings.Contains(view, "openrouter") {
		t.Fatalf("picker not rendered:\n%s", view)
	}
	m = typeText(m, "gr")
	if v := ansi.Strip(m.View()); strings.Contains(v, "openrouter") || !strings.Contains(v, "groq") {
		t.Fatalf("filter not applied:\n%s", v)
	}
	if m.input.Value() != "" {
		t.Fatalf("typing leaked into the main input: %q", m.input.Value())
	}
	m = press(m, tea.KeyEnter)
	if r := <-reply; !r.OK || r.Value != "groq" {
		t.Fatalf("reply = %+v", r)
	}
	if m.prompt != nil || len(ctrl.submitted) != 0 {
		t.Fatal("picker stayed open or submitted text")
	}
}

// TestSecretEntryMasksAndCancels never renders the typed key and answers
// esc with a cancel.
func TestSecretEntryMasksAndCancels(t *testing.T) {
	m, _ := newModel(t)
	reply := make(chan agent.PromptReply, 1)
	m = apply(m, agent.Event{Kind: agent.EventPrompt, Prompt: &agent.Prompt{Title: "API key for groq", Secret: true, Reply: reply}})
	m = typeText(m, "gsk-secret")
	if v := ansi.Strip(m.View()); strings.Contains(v, "gsk-secret") || !strings.Contains(v, "••••") {
		t.Fatalf("key not masked:\n%s", v)
	}
	m = press(m, tea.KeyEnter)
	if r := <-reply; !r.OK || r.Value != "gsk-secret" {
		t.Fatalf("reply = %+v", r)
	}

	reply2 := make(chan agent.PromptReply, 1)
	m = apply(m, agent.Event{Kind: agent.EventPrompt, Prompt: &agent.Prompt{Title: "again", Secret: true, Reply: reply2}})
	_ = press(m, tea.KeyEsc)
	if r := <-reply2; r.OK {
		t.Fatalf("esc should cancel: %+v", r)
	}
}

// TestPickerCustomValue returns the typed text when nothing matches.
func TestPickerCustomValue(t *testing.T) {
	m, _ := newModel(t)
	reply := make(chan agent.PromptReply, 1)
	m = apply(m, agent.Event{Kind: agent.EventPrompt, Prompt: &agent.Prompt{
		Title: "Connect", AllowCustom: true, Reply: reply,
		Options: []agent.PromptOption{{Value: "groq", Label: "groq"}},
	}})
	m = typeText(m, "moonshotai")
	_ = press(m, tea.KeyEnter)
	if r := <-reply; !r.OK || r.Value != "moonshotai" {
		t.Fatalf("reply = %+v", r)
	}
}
