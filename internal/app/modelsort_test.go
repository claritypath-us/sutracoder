package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sutracoder/internal/catalog"
)

// TestModelOrderToolsThenPrice covers the /models order, filters and labels.
func TestModelOrderToolsThenPrice(t *testing.T) {
	p := filepath.Join(t.TempDir(), "models.json")
	_ = os.WriteFile(p, []byte(`{
	 "deepinfra": {"id":"deepinfra","models":{
	  "a/dear":     {"tool_call":true,"cost":{"input":1,"output":1}},
	  "b/lowout":   {"tool_call":true,"cost":{"input":0.5,"output":0.1}},
	  "c/lowin":    {"tool_call":true,"cost":{"input":0.1,"output":1},"limit":{"context":131072}},
	  "d/unpriced": {"tool_call":true},
	  "e/plain":    {"tool_call":false,"cost":{"input":0.01,"output":0.01}},
	  "f/refuses":  {"tool_call":true,"cost":{"input":0.02,"output":0.02}}}},
	 "other": {"id":"other","models":{"x/borrowed": {"tool_call":true,"cost":{"input":0.3,"output":0.3}}}}
	}`), 0o644)
	cat, err := catalog.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	a := New(isolatedConfig(t), nil, nil, Options{Headless: true})
	a.catOnce.Do(func() {})
	a.cat = cat
	a.noNativeTools["deepinfra/f/refuses"] = true
	ids := []string{"a/dear", "b/lowout", "c/lowin", "d/unpriced", "e/plain", "f/refuses", "g/mystery", "h/borrowed"}

	for _, tc := range []struct{ args, want string }{
		{"", "h/borrowed c/lowin b/lowout a/dear d/unpriced g/mystery e/plain f/refuses"},
		{"tools", "h/borrowed c/lowin b/lowout a/dear d/unpriced g/mystery"},
		{"name", strings.Join(ids, " ")},
		{"LOW tools name", "b/lowout c/lowin"},
	} {
		var got []string
		for _, r := range parseModelQuery(strings.Fields(tc.args)).apply(a.modelRows("deepinfra", ids)) {
			got = append(got, r.ID)
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("/models %s\n got %v\nwant %s", tc.args, got, tc.want)
		}
	}

	want := map[string]string{
		"c/lowin":    "tools · ctx 131k · $0.10/$1.00 per M",
		"h/borrowed": "~ tools · $0.30/$0.30 per M",
		"g/mystery":  "tools ?",
		"f/refuses":  "no tools · $0.02/$0.02 per M",
	}
	for _, r := range a.modelRows("deepinfra", ids) {
		if w, ok := want[r.ID]; ok && r.detail() != w {
			t.Errorf("%s: detail = %q, want %q", r.ID, r.detail(), w)
		}
	}
	// A cloud price says nothing about a local server.
	if r := a.modelRows("llamacpp", []string{"h/borrowed"})[0]; r.Priced || r.Tools != toolsYes {
		t.Errorf("local row = %+v", r)
	}
}
