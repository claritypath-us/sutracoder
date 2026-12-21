package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sutracoder/internal/agent"
	"sutracoder/internal/branding"
	"sutracoder/internal/provider"
	"sutracoder/internal/skills"
	"sutracoder/internal/tools"
	"sutracoder/internal/vault"
)

// ---- prompts routed to the UI ----

// Interactive reports whether the controller can ask the user questions
// (TUI) rather than running headless.
func (a *App) Interactive() bool { return !a.opts.Headless }

// ask routes a picker or text prompt to the UI and waits for the answer. It
// returns ok=false when headless, when the user cancels, or when ctx ends.
func (a *App) ask(ctx context.Context, p agent.Prompt) (string, bool) {
	if !a.Interactive() {
		return "", false
	}
	p.Reply = make(chan agent.PromptReply, 1)
	select {
	case a.events <- agent.Event{Kind: agent.EventPrompt, Prompt: &p}:
	case <-ctx.Done():
		return "", false
	}
	select {
	case r := <-p.Reply:
		return strings.TrimSpace(r.Value), r.OK
	case <-ctx.Done():
		return "", false
	}
}

// ---- /connect flow ----

// connectInteractive connects to name (picked from a list when empty),
// prompting for a missing API key and saving it, then offers a model picker
// when the provider serves several models and none was requested.
func (a *App) connectInteractive(ctx context.Context, name, model string) error {
	picked := false
	if name == "" {
		a.warmVault(ctx)
		choice, ok := a.ask(ctx, a.providerPicker())
		if !ok || choice == "" {
			a.emit(agent.Event{Kind: agent.EventSystem, Text: "connect cancelled"})
			return nil
		}
		name, model = splitProviderModel(choice)
		picked = true
		if name == a.Provider() && model == "" {
			model = a.Model()
		}
	}
	a.emit(agent.Event{Kind: agent.EventSystem, Text: "connecting to " + name + "…"})
	err := a.connect(ctx, name, model)
	var nk *errNoKey
	if errors.As(err, &nk) {
		if !a.promptForKey(ctx, name) {
			return err
		}
		err = a.connect(ctx, name, model)
	}
	if err != nil {
		return err
	}
	if picked && model == "" {
		a.pickModel(ctx)
	}
	return nil
}

// warmVault lists the configured vault contexts (key names only, cached for
// the process) so the provider picker can say which keys the vault holds.
func (a *App) warmVault(ctx context.Context) {
	c := vault.Default()
	if c == nil {
		return
	}
	a.mu.Lock()
	contexts := append([]string(nil), a.cfg.VaultContexts...)
	a.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, cx := range contexts {
		_, _ = c.List(cctx, cx)
	}
}

// providerPicker lists providers with a quick, network-free key status.
func (a *App) providerPicker() agent.Prompt {
	var opts []agent.PromptOption
	for _, n := range a.knownProviders(false) {
		spec, pc, err := a.resolveSpec(n)
		if err != nil {
			continue
		}
		detail := a.quickKeySource(spec, pc)
		if spec.Description != "" {
			detail += " · " + spec.Description
		}
		opts = append(opts, agent.PromptOption{Value: n, Label: n, Detail: detail})
	}
	return agent.Prompt{
		Title:       "Connect to which provider?",
		Hint:        "type to filter · ↑/↓ choose · enter connect · esc cancel · any models.dev id or provider/model works too",
		Options:     opts,
		Selected:    a.Provider(),
		AllowCustom: true,
	}
}

// promptForKey asks for name's API key, checks it when the endpoint can list
// models, and saves it. It reports whether a key was saved.
func (a *App) promptForKey(ctx context.Context, name string) bool {
	spec, _, err := a.resolveSpec(name)
	if err != nil {
		return false
	}
	hint := fmt.Sprintf("saved to %s (owner-only) · esc cancels", tildePath(a.creds.Path))
	if len(spec.KeyEnv) > 0 {
		hint += " · or set $" + spec.KeyEnv[0]
	}
	key, ok := a.ask(ctx, agent.Prompt{Title: "API key for " + spec.Name, Hint: hint, Secret: true})
	if !ok || key == "" {
		a.emit(agent.Event{Kind: agent.EventSystem, Text: "no key entered"})
		return false
	}
	if rejected := a.keyRejected(ctx, spec, key); rejected != "" {
		a.emit(agent.Event{Kind: agent.EventSystem, Text: "✗ " + spec.Name + " rejected that key (" + rejected + "); nothing saved"})
		return false
	}
	if err := a.creds.Set(spec.Name, key); err != nil {
		a.emit(agent.Event{Kind: agent.EventSystem, Text: "✗ could not save the key: " + err.Error()})
		return false
	}
	a.emit(agent.Event{Kind: agent.EventSystem, Text: "✓ key saved for " + spec.Name + " (" + tildePath(a.creds.Path) + ")"})
	return true
}

