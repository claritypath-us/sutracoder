package app

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"sutracoder/internal/agent"
	"sutracoder/internal/branding"
	"sutracoder/internal/config"
	"sutracoder/internal/roles"
	"sutracoder/internal/skills"
	"sutracoder/internal/tools"
)

// roleReviewer is the role /review runs.
const roleReviewer = "reviewer"

// crewMember is a role resolved to the model it runs on.
type crewMember struct {
	role   roles.Role
	target modelTarget
}

// crew runs roles one after another under one spending limit.
type crew struct {
	a     *App
	meter *meter
	step  int
}

// newCrew starts a run with the configured limits.
func (a *App) newCrew() *crew {
	a.mu.Lock()
	t := a.cfg.Team
	a.mu.Unlock()
	return &crew{a: a, meter: &meter{maxUSD: t.MaxCostUSD, maxTokens: t.MaxTokens}}
}

// roleModel returns the model reference configured for a role: chosen with
// /roles, then [roles.<name>], then the role file.
func roleModel(cfg config.Config, r roles.Role) string {
	if m := cfg.RoleModels[r.Name]; m != "" {
		return m
	}
	if m := cfg.Roles[r.Name].Model; m != "" {
		return m
	}
	return r.Model
}

// member loads a role and connects to its model.
func (a *App) member(ctx context.Context, name string) (crewMember, error) {
	r, err := roles.Find(a.Workspace(), name)
	if err != nil {
		return crewMember{}, err
	}
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	if n := cfg.Roles[r.Name].MaxTurns; n > 0 {
		r.MaxTurns = n
	}
	t, err := a.resolveTarget(ctx, roleModel(cfg, r))
	if err != nil {
		return crewMember{}, fmt.Errorf("role %s: %w", r.Name, err)
	}
	return crewMember{role: r, target: t}, nil
}

// roleOutcome is what one role run produced.
type roleOutcome struct {
	agent.SubtaskResult
	// Changed lists every file that changed during the run.
	Changed []string
	// Outside lists changed files the role was not allowed to edit (a shell
	// command did it).
	Outside []string
}

// run executes one role in a fresh context and streams its work to the UI.
func (c *crew) run(ctx context.Context, m crewMember, brief string, check func(agent.SubtaskResult) string) (roleOutcome, error) {
	a := c.a
	c.step++
	step := c.step
	a.emit(agent.Event{Kind: agent.EventSystem, Text: fmt.Sprintf("▶ %s · %s", m.role.Name, m.target)})

	eng, err := a.engine.NewRoleEngine(m.role.Can(roles.ToolEdit), m.role.Can(roles.ToolShell), m.role.Write)
	if err != nil {
		return roleOutcome{}, fmt.Errorf("role %s: %w", m.role.Name, err)
	}
	if branding.Current().Skills.Enabled {
		eng.Register(&skills.Tool{List: a.Skills})
	}
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	cfg.Provider, cfg.Model = m.target.provider, m.target.model

	prompt := m.role.Prompt
	if len(m.role.Write) > 0 {
		prompt += "\n\nYou may only change files matching: " + strings.Join(m.role.Write, ", ") + "."
	}
	before := takeSnapshot(eng.Root)
	res, err := agent.RunSubtask(ctx, agent.Subtask{
		Provider: &meteredProvider{target: m.target, meter: c.meter, bill: a.billSide},
		Config:   cfg, Limits: m.target.limits, Engine: eng,
		SystemPrompt: a.composePrompt(prompt, m.target.model), MaxTurns: m.role.MaxTurns, Log: a.log,
		Check: check,
		Events: func(ev agent.Event) {
			if ev, ok := roleEvent(ev, step); ok {
				a.emit(ev)
			}
		},
	}, brief)
	out := roleOutcome{SubtaskResult: res}
	after := takeSnapshot(eng.Root)
	out.Changed = after.changedSince(before)
	for _, f := range out.Changed {
		if !m.role.Can(roles.ToolEdit) || !eng.MayWrite(f) {
			out.Outside = append(out.Outside, f)
		}
	}
	return out, err
}

