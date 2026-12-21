package credentials

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestRoundTripAndMode checks Set/Get/Delete persist across instances and
// that the file is owner-only.
func TestRoundTripAndMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "credentials.json")
	s := New(path)
	if _, ok := s.Get("groq"); ok {
		t.Fatal("empty store returned a key")
	}
	if err := s.Set("groq", "  gsk-test  "); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("openai", "sk-test"); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != fileMode {
			t.Fatalf("mode = %v, want 0600", st.Mode().Perm())
		}
	}

	again := New(path)
	if v, ok := again.Get("groq"); !ok || v != "gsk-test" {
		t.Fatalf("reloaded key = %q, %v", v, ok)
	}
	if got := again.Providers(); len(got) != 2 || got[0] != "groq" || got[1] != "openai" {
		t.Fatalf("providers = %v", got)
	}
	if ok, err := again.Delete("groq"); err != nil || !ok {
		t.Fatalf("delete = %v, %v", ok, err)
	}
	if ok, _ := again.Delete("groq"); ok {
		t.Fatal("second delete reported a key")
	}
	if _, ok := New(path).Get("groq"); ok {
		t.Fatal("deleted key survived reload")
	}
}

// TestRejectsEmpty refuses blank keys and pathless stores.
func TestRejectsEmpty(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "c.json"))
	if err := s.Set("x", "   "); err == nil {
		t.Fatal("blank key accepted")
	}
	if err := New("").Set("x", "k"); err == nil {
		t.Fatal("pathless store accepted a key")
	}
	var nilStore *Store
	if _, ok := nilStore.Get("x"); ok {
		t.Fatal("nil store returned a key")
	}
}
