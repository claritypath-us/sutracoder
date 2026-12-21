// Package credentials stores API keys the user typed at the /connect prompt,
// so a provider whose key is in neither the environment nor the vault only
// has to be entered once. Keys live in one JSON file inside the data dir,
// written atomically with mode 0600 (owner read/write only); they are never
// written to config.toml, never logged and never printed back.
package credentials

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// fileMode is the permission of the credentials file: owner-only.
const fileMode = 0o600

// Store is a file-backed provider → API key map. A zero Path disables it
// (every Get misses and Set fails), which tests and read-only setups use.
type Store struct {
	// Path is the credentials file location.
	Path string

	mu     sync.Mutex
	loaded bool
	keys   map[string]string
}

// fileFormat is the on-disk JSON shape, versioned for future changes.
type fileFormat struct {
	Version int               `json:"version"`
	Keys    map[string]string `json:"keys"`
}

// New returns a store backed by path. Nothing is read until first use, so
// constructing one costs nothing at startup.
func New(path string) *Store { return &Store{Path: path} }

// load reads the file once. A missing file is an empty store.
func (s *Store) load() error {
	if s.loaded {
		return nil
	}
	s.keys = map[string]string{}
	if s.Path == "" {
		s.loaded = true
		return nil
	}
	data, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		s.loaded = true
		return nil
	}
	if err != nil {
		return fmt.Errorf("read credentials: %w", err)
	}
	var f fileFormat
	if err := json.Unmarshal(data, &f); err != nil {
		return fmt.Errorf("parse credentials %s: %w", s.Path, err)
	}
	for k, v := range f.Keys {
		if v = strings.TrimSpace(v); v != "" {
			s.keys[k] = v
		}
	}
	s.loaded = true
	return nil
}

// Get returns the saved key for provider and whether one exists.
func (s *Store) Get(provider string) (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.load() != nil {
		return "", false
	}
	v, ok := s.keys[provider]
	return v, ok
}

// Set saves key for provider, replacing any previous one.
func (s *Store) Set(provider, key string) error {
	key = strings.TrimSpace(key)
	if provider == "" || key == "" {
		return fmt.Errorf("provider and key must not be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	s.keys[provider] = key
	return s.save()
}

// Delete removes the saved key for provider. It reports whether one existed.
func (s *Store) Delete(provider string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return false, err
	}
	if _, ok := s.keys[provider]; !ok {
		return false, nil
	}
	delete(s.keys, provider)
	return true, s.save()
}

// Providers lists the providers with a saved key, sorted.
func (s *Store) Providers() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.load() != nil {
		return nil
	}
	out := make([]string, 0, len(s.keys))
	for k := range s.keys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// save writes the map atomically (temp file + rename) with mode 0600. The
// caller holds mu.
func (s *Store) save() error {
	if s.Path == "" {
		return fmt.Errorf("credentials store has no path")
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(fileFormat{Version: 1, Keys: s.keys}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.Path), ".credentials-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := tmp.Chmod(fileMode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, s.Path); err != nil {
		return err
	}
	// Tighten a pre-existing file that someone loosened by hand.
	return os.Chmod(s.Path, fileMode)
}