// roleEvent selects and adapts the events of a role's loop for the session's
// UI. Events that would end or reset the session's own run are dropped.
func roleEvent(ev agent.Event, step int) (agent.Event, bool) {
	switch ev.Kind {
	case agent.EventToolStart, agent.EventToolEnd:
		// Providers may number calls per conversation: keep roles apart.
		ev.ToolID = fmt.Sprintf("r%d:%s", step, ev.ToolID)
		return ev, true
	case agent.EventState:
		switch ev.State {
		case agent.StateThinking, agent.StateStreaming, agent.StateExecuting, agent.StateCompacting:
			return ev, true
		}
	case agent.EventError:
		var lim agent.ErrLimit
		return ev, !errors.As(ev.Err, &lim)
	case agent.EventStreamDelta, agent.EventReasoningDelta, agent.EventAssistantText,
		agent.EventStreamReset, agent.EventSystem, agent.EventCompacted:
		return ev, true
	}
	return ev, false
}

// attach queues a role's report as context for the user's next message, so
// "fix the first two" works.
func (a *App) attach(tag, text string) {
	a.mu.Lock()
	a.shellContext = append(a.shellContext, fmt.Sprintf("<%s>\n%s\n</%s>", tag, text, tag))
	a.mu.Unlock()
}

// ---- /review ----

// cmdReview runs the reviewer on the uncommitted changes.
func (a *App) cmdReview(_ []string, raw string) (string, bool) {
	a.startRoles(func(ctx context.Context) error { return a.review(ctx, raw) })
	return "", false
}

// startRoles runs fn in the background with the session connected; typed
// messages are refused meanwhile because no conversation is listening.
func (a *App) startRoles(fn func(ctx context.Context) error) {
	a.runBackground(func(ctx context.Context) error {
		if err := a.ensureConnected(ctx); err != nil {
			return err
		}
		a.setRolesActive(true)
		defer a.setRolesActive(false)
		return fn(ctx)
	})
}

// setRolesActive marks that roles, not the session's loop, are running.
func (a *App) setRolesActive(on bool) {
	a.mu.Lock()
	a.rolesActive = on
	a.mu.Unlock()
}

// review asks the reviewer about the pending changes and, or, request.
func (a *App) review(ctx context.Context, request string) error {
	m, err := a.member(ctx, roleReviewer)
	if err != nil {
		return err
	}
	// Leave most of the window for reading the code around the change.
	diff := a.pendingChanges(ctx, min(max(m.target.limits.ContextLimit, 8_000), 120_000))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if diff == "" && request == "" {
		a.emit(agent.Event{Kind: agent.EventSystem, Text: "nothing to review: no uncommitted changes here. Say what to look at: /review <files or question>"})
		return nil
	}
	var brief strings.Builder
	if request != "" {
		fmt.Fprintf(&brief, "What to review:\n%s\n\n", a.expandMentions(request))
	} else {
		brief.WriteString("Review the uncommitted changes below.\n\n")
	}
	if l := a.currentLoop(); l != nil && l.Goal() != "" {
		fmt.Fprintf(&brief, "Goal of the session, which the changes may be part of:\n%s\n\n", l.Goal())
	}
	if diff != "" {
		brief.WriteString(diff)
	}
	c := a.newCrew()
	out, err := c.run(ctx, m, brief.String(), nil)
	if err != nil {
		return err
	}
	a.attach("review", out.Answer)
	msg := "review done · " + c.meter.String()
	if a.Interactive() {
		msg += "\nIt will be included with your next message, e.g. \"fix these\"."
	}
	a.emit(agent.Event{Kind: agent.EventSystem, Text: msg})
	return nil
}

