package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"sutracoder/internal/app"
	"sutracoder/internal/config"
)

// TestHeadlessPrintsBackgroundCommands: commands that answer from the
// background print to stdout before the program exits.
func TestHeadlessPrintsBackgroundCommands(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(w, `{"data":[{"id":"some-model"}]}`)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	for line, want := range map[string]string{
		"/models": "some-model", "/diff": "not a git repository\n", "!echo hello": "\nhello\n",
	} {
		cfg := config.Defaults()
		cfg.DataDir, cfg.Workspace = t.TempDir(), t.TempDir()
		cfg.Provider = "mine"
		cfg.Providers = map[string]config.ProviderConfig{"mine": {BaseURL: srv.URL + "/v1", Local: true}}
		out, code := captureStdout(t, func() int {
			return runHeadless(app.New(cfg, nil, nil, app.Options{Headless: true}), "", line, true)
		})
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("%s: exit %d, output %q, want %q", line, code, out, want)
		}
	}
}

// captureStdout runs fn and returns what it printed.
func captureStdout(t *testing.T, fn func() int) (string, int) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	code := fn()
	_ = w.Close()
	out, _ := io.ReadAll(r)
	return string(out), code
}
