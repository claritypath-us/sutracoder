package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRoleEngineWriteLimits covers allowed, forbidden and link-disguised
// targets, and that supervision and undo carry over from the session.
func TestRoleEngineWriteLimits(t *testing.T) {
	main := NewEngine(t.TempDir())
	_ = os.MkdirAll(filepath.Join(main.Root, "src"), 0o755)
	_ = os.WriteFile(filepath.Join(main.Root, "src", "a.go"), []byte("code"), 0o644)
	_ = os.Symlink("src", filepath.Join(main.Root, "tests"))
	_ = os.Symlink("src/a.go", filepath.Join(main.Root, "a_test.go"))
	main.Checkpoint("run")
	r, err := main.NewRoleEngine(true, false, []string{"**/*_test.go", "**/tests/**"})
	if err != nil {
		t.Fatal(err)
	}
	try := func(path string) Result {
		args, _ := json.Marshal(map[string]string{"path": path, "content": "new"})
		return r.Run(context.Background(), "write_file", args)
	}
	for _, p := range []string{"src/a.go", "tests/a.go", "tests/new.go", "a_test.go", filepath.Join(main.Root, "src/a.go")} {
		if res := try(p); res.Status != StatusFailure || !strings.Contains(res.Stderr, "may not change") {
			t.Errorf("%s: %+v", p, res)
		}
	}
	if res := try("src/b_test.go"); res.Status != StatusSuccess {
		t.Fatalf("allowed write failed: %+v", res)
	}
	if r.Tool("execute_shell") != nil {
		t.Fatal("shell granted")
	}
	if _, files, err := main.Undo(); err != nil || len(files) != 1 {
		t.Fatalf("undo through the session engine: %v %v", files, err)
	}
	main.Supervised = true
	r, _ = main.NewRoleEngine(true, true, nil)
	if res := try("x.txt"); res.ToolError != "user declined execution" {
		t.Fatalf("supervised role wrote without approval: %+v", res)
	}
}