// pendingChanges describes the workspace's uncommitted changes: the diff of
// tracked files and the names of new ones ("" outside git, or when clean).
func (a *App) pendingChanges(ctx context.Context, maxBytes int) string {
	eng := tools.NewReadOnlyEngine(a.Workspace(), maxBytes)
	git := func(args string) string {
		res := eng.RunShell(ctx, "git --no-pager "+args+" 2>/dev/null", 30*time.Second)
		if res.Status != tools.StatusSuccess || res.Stdout == "(no output)" {
			return ""
		}
		return strings.TrimSpace(res.Stdout)
	}
	base := ""
	if git("rev-parse --verify HEAD") != "" {
		base = " HEAD"
	}
	var b strings.Builder
	if d := git("diff --no-ext-diff --relative" + base + " -- ."); d != "" {
		fmt.Fprintf(&b, "<diff>\n%s\n</diff>\n", d)
	}
	if n := git("ls-files --others --exclude-standard -- ."); n != "" {
		fmt.Fprintf(&b, "New files, not in the diff (read them):\n%s\n", clipLines(n, 100))
	}
	return b.String()
}

// clipLines keeps the first n lines of s and counts the rest.
func clipLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n], "\n") + fmt.Sprintf("\n… and %d more", len(lines)-n)
}

// ---- /team ----

// teamUsage explains /team.
const teamUsage = "usage: /team [+role | -role]... <goal> — separate agents code, test, review and document it\n" +
	"  /team -documenter fix the login bug     leaves a role out of this run\n" +
	"  /roles shows the roles; /roles <name> on|off changes the usual team"

// cmdTeam runs a pipeline of roles on a goal: code, checks (until they
// pass), finish.
func (a *App) cmdTeam(_ []string, raw string) (string, bool) {
	changes, goal := parseTeamArgs(raw)
	if goal == "" {
		return teamUsage, false
	}
	list, err := a.lineup(changes)
	if err != nil {
		return "✗ " + err.Error() + "\n(if the goal itself starts with + or -, put -- before it)", false
	}
	a.engine.Checkpoint(firstLine("/team "+raw, 60))
	a.startRoles(func(ctx context.Context) error { return a.team(ctx, list, a.expandMentions(goal)) })
	return "", false
}

// Tester verdicts.
const (
	verdictPass = "PASS"
	verdictFail = "FAIL"
)

var verdictRe = regexp.MustCompile(`(?im)^\W*VERDICT\W+(PASS|FAIL)\b`)

// verdict returns the last verdict line of a tester's report ("" = none).
func verdict(report string) string {
	m := verdictRe.FindAllStringSubmatch(report, -1)
	if len(m) == 0 {
		return ""
	}
	return strings.ToUpper(m[len(m)-1][1])
}

// verdictAsk ends the brief of every check.
const verdictAsk = "End your final message with exactly one line: VERDICT: PASS or VERDICT: FAIL. FAIL sends the work back to be fixed."

// checkVerdict returns the check on a role's report: it must hold a verdict,
// and a role that can run commands must have run one.
func checkVerdict(r roles.Role) func(agent.SubtaskResult) string {
	return func(res agent.SubtaskResult) string {
		switch {
		case !hasEvidence(r, res):
			return "[harness] You have not run anything, so there is no evidence yet. Run the tests now, then report and end with VERDICT: PASS or VERDICT: FAIL."
		case verdict(res.Answer) == "":
			return "[harness] Your report has no verdict. Repeat the report and end with exactly one line: VERDICT: PASS or VERDICT: FAIL."
		}
		return ""
	}
}

// hasEvidence reports whether a role that can run commands ran one. Without
// it a verdict is an opinion, not a test.
func hasEvidence(r roles.Role, res agent.SubtaskResult) bool {
	return !r.Can(roles.ToolShell) || res.Ran["execute_shell"] > 0
}

// errTeamNotDone makes a run that did not pass count as failed: it pauses the
// queue and gives headless runs a non-zero exit code.
type errTeamNotDone struct{ reason string }

// Error implements error.
func (e *errTeamNotDone) Error() string { return e.reason }

// teamRun is the state of one /team run.
type teamRun struct {
	a    *App
	c    *crew
	goal string
	// work is the coder's last message ("" without a coder).
	work string
	// touched lists files changed by the coder; written those by each check.
	touched []string
	written map[string][]string
	// reworked lists files the coder fixed since each check last ran.
	reworked map[string][]string
	// reports holds the last report of each check, and order their names.
	reports map[string]string
	order   []string
	notes   []string
	outcome string
}

