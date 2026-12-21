package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"sutracoder/internal/agent"
)

// promptMaxVisible is how many picker rows show at once.
const promptMaxVisible = 10

// promptModal is an open question from the controller: a filterable picker
// (provider, model) or a text entry that can be masked (API key). It owns
// the keyboard until answered or cancelled.
type promptModal struct {
	p *agent.Prompt
	// buf is the typed filter (picker) or value (entry).
	buf []rune
	// sel indexes the filtered options.
	sel int
}

// newPromptModal opens p, highlighting its Selected option.
func newPromptModal(p *agent.Prompt) *promptModal {
	m := &promptModal{p: p}
	for i, o := range p.Options {
		if o.Value == p.Selected {
			m.sel = i
		}
	}
	return m
}

// isPicker reports whether the prompt offers options.
func (pm *promptModal) isPicker() bool { return len(pm.p.Options) > 0 }

// filtered returns the options matching the typed filter: prefix matches
// first, then substring matches of the label or detail.
func (pm *promptModal) filtered() []agent.PromptOption {
	q := strings.ToLower(strings.TrimSpace(string(pm.buf)))
	if q == "" {
		return pm.p.Options
	}
	var prefix, rest []agent.PromptOption
	for _, o := range pm.p.Options {
		l := strings.ToLower(o.Label)
		switch {
		case strings.HasPrefix(l, q):
			prefix = append(prefix, o)
		case strings.Contains(l, q) || strings.Contains(strings.ToLower(o.Detail), q):
			rest = append(rest, o)
		}
	}
	return append(prefix, rest...)
}

// reply answers the prompt exactly once.
func (pm *promptModal) reply(value string, ok bool) {
	if pm.p.Reply != nil {
		select {
		case pm.p.Reply <- agent.PromptReply{Value: value, OK: ok}:
		default:
		}
	}
}

// handleKey applies one key. It returns true when the prompt is finished
// (answered or cancelled).
func (pm *promptModal) handleKey(msg tea.KeyMsg) bool {
	switch msg.String() {
	case "esc", "ctrl+c":
		pm.reply("", false)
		return true
	case "enter":
		if !pm.isPicker() {
			pm.reply(string(pm.buf), true)
			return true
		}
		opts := pm.filtered()
		switch {
		case len(opts) > 0:
			pm.reply(opts[min(pm.sel, len(opts)-1)].Value, true)
			return true
		case pm.p.AllowCustom && strings.TrimSpace(string(pm.buf)) != "":
			pm.reply(strings.TrimSpace(string(pm.buf)), true)
			return true
		}
		return false
	case "up", "ctrl+p", "shift+tab":
		if n := len(pm.filtered()); n > 0 {
			pm.sel = (pm.sel - 1 + n) % n
		}
		return false
	case "down", "ctrl+n", "tab":
		if n := len(pm.filtered()); n > 0 {
			pm.sel = (pm.sel + 1) % n
		}
		return false
	case "backspace", "ctrl+h":
		if len(pm.buf) > 0 {
			pm.buf = pm.buf[:len(pm.buf)-1]
			pm.sel = 0
		}
		return false
	case "ctrl+u":
		pm.buf, pm.sel = nil, 0
		return false
	}
	if msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace {
		r := msg.Runes
		if msg.Type == tea.KeySpace {
			r = []rune{' '}
		}
		// Pasted keys often carry a trailing newline; never keep control runes.
		for _, c := range r {
			if c >= ' ' && c != 0x7f {
				pm.buf = append(pm.buf, c)
			}
		}
		pm.sel = 0
	}
	return false
}

// height is the number of rows the modal occupies (border included).
func (pm *promptModal) height() int {
	rows := 2 // title + input line
	if pm.p.Hint != "" {
		rows++
	}
	if pm.isPicker() {
		rows += max(min(len(pm.filtered()), promptMaxVisible), 1)
	}
	return rows + 2
}

// view renders the modal at width w.
func (pm *promptModal) view(w int) string {
	inner := max(w-6, 10)
	lines := []string{headingStyle.Render(ansi.Truncate(pm.p.Title, inner, "…"))}
	if pm.p.Hint != "" {
		lines = append(lines, dimStyle.Render(ansi.Truncate(pm.p.Hint, inner, "…")))
	}
	typed := string(pm.buf)
	if pm.p.Secret {
		typed = strings.Repeat("•", len(pm.buf))
	}
	label := "› "
	if pm.isPicker() {
		label = "filter › "
	}
	lines = append(lines, promptStyle.Render(label)+ansi.Truncate(typed, max(inner-len(label)-1, 4), "…")+"█")
	if pm.isPicker() {
		opts := pm.filtered()
		if len(opts) == 0 {
			msg := "no match"
			if pm.p.AllowCustom {
				msg += " — enter uses what you typed"
			}
			lines = append(lines, dimStyle.Render(msg))
		}
		sel := min(pm.sel, max(len(opts)-1, 0))
		start := 0
		if sel >= promptMaxVisible {
			start = sel - promptMaxVisible + 1
		}
		for i := start; i < min(start+promptMaxVisible, len(opts)); i++ {
			o := opts[i]
			text := fmt.Sprintf(" %-22s %s", o.Label, o.Detail)
			text = ansi.Truncate(text, inner, "…")
			if i == sel {
				lines = append(lines, compSelStyle.Render(text))
			} else {
				lines = append(lines, compStyle.Render(text))
			}
		}
	}
	return approvalStyle.Width(max(w-2, 10)).Render(strings.Join(lines, "\n"))
}
