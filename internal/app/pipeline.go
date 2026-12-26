package app

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"sutracoder/internal/branding"
	"sutracoder/internal/config"
	"sutracoder/internal/roles"
)

// lineupChange is a +role or -role given to /team.
type lineupChange struct {
	name string
	add  bool
}

var lineupChangeRe = regexp.MustCompile(`^([+-])([A-Za-z][\w-]*)(?:\s+|$)`)

// parseTeamArgs splits "/team" arguments into the leading +role and -role
// changes and the goal. "--" ends the changes, for a goal that starts with
// a dash.
func parseTeamArgs(raw string) (changes []lineupChange, goal string) {
	goal = strings.TrimSpace(raw)
	for {
		if rest, ok := strings.CutPrefix(goal, "--"); ok && (rest == "" || strings.TrimLeft(rest, " \t\n") != rest) {
			return changes, strings.TrimSpace(rest)
		}
		m := lineupChangeRe.FindStringSubmatch(goal)
		if m == nil {
			return changes, goal
		}
		changes = append(changes, lineupChange{name: strings.ToLower(m[2]), add: m[1] == "+"})
		goal = goal[len(m[0]):]
	}
}

// usualLineup returns the roles /team runs without changes: chosen with
// /roles, else the configured ones.
func usualLineup(cfg config.Config) []string {
	if cfg.TeamRoles != nil {
		return slices.Clone(cfg.TeamRoles)
	}
	return slices.Clone(cfg.Team.Roles)
}

// setInLineup returns the line-up with a role added or removed.
func setInLineup(lineup []string, name string, add bool) []string {
	out := slices.DeleteFunc(slices.Clone(lineup), func(n string) bool { return strings.EqualFold(n, name) })
	if add {
		out = append(out, name)
	}
	return out
}

// lineup resolves the usual line-up plus changes to roles in running order.
func (a *App) lineup(changes []lineupChange) ([]roles.Role, error) {
	a.mu.Lock()
	names := usualLineup(a.cfg)
	a.mu.Unlock()
	for _, c := range changes {
		if !c.add {
			// Catch a misspelling, but let a missing role be left out.
			if _, err := roles.Find(a.Workspace(), c.name); err != nil && !slices.Contains(names, c.name) {
				return nil, err
			}
		}
		names = setInLineup(names, c.name, c.add)
	}
	return a.orderRoles(names)
}

// orderRoles loads the named roles and sorts them: code, checks, finish.
// Within a stage the brand's roles keep the brand's order, others follow.
func (a *App) orderRoles(names []string) ([]roles.Role, error) {
	var out []roles.Role
	coders := 0
	for _, n := range names {
		r, err := roles.Find(a.Workspace(), n)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(out, func(o roles.Role) bool { return o.Name == r.Name }) {
			continue
		}
		if r.Stage == "" {
			return nil, fmt.Errorf("role %s (%s) has no team stage: add \"stage: check\" (or code, finish) to its frontmatter", r.Name, r.Source)
		}
		if r.Stage == roles.StageCode {
			coders++
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the team has no roles left")
	}
	if coders > 1 {
		return nil, fmt.Errorf("a team can have only one role that writes the code: leave one out with -<role>")
	}
	brand := branding.Current().Agent.TeamRoles
	rank := func(r roles.Role) int {
		if i := slices.Index(brand, r.Name); i >= 0 {
			return i
		}
		return len(brand)
	}
	stages := []string{roles.StageCode, roles.StageCheck, roles.StageFinish}
	sort.SliceStable(out, func(i, j int) bool {
		si, sj := slices.Index(stages, out[i].Stage), slices.Index(stages, out[j].Stage)
		if si != sj {
			return si < sj
		}
		return rank(out[i]) < rank(out[j])
	})
	return out, nil
}

// lineupText renders roles as "coder → tester".
func lineupText(list []roles.Role) string {
	names := make([]string, len(list))
	for i, r := range list {
		names[i] = r.Name
	}
	return strings.Join(names, " → ")
}

// teamCrew is a line-up connected to its models.
type teamCrew struct {
	// coder is nil when the team only checks or documents existing work.
	coder            *crewMember
	checks, finishes []crewMember
}

// connectTeam connects every role before the first call: a missing key
// should not surface after the coder has been paid for.
func (a *App) connectTeam(ctx context.Context, list []roles.Role) (teamCrew, error) {
	var t teamCrew
	for _, r := range list {
		m, err := a.member(ctx, r.Name)
		if err != nil {
			return t, err
		}
		switch r.Stage {
		case roles.StageCode:
			t.coder = &m
		case roles.StageCheck:
			t.checks = append(t.checks, m)
		default:
			t.finishes = append(t.finishes, m)
		}
	}
	return t, nil
}

// setTeamRole adds a role to the usual line-up or removes it, and remembers
// the choice.
func (a *App) setTeamRole(name string, on bool) string {
	name = strings.ToLower(name)
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	names := usualLineup(cfg)
	if !on && !slices.Contains(names, name) {
		if _, err := roles.Find(a.Workspace(), name); err != nil {
			return "✗ " + err.Error()
		}
	}
	names = setInLineup(names, name, on)
	list, err := a.orderRoles(names)
	if err != nil && (on || len(names) == 0) {
		return "✗ " + err.Error()
	}
	a.mu.Lock()
	a.cfg.TeamRoles = names
	cfg = a.cfg
	a.mu.Unlock()
	if err := cfg.SaveState(); err != nil {
		a.log.Warn("save state", "err", err)
	}
	if err != nil {
		return "/team now runs " + strings.Join(names, ", ") + "\n✗ " + err.Error()
	}
	return "/team now runs " + lineupText(list)
}