// step runs one role and notes changes outside its permissions.
func (t *teamRun) step(ctx context.Context, m crewMember, brief string, check func(agent.SubtaskResult) string) (roleOutcome, error) {
	out, err := t.c.run(ctx, m, brief, check)
	if len(out.Outside) > 0 {
		t.notes = append(t.notes, fmt.Sprintf("%s changed files outside its permissions through the shell: %s", m.role.Name, joinFiles(out.Outside)))
	}
	return out, err
}

// files lists what the run has changed so far.
func (t *teamRun) files() []string {
	out := t.touched
	for _, f := range t.written {
		out = union(out, f)
	}
	return out
}

// brief describes the work so far to a check or finishing role. withDiff
// adds the uncommitted changes, for roles that cannot run git.
func (t *teamRun) brief(ctx context.Context, m crewMember, withDiff bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Goal:\n%s", t.goal)
	if t.work != "" {
		fmt.Fprintf(&b, "\n\nThe coder says:\n%s", t.work)
	} else {
		b.WriteString("\n\nThe work is already in the workspace.")
	}
	if files := t.files(); len(files) > 0 {
		fmt.Fprintf(&b, "\n\nFiles changed so far:\n%s", clipLines(strings.Join(files, "\n"), 100))
	}
	if withDiff {
		// Leave most of the window for reading the code around the change.
		if d := t.a.pendingChanges(ctx, min(max(m.target.limits.ContextLimit, 8_000), 120_000)); d != "" {
			fmt.Fprintf(&b, "\n\nAll uncommitted changes, which may include older ones:\n%s", d)
		}
	}
	return b.String()
}

// check runs one checking role and returns its verdict. An unusable verdict
// is an error.
func (t *teamRun) check(ctx context.Context, m crewMember) (string, error) {
	name := m.role.Name
	brief := t.brief(ctx, m, t.work == "" || !m.role.Can(roles.ToolShell))
	if edited := intersect(t.reworked[name], t.written[name]); len(edited) > 0 {
		brief += "\n\nThe coder edited tests you wrote (" + joinFiles(edited) + "). Check that they were not weakened."
	}
	if last := t.reports[name]; last != "" {
		brief += "\n\nYour previous report on an earlier version of this work:\n" + last
	}
	out, err := t.step(ctx, m, brief+"\n\n"+verdictAsk, checkVerdict(m.role))
	if err != nil {
		return "", err
	}
	if t.reports[name] == "" {
		t.order = append(t.order, name)
	}
	t.reports[name] = out.Answer
	delete(t.reworked, name)
	t.written[name] = union(t.written[name], out.Changed)
	v := verdict(out.Answer)
	if v == "" || !hasEvidence(m.role, out.SubtaskResult) {
		t.outcome = "the " + name + " gave no usable verdict"
		return "", &errTeamNotDone{"team stopped: the " + name + " ran no tests or gave no verdict"}
	}
	return v, nil
}

