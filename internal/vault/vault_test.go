package vault

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"sutracoder/internal/branding"
)

func TestGetUsesV1PathExplicitContextAndCaches(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/v1/secrets/sutracoder/KEY":
			_, _ = w.Write([]byte(`{"value":"v1"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Token: "tok"}
	for i := 0; i < 3; i++ {
		v, err := c.Get(context.Background(), "sutracoder", "KEY")
		if err != nil || v != "v1" {
			t.Fatalf("get = %q %v", v, err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("expected cached lookups, server hits = %d", hits.Load())
	}
	if _, err := c.Get(context.Background(), "", "KEY"); err == nil {
		t.Fatal("empty context must be rejected (contexts are explicit)")
	}
	if _, err := c.Get(context.Background(), "default", "KEY"); err == nil {
		t.Fatal("404 must be an error")
	}
}

// fakeVault mimics the edgevault v2 Worker: listings, records, 401/403/404
// with {"detail": ...} bodies. data maps context → key → value.
func fakeVault(t *testing.T, data map[string]map[string]string, allowed map[string]bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok","version":"2.0.0"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"detail":"Unauthorized"}`))
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/secrets/"), "/")
		if allowed != nil && !allowed[parts[0]] {
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`{"detail":"Context is not authorized"}`))
			return
		}
		ctxData := data[parts[0]]
		if len(parts) == 1 {
			keys := make([]string, 0, len(ctxData))
			for k := range ctxData {
				keys = append(keys, k)
			}
			b, _ := json.Marshal(map[string]any{"context": parts[0], "keys": keys, "count": len(keys)})
			_, _ = w.Write(b)
			return
		}
		gets.Add(1)
		v, ok := ctxData[parts[1]]
		if !ok {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"detail":"Secret not found"}`))
			return
		}
		b, _ := json.Marshal(map[string]string{"context": parts[0], "key": parts[1], "value": v, "label": "x"})
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv, &gets
}

// useVault points the process-wide client at srv with token tok.
func useVault(t *testing.T, srv *httptest.Server, tok string) {
	t.Helper()
	defaultOnce = sync.Once{}
	t.Setenv("VAULT_URL", srv.URL)
	t.Setenv("VAULT_TOKEN", tok)
	t.Setenv(branding.Current().Env("VAULT_TOKEN"), "")
	t.Cleanup(func() { defaultOnce = sync.Once{}; defaultClient = nil })
}

// TestResolveOrderEnvThenContexts checks env first, then the contexts in
// order, preferring the KEY_ name, and that misses cost no GET.
func TestResolveOrderEnvThenContexts(t *testing.T) {
	srv, gets := fakeVault(t, map[string]map[string]string{
		"default": {"KEY_GROQ": "from-default", "B_KEY": "legacy"},
	}, nil)
	useVault(t, srv, "tok")
	t.Setenv("A_KEY", "")

	v, src := Resolve(context.Background(), []string{"A_KEY"}, []string{"KEY_GROQ", "B_KEY"}, []string{"sutracoder", "default"})
	if v != "from-default" || src.String() != "vault default/KEY_GROQ" {
		t.Fatalf("resolve = %q %s", v, src)
	}
	if gets.Load() != 1 {
		t.Fatalf("misses should be answered by the listing; value GETs = %d", gets.Load())
	}
	if src, ok := Locate(context.Background(), []string{"B_KEY"}, []string{"sutracoder", "default"}); !ok || src.Name != "default/B_KEY" || gets.Load() != 1 {
		t.Fatalf("locate = %+v %v (gets %d)", src, ok, gets.Load())
	}
	if src, found, known := Peek([]string{"KEY_GROQ"}, []string{"sutracoder", "default"}); !found || !known || src.Name != "default/KEY_GROQ" {
		t.Fatalf("peek = %+v %v %v", src, found, known)
	}
	t.Setenv("A_KEY", "env-wins")
	if v, src := Resolve(context.Background(), []string{"A_KEY"}, []string{"KEY_GROQ"}, []string{"default"}); v != "env-wins" || src.Kind != "env" {
		t.Fatalf("env should win: %q %s", v, src)
	}
	if v, err := ResolveRef(context.Background(), "vault:default/B_KEY", nil); err != nil || v != "legacy" {
		t.Fatalf("ref = %q %v", v, err)
	}
	if v, _ := ResolveRef(context.Background(), "env:A_KEY", nil); v != "env-wins" {
		t.Fatalf("env ref = %q", v)
	}
	if ver, err := Default().Health(context.Background()); err != nil || ver != "2.0.0" {
		t.Fatalf("health = %q %v", ver, err)
	}
}

// TestRejectedTokenStopsLookups reports a 401 once, clearly, and never asks
// again.
func TestRejectedTokenStopsLookups(t *testing.T) {
	srv, _ := fakeVault(t, map[string]map[string]string{"default": {"KEY_X": "v"}}, nil)
	useVault(t, srv, "wrong")
	if v, _ := Resolve(context.Background(), nil, []string{"KEY_X"}, []string{"sutracoder", "default"}); v != "" {
		t.Fatalf("resolved with a bad token: %q", v)
	}
	if err := Down(); err == nil || !strings.Contains(err.Error(), "VAULT_TOKEN") {
		t.Fatalf("down = %v", err)
	}
	if _, err := Default().Get(context.Background(), "default", "KEY_X"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("get after 401 = %v", err)
	}
}

// TestForbiddenContextIsSkipped moves on past a context the token may not
// read.
func TestForbiddenContextIsSkipped(t *testing.T) {
	srv, _ := fakeVault(t, map[string]map[string]string{
		"sutracoder": {"KEY_X": "hidden"}, "default": {"KEY_X": "shared"},
	}, map[string]bool{"default": true})
	useVault(t, srv, "tok")
	if v, src := Resolve(context.Background(), nil, []string{"KEY_X"}, []string{"sutracoder", "default"}); v != "shared" || src.Name != "default/KEY_X" {
		t.Fatalf("resolve = %q %+v", v, src)
	}
	if Down() != nil {
		t.Fatal("a 403 must not stop other lookups")
	}
}

// TestOwnTokenWinsOverSharedToken checks the token order: the app's own token
// (environment, then file) before the shared one (environment, then file).
func TestOwnTokenWinsOverSharedToken(t *testing.T) {
	own := branding.Current().Env("VAULT_TOKEN")
	for _, tc := range []struct {
		name, ownEnv, ownFile, sharedEnv, sharedFile, want, wantName string
	}{
		{"own env first", "oe", "of", "se", "sf", "oe", own},
		{"own file before shared env", "", "of", "se", "sf", "of", own},
		{"shared env", "", "", "se", "sf", "se", "VAULT_TOKEN"},
		{"shared file last", "", "", "", "sf", "sf", "VAULT_TOKEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			rest, ok := strings.CutPrefix(branding.Current().VaultEnvFile, "~/")
			if !ok {
				t.Skip("brand has no home-relative vault_env_file")
			}
			path := filepath.Join(home, rest)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			content := "VAULT_URL=https://file\nVAULT_TOKEN=" + tc.sharedFile + "\n" + own + "=" + tc.ownFile + "\n"
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("VAULT_URL", "")
			t.Setenv("VAULT_TOKEN", tc.sharedEnv)
			t.Setenv(own, tc.ownEnv)
			c := FromEnv()
			if c == nil || c.Token != tc.want || c.TokenName != tc.wantName || c.BaseURL != "https://file" {
				t.Fatalf("client = %+v", c)
			}
		})
	}
}

func TestParseEnvFile(t *testing.T) {
	content := "# c\nexport VAULT_URL=\"https://x\"\nVAULT_TOKEN='t'\n"
	if parseEnvFile(content, "VAULT_URL") != "https://x" || parseEnvFile(content, "VAULT_TOKEN") != "t" {
		t.Fatal("env file parse")
	}
}