// keyRejected tries key against the provider's model list and returns a
// reason when the server refuses it as unauthorized. Any other outcome
// (success, no list endpoint, network trouble) accepts the key.
func (a *App) keyRejected(ctx context.Context, spec provider.Spec, key string) string {
	var p provider.Provider
	switch spec.Kind {
	case provider.KindAnthropic:
		p = provider.NewAnthropic(provider.AnthropicConfig{Name: spec.Name, APIKey: key, BaseURL: spec.BaseURL})
	default:
		p = provider.NewOpenAI(provider.OpenAIConfig{Name: spec.Name, BaseURL: spec.BaseURL, APIKey: key})
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	_, err := listModels(cctx, p)
	var st *provider.StatusError
	if errors.As(err, &st) && st.IsAuth() {
		return fmt.Sprintf("HTTP %d", st.StatusCode)
	}
	return ""
}

// pickModel offers the served models of the current connection.
func (a *App) pickModel(ctx context.Context) {
	a.mu.Lock()
	served := append([]string(nil), a.models...)
	a.mu.Unlock()
	if len(served) <= 1 {
		return
	}
	cur := a.Model()
	opts := make([]agent.PromptOption, 0, len(served))
	for _, id := range served {
		detail := ""
		if m, ok := a.catalogData().Lookup(a.Provider(), id); ok {
			detail = "ctx " + kTokens(m.Context)
			if m.Cost.Input > 0 || m.Cost.Output > 0 {
				detail += fmt.Sprintf(" · $%.2f/$%.2f per M", m.Cost.Input, m.Cost.Output)
			}
		}
		opts = append(opts, agent.PromptOption{Value: id, Label: id, Detail: detail})
	}
	choice, ok := a.ask(ctx, agent.Prompt{
		Title: "Model for " + a.Provider() + " (esc keeps " + cur + ")", Options: opts, Selected: cur, AllowCustom: true,
		Hint: "type to filter · enter choose · esc keep",
	})
	if !ok || choice == "" || choice == cur {
		return
	}
	if err := a.setModel(ctx, choice); err != nil {
		a.emit(agent.Event{Kind: agent.EventSystem, Text: "✗ " + err.Error()})
		return
	}
	a.emit(agent.Event{Kind: agent.EventSystem, Text: "model set to " + choice})
}

// cmdAuthSet prompts for and saves a key for provider (default: current).
func (a *App) cmdAuthSet(name string) (string, bool) {
	if name == "" {
		name = a.Provider()
	}
	if !a.Interactive() {
		return "key entry needs the interactive UI; set the provider's env var instead", false
	}
	a.runBackground(func(ctx context.Context) error {
		if a.promptForKey(ctx, name) && name == a.Provider() && a.Connected() {
			return a.connect(ctx, name, a.Model())
		}
		return nil
	})
	return "", false
}

// cmdAuthRemove deletes the saved key for provider (default: current).
func (a *App) cmdAuthRemove(name string) (string, bool) {
	if name == "" {
		name = a.Provider()
	}
	ok, err := a.creds.Delete(name)
	switch {
	case err != nil:
		return "✗ " + err.Error(), false
	case !ok:
		return "no saved key for " + name, false
	}
	return "removed the saved key for " + name, false
}

// tildePath shortens a path under $HOME for display.
func tildePath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}

// ---- goal queue ----