// team is the /team flow. Roles run one at a time in the same workspace, each
// with a fresh context. After a failed check the coder fixes the work and
// every check starts again, because the fix may break what passed before.
func (a *App) team(ctx context.Context, list []roles.Role, goal string) (err error) {
	members, err := a.connectTeam(ctx, list)
	if err != nil {
		return err
	}
	a.mu.Lock()
	rounds := max(a.cfg.Team.MaxRounds, 1)
	a.mu.Unlock()
	a.emit(agent.Event{Kind: agent.EventSystem, Text: "team: " + lineupText(list)})
	if members.coder != nil {
		var same []string
		for _, m := range members.checks {
			if m.target.String() == members.coder.target.String() {
				same = append(same, m.role.Name)
			}
		}
		if len(same) > 0 {
			a.emit(agent.Event{Kind: agent.EventSystem, Text: fmt.Sprintf("tip: %s runs on the same model as %s, so they share blind spots — /roles %s <provider/model> sets another",
				strings.Join(same, " and "), members.coder.role.Name, same[0])})
		}
	}

	t := &teamRun{a: a, c: a.newCrew(), goal: goal, outcome: "stopped early", written: map[string][]string{}, reworked: map[string][]string{}, reports: map[string]string{}}
	start := takeSnapshot(a.Workspace())
	defer func() { a.teamReport(t, start, err) }()

	if members.coder != nil {
		work, err := t.step(ctx, *members.coder, "Goal:\n"+goal, nil)
		if err != nil {
			return err
		}
		if len(work.Changed) == 0 && !start.partial {
			t.outcome = "the coder changed nothing"
			return &errTeamNotDone{"team stopped: the coder changed no files"}
		}
		t.work, t.touched = work.Answer, work.Changed
	}

	round := 1
	for i := 0; i < len(members.checks); {
		m := members.checks[i]
		t.outcome = "stopped before the " + m.role.Name + " was done"
		v, err := t.check(ctx, m)
		if err != nil {
			return err
		}
		if v == verdictPass {
			i++
			continue
		}
		if members.coder == nil {
			t.outcome = "the " + m.role.Name + " found defects"
			return &errTeamNotDone{"team stopped: the " + m.role.Name + " found defects, and this team has no coder to fix them"}
		}
		if round >= rounds {
			t.outcome = fmt.Sprintf("still failing after %d round(s)", round)
			return &errTeamNotDone{fmt.Sprintf("team stopped: the %s still finds defects after %d round(s)", m.role.Name, round)}
		}
		t.outcome = "stopped while fixing defects"
		fix, err := t.step(ctx, *members.coder, fmt.Sprintf("Goal:\n%s\n\nYou implemented this earlier. Files changed so far:\n%s\n\nThe %s found defects. Fix them:\n%s",
			goal, clipLines(strings.Join(t.files(), "\n"), 100), m.role.Name, t.reports[m.role.Name]), nil)
		if err != nil {
			return err
		}
		t.work = fix.Answer
		for _, c := range members.checks {
			t.reworked[c.role.Name] = union(t.reworked[c.role.Name], fix.Changed)
		}
		t.touched = union(t.touched, fix.Changed)
		round, i = round+1, 0
	}
	passed := "done, not checked: this team had no tester or reviewer"
	if len(members.checks) > 0 {
		passed = fmt.Sprintf("%s passed it (round %d)", strings.Join(t.order, " and "), round)
	}
	t.outcome = passed

	for _, m := range members.finishes {
		out, err := t.step(ctx, m, t.brief(ctx, m, t.work == ""), nil)
		if err != nil {
			t.outcome = passed + ", but the " + m.role.Name + " did not finish"
			return err
		}
		t.written[m.role.Name] = out.Changed
	}
	return nil
}

// teamReport shows the result of a team run and attaches it to the next
// message.
func (a *App) teamReport(t *teamRun, start snapshot, err error) {
	outcome := t.outcome
	if err != nil && errors.Is(err, context.Canceled) {
		outcome = "stopped by you"
	}
	var budget *errBudget
	if errors.As(err, &budget) {
		outcome += ": " + budget.reason
	}
	end := takeSnapshot(a.Workspace())
	var b strings.Builder
	fmt.Fprintf(&b, "team result: %s\n  spent    %s\n", outcome, t.c.meter)
	if files := end.changedSince(start); len(files) > 0 {
		fmt.Fprintf(&b, "  changed  %s\n", joinFiles(files))
	}
	for _, n := range t.notes {
		fmt.Fprintf(&b, "  ⚠ %s\n", n)
	}
	report := strings.TrimSpace(b.String())
	a.emit(agent.Event{Kind: agent.EventSystem, Text: report + "\n/diff shows the changes · /undo reverts the edits (not changes made by shell commands)"})
	ctxText := "A team of agents worked on this goal: " + t.goal + "\n" + report
	for _, name := range t.order {
		ctxText += "\n\nLast " + name + " report:\n" + t.reports[name]
	}
	a.attach("team_result", ctxText)
}

// joinFiles lists paths on one line, clipped.
func joinFiles(files []string) string {
	const n = 12
	if len(files) <= n {
		return strings.Join(files, ", ")
	}
	return strings.Join(files[:n], ", ") + fmt.Sprintf(" and %d more", len(files)-n)
}

// union returns the sorted distinct elements of a and b.
func union(a, b []string) []string {
	out := slices.Concat(a, b)
	slices.Sort(out)
	return slices.Compact(out)
}

