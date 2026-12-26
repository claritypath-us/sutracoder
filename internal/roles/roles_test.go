package roles

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBundledRoles loads the shipped roles and checks their permissions.
func TestBundledRoles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	want := map[string]struct {
		edit, shell, limited bool
	}{
		"coder": {true, true, false}, "tester": {true, true, true},
		"documenter": {true, false, true}, "reviewer": {false, false, false},
	}
	list := Discover(root)
	if len(list) != len(want) {
		t.Fatalf("roles = %+v", list)
	}
	for _, r := range list {
		w, ok := want[r.Name]
		if !ok || r.Err != nil || r.Description == "" || r.Stage == "" || r.Prompt == "" {
			t.Fatalf("%s: %+v", r.Name, r)
		}
		if r.Can(ToolEdit) != w.edit || r.Can(ToolShell) != w.shell || (len(r.Write) > 0) != w.limited || !r.Can(ToolRead) {
			t.Errorf("%s permissions: %+v", r.Name, r)
		}
	}
}

// TestProjectRoleShadowsAndErrors: a project file replaces the bundled role,
// and a broken one fails instead of falling back.
func TestProjectRoleShadowsAndErrors(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	dir := filepath.Join(root, ".sutracoder", "roles")
	_ = os.MkdirAll(dir, 0o755)
	put := func(body string) { _ = os.WriteFile(filepath.Join(dir, "tester.md"), []byte(body), 0o644) }
	put("---\ndescription: mine\nmodel: a/b\n---\nTest it.")
	if r, err := Find(root, "Tester"); err != nil || r.Model != "a/b" || r.Prompt != "Test it." || r.Can(ToolShell) {
		t.Fatalf("role = %+v err=%v", r, err)
	}
	for body, want := range map[string]string{
		"no header":                       "frontmatter",
		"---\nwrites: [x]\n---\nhi":       "writes",
		"---\ntools: [sudo]\n---\nhi":     "sudo",
		"---\ntools: [read]\n---\n":       "no instructions",
		"---\nstage: later\n---\nhi":      "stage",
		"---\nstage: code\n---\nhi":       "edit",
		"---\nwrite: ['*.md']\n---\nhi\n": "edit",
	} {
		put(body)
		if _, err := Find(root, "tester"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", body, err, want)
		}
	}
}
