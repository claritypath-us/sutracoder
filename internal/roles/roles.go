// Package roles loads agent roles: markdown files whose YAML frontmatter
// sets a sub-agent's model and permissions and whose body is its system
// prompt. /review and /team run them.
//
// Files are found like skills and commands: project folders first, then
// global folders, then the brand's bundled roles/. The first file of a given
// name wins.
package roles

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"sutracoder/internal/branding"
)

// Tool groups a role may be given.
const (
	ToolRead  = "read"
	ToolEdit  = "edit"
	ToolShell = "shell"
)

// Stages of a /team run.
const (
	// StageCode writes the change.
	StageCode = "code"
	// StageCheck judges it with a pass or fail verdict.
	StageCheck = "check"
	// StageFinish runs once every check has passed.
	StageFinish = "finish"
)

// defaultMaxTurns bounds a role that sets no max_turns.
const defaultMaxTurns = 40

// Role is one loaded role.
type Role struct {
	// Name is the file name without .md.
	Name string `yaml:"-"`
	// Description says what the role is for.
	Description string `yaml:"description"`
	// Model is "provider/model" ("" = the session's model).
	Model string `yaml:"model"`
	// Stage is when /team runs the role: code, check or finish ("" = the role
	// cannot join a team).
	Stage string `yaml:"stage"`
	// Tools lists the granted groups: read (always on), edit, shell.
	Tools []string `yaml:"tools"`
	// Write limits edits to files matching these globs (empty = any file).
	Write []string `yaml:"write"`
	// MaxTurns bounds model calls per run.
	MaxTurns int `yaml:"max_turns"`
	// Prompt is the role's system prompt.
	Prompt string `yaml:"-"`
	// Source is the file the role came from.
	Source string `yaml:"-"`
	// Err is why the file is unusable. A broken file still shadows roles of
	// the same name, so a typo never silently runs a different role.
	Err error `yaml:"-"`
}

// Can reports whether the role has a tool group.
func (r Role) Can(tool string) bool {
	for _, t := range r.Tools {
		if t == tool {
			return true
		}
	}
	return tool == ToolRead
}

// Discover returns the roles available in a workspace, sorted by name.
func Discover(root string) []Role {
	b := branding.Current()
	type source struct {
		fsys  fs.FS
		label string
	}
	var sources []source
	for _, d := range b.Roles.ProjectDirs {
		if dir := branding.ExpandDir(d, root); dir != "" {
			sources = append(sources, source{os.DirFS(dir), dir})
		}
	}
	for _, d := range b.Roles.GlobalDirs {
		if dir := branding.ExpandDir(d, ""); dir != "" {
			sources = append(sources, source{os.DirFS(dir), dir})
		}
	}
	if b.Roles.Bundled {
		for _, l := range b.Layers() {
			if sub, err := fs.Sub(l.FS, "roles"); err == nil {
				sources = append(sources, source{sub, path.Join(l.Label, "roles")})
			}
		}
	}
	seen := map[string]bool{}
	var out []Role
	for _, src := range sources {
		files, _ := fs.Glob(src.fsys, "*.md")
		for _, f := range files {
			name := strings.ToLower(strings.TrimSuffix(f, ".md"))
			if seen[name] {
				continue
			}
			seen[name] = true
			data, err := fs.ReadFile(src.fsys, f)
			r := Role{Err: err}
			if err == nil {
				r = parse(data)
			}
			r.Name = name
			r.Source = path.Join(filepath.ToSlash(src.label), f)
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Find returns the named role, or an error naming what is wrong.
func Find(root, name string) (Role, error) {
	for _, r := range Discover(root) {
		if r.Name == strings.ToLower(name) {
			if r.Err != nil {
				return r, fmt.Errorf("role %s (%s): %w", r.Name, r.Source, r.Err)
			}
			return r, nil
		}
	}
	return Role{}, fmt.Errorf("no role named %q — see /roles", name)
}

// parse reads one role file. Unknown keys are errors: a misspelled
// permission must not be ignored.
func parse(data []byte) Role {
	var r Role
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	head, body, ok := "", text, false
	if strings.HasPrefix(text, "---\n") {
		head, body, ok = strings.Cut(text[4:], "\n---\n")
	}
	if !ok {
		r.Err = errors.New("must start with a --- frontmatter block")
		return r
	}
	dec := yaml.NewDecoder(bytes.NewReader([]byte(head)))
	dec.KnownFields(true)
	if err := dec.Decode(&r); err != nil {
		return Role{Err: fmt.Errorf("frontmatter: %w", err)}
	}
	r.Prompt = strings.TrimSpace(body)
	if r.MaxTurns <= 0 {
		r.MaxTurns = defaultMaxTurns
	}
	for _, t := range r.Tools {
		if t != ToolRead && t != ToolEdit && t != ToolShell {
			r.Err = fmt.Errorf("unknown tool group %q (want read, edit or shell)", t)
		}
	}
	switch r.Stage {
	case "", StageCode, StageCheck, StageFinish:
	default:
		r.Err = fmt.Errorf("unknown stage %q (want code, check or finish)", r.Stage)
	}
	switch {
	case r.Prompt == "":
		r.Err = errors.New("has no instructions after the frontmatter")
	case r.Stage == StageCode && !r.Can(ToolEdit):
		r.Err = errors.New("has stage code but not the edit tool group")
	case len(r.Write) > 0 && !r.Can(ToolEdit):
		r.Err = errors.New("sets write but not the edit tool group")
	}
	return r
}
