package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestConfiguredTeamBeatsRemembered: [team] roles in the config file wins
// over the line-up remembered from /roles; without it the memory applies.
func TestConfiguredTeamBeatsRemembered(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	if err := (Config{DataDir: dir, TeamRoles: []string{"coder"}}).SaveState(); err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]string{
		"[team]\nroles = [\"coder\", \"tester\"]\n": "",
		"[team]\nmax_rounds = 2\n":                  "coder",
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		_ = os.WriteFile(path, []byte(body), 0o644)
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		cfg.DataDir = dir
		cfg.ApplyState()
		if got := strings.Join(cfg.TeamRoles, " "); got != want {
			t.Errorf("%q: remembered team = %q, want %q", body, got, want)
		}
	}
}