// cmdQueue manages goals that run one after another, each starting when the
// previous run finishes (typing during a run steers the current one).
func (a *App) cmdQueue(args []string, raw string) (string, bool) {
	sub := ""
	if len(args) > 0 {
		sub = strings.ToLower(args[0])
	}
	switch {
	case sub == "":
		a.mu.Lock()
		q := append([]string(nil), a.queue...)
		paused := a.queuePaused
		a.mu.Unlock()
		if len(q) == 0 {
			return "queue empty — /queue <goal> adds one (it runs when the current run finishes)", false
		}
		var b strings.Builder
		state := "waiting"
		if paused {
			state = "paused — /queue run resumes"
		}
		fmt.Fprintf(&b, "queued goals (%d, %s)\n", len(q), state)
		for i, g := range q {
			fmt.Fprintf(&b, "  %d. %s\n", i+1, firstLine(g, 90))
		}
		return strings.TrimSuffix(b.String(), "\n"), false
	case sub == "clear" && len(args) == 1:
		a.mu.Lock()
		n := len(a.queue)
		a.queue, a.queuePaused = nil, false
		a.mu.Unlock()
		return fmt.Sprintf("cleared %d queued goal(s)", n), false
	case sub == "run" && len(args) == 1:
		a.mu.Lock()
		a.queuePaused = false
		a.mu.Unlock()
		if !a.Running() && !a.startNextQueued() {
			return "queue empty", false
		}
		return "", false
	case (sub == "drop" || sub == "rm") && len(args) == 2:
		var n int
		if _, err := fmt.Sscanf(args[1], "%d", &n); err != nil {
			return "usage: /queue drop <n>", false
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if n < 1 || n > len(a.queue) {
			return fmt.Sprintf("no queued goal #%d", n), false
		}
		g := a.queue[n-1]
		a.queue = append(a.queue[:n-1], a.queue[n:]...)
		return "dropped: " + firstLine(g, 80), false
	}
	if !a.Running() {
		a.Submit(raw)
		return "", false
	}
	a.mu.Lock()
	a.queue = append(a.queue, raw)
	n := len(a.queue)
	a.mu.Unlock()
	return fmt.Sprintf("queued as #%d — runs after the current one finishes", n), false
}

// startNextQueued submits the next queued goal. It reports whether one ran.
func (a *App) startNextQueued() bool {
	a.mu.Lock()
	if a.queuePaused || len(a.queue) == 0 || a.running {
		a.mu.Unlock()
		return false
	}
	next := a.queue[0]
	a.queue = a.queue[1:]
	left := len(a.queue)
	a.mu.Unlock()
	msg := "▶ next queued goal"
	if left > 0 {
		msg += fmt.Sprintf(" (%d more waiting)", left)
	}
	a.emit(agent.Event{Kind: agent.EventSystem, Text: msg})
	a.emit(agent.Event{Kind: agent.EventUserMessage, Text: next})
	a.Submit(next)
	return true
}

// afterRun advances the goal queue once a run ends: on success the next goal
// starts; a stop or error pauses the queue so nothing runs unattended after
// a failure.
func (a *App) afterRun(err error) {
	a.mu.Lock()
	waiting := len(a.queue)
	a.mu.Unlock()
	if waiting == 0 {
		return
	}
	var lim agent.ErrLimit
	if err != nil && !errors.As(err, &lim) {
		a.mu.Lock()
		a.queuePaused = true
		a.mu.Unlock()
		a.emit(agent.Event{Kind: agent.EventSystem, Text: fmt.Sprintf("queue paused (%d waiting) — /queue run resumes, /queue clear drops them", waiting)})
		return
	}
	a.startNextQueued()
}

// cmdGoal shows the session goal, its status and the plan.
func (a *App) cmdGoal(_ []string, _ string) (string, bool) {
	loop := a.currentLoop()
	if loop == nil || !loop.Active() {
		return "no active goal — type one to start", false
	}
	var b strings.Builder
	state := "idle"
	if a.Running() {
		state = "running"
	}
	fmt.Fprintf(&b, "goal      %s\nsession   %s (%s)\n", firstLine(loop.Goal(), 100), short(loop.SessionID()), state)
	if plan := a.engine.Plan(); len(plan) > 0 {
		b.WriteString(planText(plan))
	} else {
		b.WriteString("plan      (none yet)")
	}
	a.mu.Lock()
	q := len(a.queue)
	a.mu.Unlock()
	if q > 0 {
		fmt.Fprintf(&b, "\nqueued    %d more goal(s) — /queue", q)
	}
	return strings.TrimSuffix(b.String(), "\n"), false
}

// cmdPlan prints the agent's checklist.
func (a *App) cmdPlan(_ []string, _ string) (string, bool) {
	plan := a.engine.Plan()
	if len(plan) == 0 {
		return "no plan yet — the agent writes one with update_plan for multi-step goals", false
	}
	return strings.TrimSuffix(planText(plan), "\n"), false
}

// planText renders a checklist with status glyphs and a progress count.
func planText(plan []tools.PlanItem) string {
	done := 0
	var b strings.Builder
	for _, it := range plan {
		box := "○"
		switch it.Status {
		case "in_progress":
			box = "◐"
		case "done":
			box = "●"
			done++
		case "failed":
			box = "✗"
		}
		fmt.Fprintf(&b, "  %s %s\n", box, it.Text)
	}
	return fmt.Sprintf("plan      %d/%d done\n", done, len(plan)) + b.String()
}

// ---- prompt optimizer ----

// cmdOptimize toggles or reports the prompt optimizer.
func (a *App) cmdOptimize(args []string, _ string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(args) > 0 {
		switch strings.ToLower(args[0]) {
		case "on", "true", "1":
			a.cfg.OptimizePrompts = true
		case "off", "false", "0":
			a.cfg.OptimizePrompts = false
		default:
			return "usage: /optimize [on|off]", false
		}
	} else {
		a.cfg.OptimizePrompts = !a.cfg.OptimizePrompts
	}
	state := "off"
	if a.cfg.OptimizePrompts {
		state = fmt.Sprintf("on — prompts of %d+ characters are rewritten to fewer tokens before sending", optimizeMinChars())
	}
	msg := "prompt optimizer " + state
	if a.optSaved > 0 {
		msg += fmt.Sprintf(" · saved ~%s tokens so far (optimizer cost %s)", kTokens(a.optSaved), kTokens(a.optUsage.PromptTokens+a.optUsage.CompletionTokens))
	}
	return msg, false
}

// optimizeMinChars is the shortest prompt the optimizer rewrites.
func optimizeMinChars() int {
	if n := branding.Current().Agent.OptimizeMinChars; n > 0 {
		return n
	}
	return 400
}

// optimizePrompt rewrites text into fewer tokens with a tool-less call when
// the optimizer is on and text is long enough. It returns text unchanged on
// any failure, when the rewrite is not meaningfully shorter, or when it
// dropped an @mention or fenced code block (those must survive verbatim).
func (a *App) optimizePrompt(ctx context.Context, text string) string {
	a.mu.Lock()
	on := a.cfg.OptimizePrompts
	prov := a.prov
	model := a.cfg.Model
	a.mu.Unlock()
	sys := strings.TrimSpace(branding.Current().OptimizePrompt)
	if !on || prov == nil || sys == "" || len(text) < optimizeMinChars() {
		return text
	}
	a.emit(agent.Event{Kind: agent.EventState, State: agent.StateThinking})
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	resp, err := prov.Complete(cctx, provider.Request{
		Messages:  []provider.Message{{Role: provider.RoleSystem, Content: sys}, {Role: provider.RoleUser, Content: text}},
		Model:     model,
		MaxTokens: len(text)/3 + 128,
	}, nil)
	if err != nil {
		a.log.Info("prompt optimizer skipped", "err", err)
		return text
	}
	a.mu.Lock()
	a.optUsage = a.optUsage.Add(resp.Usage)
	a.mu.Unlock()
	out := strings.TrimSpace(resp.Message.Content)
	before, after := len(text)/4, len(out)/4
	if out == "" || resp.Truncated() || after >= before*9/10 || !keepsVerbatim(text, out) {
		return text
	}
	a.mu.Lock()
	a.optSaved += before - after
	a.mu.Unlock()
	a.emit(agent.Event{Kind: agent.EventSystem, Text: fmt.Sprintf("✂ prompt optimized ~%s → ~%s tokens (−%d%%): %s",
		kTokens(before), kTokens(after), (before-after)*100/max(before, 1), firstLine(out, 80))})
	return out
}

// keepsVerbatim reports whether every @mention and fenced code block of the
// original survives in the rewrite.
func keepsVerbatim(orig, rewrite string) bool {
	for _, m := range mentionRe.FindAllStringSubmatch(orig, -1) {
		if !strings.Contains(rewrite, "@"+m[2]) {
			return false
		}
	}
	parts := strings.Split(orig, "```")
	for i := 1; i < len(parts); i += 2 {
		if !strings.Contains(rewrite, strings.TrimSpace(parts[i])) {
			return false
		}
	}
	return true
}

// ---- sub-agents (task tool) ----

// taskMaxTurns is the brand's sub-agent turn limit (0 disables the tool).
func taskMaxTurns() int { return branding.Current().Agent.TaskMaxTurns }

// runTask runs one read-only sub-agent for the task tool, billing its usage
// to the active session.
func (a *App) runTask(ctx context.Context, description, prompt string) (string, error) {
	a.mu.Lock()
	prov, cfg, lim, root, loop := a.prov, a.cfg, a.limits, a.engine.Root, a.loop
	a.mu.Unlock()
	if prov == nil {
		return "", fmt.Errorf("no provider connected")
	}
	eng := tools.NewReadOnlyEngine(root, cfg.MaxToolOutputBytes)
	if branding.Current().Skills.Enabled {
		eng.Register(&skills.Tool{List: a.Skills})
	}
	var sys strings.Builder
	sys.WriteString(strings.TrimSpace(branding.Current().TaskPrompt))
	fmt.Fprintf(&sys, "\n\n## Environment\n- Workspace root: %s\n- Platform: %s/%s\n- Today: %s\n",
		root, runtime.GOOS, runtime.GOARCH, time.Now().Format("2006-01-02"))
	res, err := agent.RunSubtask(ctx, agent.Subtask{
		Provider: prov, Config: cfg, Limits: lim, Engine: eng,
		SystemPrompt: sys.String(), MaxTurns: taskMaxTurns(), Log: a.log,
	}, prompt)
	if loop != nil {
		loop.AddUsage(res.Usage)
	}
	label := firstNonBlank(description, firstLine(prompt, 50))
	a.log.Info("task finished", "label", label, "tools", res.ToolCalls,
		"tokens", res.Usage.PromptTokens+res.Usage.CompletionTokens, "err", err)
	return res.Answer, err
}

// firstNonBlank returns the first argument that is not blank.
func firstNonBlank(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}
