// Package vault resolves API keys from the edgevault vault, a read-only
// Cloudflare Worker that serves secrets by context + key (v2 API):
//
//	GET $VAULT_URL/v1/secrets/<context>        → {"context","keys","count"} (names only)
//	GET $VAULT_URL/v1/secrets/<context>/<key>  → {"context","key","value","label",…}
//	Authorization: Bearer <token>
//
// The token is $<PREFIX>_VAULT_TOKEN, the app's own token (limited to the
// contexts it needs), or else the shared $VAULT_TOKEN.
//
// It is used only when a key is absent from the environment. Every secret is
// addressed as context + key; there is no implicit fallback between contexts,
// so callers pass an explicit ordered list (e.g. ["sutracoder", "default"]).
// Each context is listed once and only keys it actually holds are fetched,
// so a miss costs no request. A network failure or a rejected token stops
// further lookups for the process; everything is cached, so repeated
// /connect calls never re-hit the network. The vault is read-only: keys are
// added by editing the instance's CSVs and redeploying.
package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sutracoder/internal/branding"
)

// ErrNotConfigured is returned when VAULT_URL/VAULT_TOKEN are unavailable.
var ErrNotConfigured = errors.New("vault not configured (VAULT_URL/VAULT_TOKEN)")

// ErrNotFound reports a key absent from a context (HTTP 404).
var ErrNotFound = errors.New("secret not found")

// Client talks to the edgevault vault HTTP API.
type Client struct {
	// BaseURL is the worker URL, e.g. https://edgevault.<acct>.workers.dev.
	BaseURL string
	// Token is the bearer token.
	Token string
	// TokenName is the variable Token came from, for error messages.
	TokenName string
	// HTTPClient overrides the default client (tests inject fakes).
	HTTPClient *http.Client

	mu    sync.Mutex
	cache map[string]cacheEntry
	// lists caches each context's key names (nil entry = listing failed).
	lists map[string]listEntry
	// down short-circuits further lookups after a network failure or a
	// rejected token; downErr says which.
	down    bool
	downErr error
}

type cacheEntry struct {
	value string
	err   error
}

// listEntry is one context's cached key listing.
type listEntry struct {
	keys map[string]bool
	err  error
}

var (
	defaultOnce   sync.Once
	defaultClient *Client
)

// Default returns the process-wide client built from VAULT_URL/VAULT_TOKEN
// (falling back to the brand's vault_env_file), or nil when unconfigured.
func Default() *Client {
	defaultOnce.Do(func() { defaultClient = FromEnv() })
	return defaultClient
}

// SetDefault replaces the process-wide client (nil means unconfigured) and
// returns a func restoring the previous state. It exists for tests of
// packages that resolve keys through Default.
func SetDefault(c *Client) (restore func()) {
	Default()
	prev := defaultClient
	defaultClient = c
	return func() { defaultClient = prev }
}

// FromEnv builds a Client from VAULT_URL/VAULT_TOKEN, falling back to parsing
// the brand's vault_env_file (stock: ~/.config/sutracoder/vault.env) when the variables
// are unset. The app's own token, <PREFIX>_VAULT_TOKEN, wins over the shared
// VAULT_TOKEN wherever either is set. Returns nil when credentials are
// unavailable, so callers degrade gracefully.
func FromEnv() *Client {
	ownToken := branding.Current().Env("VAULT_TOKEN")
	base := strings.TrimSpace(os.Getenv("VAULT_URL"))
	token, tokenName := strings.TrimSpace(os.Getenv(ownToken)), ownToken
	if base == "" || token == "" {
		var file string
		if path := envFile(); path != "" {
			if b, rerr := os.ReadFile(path); rerr == nil {
				file = string(b)
			}
		}
		if base == "" {
			base = parseEnvFile(file, "VAULT_URL")
		}
		if token == "" {
			token = parseEnvFile(file, ownToken)
		}
		if token == "" {
			token, tokenName = strings.TrimSpace(os.Getenv("VAULT_TOKEN")), "VAULT_TOKEN"
		}
		if token == "" {
			token = parseEnvFile(file, "VAULT_TOKEN")
		}
	}
	if base == "" || token == "" {
		return nil
	}
	return &Client{
		BaseURL:    strings.TrimSuffix(base, "/"),
		Token:      token,
		TokenName:  tokenName,
		HTTPClient: &http.Client{Timeout: 4 * time.Second},
		cache:      map[string]cacheEntry{},
	}
}

// envFile returns the brand's vault_env_file with a leading "~/" expanded,
// or "" when none is configured or the home directory is unknown.
func envFile() string {
	p := strings.TrimSpace(branding.Current().VaultEnvFile)
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		return filepath.Join(home, rest)
	}
	return p
}