// intersect returns the elements of a that are also in b.
func intersect(a, b []string) []string {
	var out []string
	for _, x := range a {
		if slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

// ---- /roles ----

// cmdRoles lists roles, shows one, sets its model, or puts it in or out of
// the usual team.
func (a *App) cmdRoles(args []string, _ string) (string, bool) {
	if len(args) == 0 {
		return a.rolesText(), false
	}
	if len(args) == 2 && (strings.EqualFold(args[1], "on") || strings.EqualFold(args[1], "off")) {
		return a.setTeamRole(args[0], strings.EqualFold(args[1], "on")), false
	}
	r, err := roles.Find(a.Workspace(), args[0])
	if err != nil {
		return "✗ " + err.Error(), false
	}
	if len(args) == 1 {
		return fmt.Sprintf("%s — %s\n  model  %s\n  can    %s\n  file   %s\nset its model with /roles %s <provider/model>, or \"default\"; on or off puts it in or out of /team",
			r.Name, r.Description, a.roleModelText(r), rolePermissions(r), r.Source, r.Name), false
	}
	ref := args[1]
	if strings.EqualFold(ref, "default") {
		ref = ""
	} else {
		// A model the session's provider serves may be given without the
		// provider; store the full name so it keeps its meaning later.
		a.mu.Lock()
		if contains(a.models, ref) {
			ref = a.cfg.Provider + "/" + ref
		}
		a.mu.Unlock()
		name, model := splitProviderModel(ref)
		if _, _, err := a.resolveSpec(name); err != nil {
			return "✗ " + err.Error() + "\nwrite the model as provider/model, e.g. deepinfra/" + args[1], false
		}
		ref = strings.TrimSuffix(name+"/"+model, "/")
	}
	a.mu.Lock()
	models := map[string]string{}
	for k, v := range a.cfg.RoleModels {
		models[k] = v
	}
	if ref == "" {
		delete(models, r.Name)
	} else {
		models[r.Name] = ref
	}
	a.cfg.RoleModels = models
	cfg := a.cfg
	a.mu.Unlock()
	if err := cfg.SaveState(); err != nil {
		a.log.Warn("save state", "err", err)
	}
	return r.Name + " now uses " + a.roleModelText(r), false
}

// roleModelText names the model a role would run on.
func (a *App) roleModelText(r roles.Role) string {
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	if m := roleModel(cfg, r); m != "" {
		return m
	}
	return "session model (" + cfg.Provider + "/" + firstNonBlank(cfg.Model, "default") + ")"
}

// rolePermissions describes what a role may do.
func rolePermissions(r roles.Role) string {
	out := "read"
	if r.Can(roles.ToolEdit) {
		out += ", edit"
		if len(r.Write) > 0 {
			out += " (" + strings.Join(r.Write, " ") + ")"
		}
	}
	if r.Can(roles.ToolShell) {
		out += ", run commands"
	}
	return out
}

// rolesText renders the role list.
func (a *App) rolesText() string {
	list := roles.Discover(a.Workspace())
	if len(list) == 0 {
		return "no roles. Add <name>.md files to " + strings.Join(branding.Current().Roles.GlobalDirs, ", ")
	}
	var b strings.Builder
	if team, err := a.lineup(nil); err != nil {
		fmt.Fprintf(&b, "/team cannot run: %v\n", err)
	} else {
		fmt.Fprintf(&b, "/team runs %s\n", lineupText(team))
	}
	b.WriteString("roles only work in /team and /review, never on a normal message\n")
	for _, r := range list {
		if r.Err != nil {
			fmt.Fprintf(&b, "  %-11s ✗ %v (%s)\n", r.Name, r.Err, r.Source)
			continue
		}
		fmt.Fprintf(&b, "  %-11s %s\n  %-11s %s · %s\n", r.Name, r.Description, "", a.roleModelText(r), rolePermissions(r))
	}
	b.WriteString("/roles <name> <provider/model> changes a model · /roles <name> on|off changes the usual team · /team +role or -role changes one run")
	return b.String()
}