// Get retrieves one secret value from an explicit context.
func (c *Client) Get(ctx context.Context, contextName, key string) (string, error) {
	if c == nil {
		return "", ErrNotConfigured
	}
	if contextName == "" {
		return "", fmt.Errorf("vault context required for %s (use \"default\" for shared values)", key)
	}
	ck := contextName + "/" + key
	c.mu.Lock()
	if c.cache == nil {
		c.cache = map[string]cacheEntry{}
	}
	if e, ok := c.cache[ck]; ok {
		c.mu.Unlock()
		return e.value, e.err
	}
	if c.down {
		c.mu.Unlock()
		return "", c.downErr
	}
	c.mu.Unlock()

	var payload struct {
		Value string `json:"value"`
	}
	err := c.getJSON(ctx, "/v1/secrets/"+url.PathEscape(contextName)+"/"+url.PathEscape(key), &payload)
	if err == nil && payload.Value == "" {
		err = fmt.Errorf("vault returned an empty value for %s/%s", contextName, key)
	}
	if errors.Is(err, ErrNotFound) {
		err = fmt.Errorf("%s/%s: %w", contextName, key, ErrNotFound)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down {
		return "", c.downErr
	}
	c.cache[ck] = cacheEntry{value: payload.Value, err: err}
	return payload.Value, err
}

// List returns the key names a context holds (never values), cached for the
// process. A missing context lists as empty.
func (c *Client) List(ctx context.Context, contextName string) (map[string]bool, error) {
	if c == nil {
		return nil, ErrNotConfigured
	}
	if contextName == "" {
		return nil, fmt.Errorf("vault context required (use \"default\" for shared values)")
	}
	c.mu.Lock()
	if e, ok := c.lists[contextName]; ok {
		c.mu.Unlock()
		return e.keys, e.err
	}
	if c.down {
		c.mu.Unlock()
		return nil, c.downErr
	}
	c.mu.Unlock()

	var payload struct {
		Keys []string `json:"keys"`
	}
	err := c.getJSON(ctx, "/v1/secrets/"+url.PathEscape(contextName), &payload)
	keys := map[string]bool{}
	for _, k := range payload.Keys {
		keys[k] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down {
		return nil, c.downErr
	}
	if c.lists == nil {
		c.lists = map[string]listEntry{}
	}
	if err != nil {
		keys = nil
	}
	c.lists[contextName] = listEntry{keys: keys, err: err}
	return keys, err
}

// cachedHas reports, without network I/O, whether a cached listing shows
// key in contextName (known=false when the context was never listed).
func (c *Client) cachedHas(contextName, key string) (has, known bool) {
	if c == nil {
		return false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.lists[contextName]
	if !ok || e.err != nil {
		return false, false
	}
	return e.keys[key], true
}

// getJSON performs an authenticated GET and decodes a 200 body into out. It
// maps the vault's statuses: 401 (token rejected) and transport failures
// mark the client down; 403 (context not granted to this token) and 404
// are per-request errors.
func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 4 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.markDown(fmt.Errorf("vault unreachable: %w", err))
		return c.downErr
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
			return fmt.Errorf("decode vault response: %w", err)
		}
		return nil
	case http.StatusUnauthorized:
		name := c.TokenName
		if name == "" {
			name = "VAULT_TOKEN"
		}
		c.markDown(fmt.Errorf("vault rejected %s (HTTP 401); refresh it from the vault deployment", name))
		return c.downErr
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusForbidden:
		return fmt.Errorf("vault context not authorized for this token (HTTP 403)")
	default:
		return fmt.Errorf("vault HTTP %d: %s", resp.StatusCode, detail(resp.Body))
	}
}

// markDown stops further lookups for the process.
func (c *Client) markDown(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.down {
		c.down, c.downErr = true, err
	}
}

// detail extracts the vault's {"detail": "..."} error text.
func detail(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, 512))
	var d struct {
		Detail string `json:"detail"`
	}
	if json.Unmarshal(b, &d) == nil && d.Detail != "" {
		return d.Detail
	}
	return strings.TrimSpace(string(b))
}

// Health calls the public GET /health and returns the vault's version.
func (c *Client) Health(ctx context.Context) (string, error) {
	if c == nil {
		return "", ErrNotConfigured
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/health", nil)
	if err != nil {
		return "", err
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 4 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("vault unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var h struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&h) != nil {
		return "", fmt.Errorf("vault health: HTTP %d", resp.StatusCode)
	}
	return h.Version, nil
}

// Source describes where a resolved secret came from (never its value).
type Source struct {
	// Kind is "env", "vault", "config", "saved", or "" when unresolved.
	Kind string
	// Name is the env var or "context/key".
	Name string
}

// String renders the source for status output.
func (s Source) String() string {
	switch s.Kind {
	case "env":
		return "environment $" + s.Name
	case "vault":
		return "vault " + s.Name
	case "config":
		return "config " + s.Name
	case "saved":
		return "saved key (" + s.Name + ")"
	default:
		return "unresolved"
	}
}

// Resolve returns the first non-empty value among the environment variables
// envNames, then the vault keys vaultKeys in each of contexts, in order.
func Resolve(ctx context.Context, envNames, vaultKeys, contexts []string) (string, Source) {
	for _, n := range envNames {
		if n == "" {
			continue
		}
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v, Source{Kind: "env", Name: n}
		}
	}
	c := Default()
	if c == nil {
		return "", Source{}
	}
	for _, cx := range contexts {
		for _, k := range c.present(ctx, cx, vaultKeys) {
			if v, err := c.Get(ctx, cx, k); err == nil {
				return v, Source{Kind: "vault", Name: cx + "/" + k}
			}
		}
	}
	return "", Source{}
}

// Locate reports which context/key would supply one of keys, using only the
// key listings (no value is fetched). ok is false when none holds one.
func Locate(ctx context.Context, keys, contexts []string) (Source, bool) {
	c := Default()
	if c == nil {
		return Source{}, false
	}
	for _, cx := range contexts {
		if found := c.present(ctx, cx, keys); len(found) > 0 {
			return Source{Kind: "vault", Name: cx + "/" + found[0]}, true
		}
	}
	return Source{}, false
}

// Peek is Locate without network I/O: it answers only from listings already
// cached. known is false when a context still needs listing.
func Peek(keys, contexts []string) (src Source, found, known bool) {
	c := Default()
	if c == nil {
		return Source{}, false, true
	}
	known = true
	for _, cx := range contexts {
		for _, k := range keys {
			has, listed := c.cachedHas(cx, k)
			if !listed {
				known = false
				break
			}
			if has {
				return Source{Kind: "vault", Name: cx + "/" + k}, true, true
			}
		}
	}
	return Source{}, false, known
}

// present returns the keys (in the given order) that context holds. It
// lists the context once; when listing fails for a reason other than the
// vault being down (e.g. an older Worker without listings), every key is
// returned so the caller probes them individually.
func (c *Client) present(ctx context.Context, contextName string, keys []string) []string {
	names, err := c.List(ctx, contextName)
	if err != nil {
		c.mu.Lock()
		down := c.down
		c.mu.Unlock()
		if down || ctx.Err() != nil {
			return nil
		}
		return nonEmpty(keys)
	}
	var out []string
	for _, k := range keys {
		if k != "" && names[k] {
			out = append(out, k)
		}
	}
	return out
}

// Down reports the error that stopped vault lookups, if any.
func Down() error {
	c := Default()
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.downErr
}

// nonEmpty drops blank names.
func nonEmpty(xs []string) []string {
	var out []string
	for _, x := range xs {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

// ResolveRef resolves a secret reference: "env:NAME", "vault:ctx/KEY",
// "vault:KEY" (searched across contexts), "$NAME", or a literal value.
func ResolveRef(ctx context.Context, ref string, contexts []string) (string, error) {
	ref = strings.TrimSpace(ref)
	switch {
	case ref == "":
		return "", nil
	case strings.HasPrefix(ref, "env:"):
		name := strings.TrimPrefix(ref, "env:")
		if v := os.Getenv(name); v != "" {
			return v, nil
		}
		return "", fmt.Errorf("environment variable %s is not set", name)
	case strings.HasPrefix(ref, "$"):
		name := strings.TrimPrefix(ref, "$")
		if v := os.Getenv(name); v != "" {
			return v, nil
		}
		return "", fmt.Errorf("environment variable %s is not set", name)
	case strings.HasPrefix(ref, "vault:"):
		spec := strings.TrimPrefix(ref, "vault:")
		if i := strings.LastIndex(spec, "/"); i > 0 {
			return Default().Get(ctx, spec[:i], spec[i+1:])
		}
		if v, src := Resolve(ctx, nil, []string{spec}, contexts); src.Kind != "" {
			return v, nil
		}
		return "", fmt.Errorf("%s not found in vault contexts %v", spec, contexts)
	default:
		return ref, nil
	}
}

func parseEnvFile(content, key string) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if i := strings.Index(line, "="); i > 0 {
			if strings.TrimSpace(line[:i]) == key {
				return strings.Trim(strings.TrimSpace(line[i+1:]), `"'`)
			}
		}
	}
	return ""
}
