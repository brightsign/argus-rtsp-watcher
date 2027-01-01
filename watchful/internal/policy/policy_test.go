package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultIsValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestParseOverridesDefaults(t *testing.T) {
	p, err := Parse([]byte(`
schema: watchful/v1
selector:
  filter: "in_zone && confidence > 0.6"
  weights: {gaze: 5}
  min_attend: 2s
attention:
  lost_grace: 1500ms
search:
  presets:
    - {name: door, pan: 0.3, tilt: 0.9, hold: 8s}
    - {pan: 0.7, tilt: 0.85}
`))
	if err != nil {
		t.Fatal(err)
	}
	if p.Selector.Weights.Gaze != 5 || p.Selector.Weights.Dwell != 1 {
		t.Fatalf("weights = %+v (dwell should keep its default)", p.Selector.Weights)
	}
	if p.Selector.MinAttend.D() != 2*time.Second || p.Attention.LostGrace.D() != 1500*time.Millisecond {
		t.Fatal("durations not parsed")
	}
	if p.Attention.MaxAttend.D() != time.Minute {
		t.Fatal("max_attend should keep its default")
	}
	if len(p.Search.Presets) != 2 || p.Search.Presets[0].Hold.D() != 8*time.Second || p.Search.Presets[1].Hold != nil {
		t.Fatalf("presets = %+v", p.Search.Presets)
	}
}

func TestParseRejects(t *testing.T) {
	cases := map[string]string{
		"unknown key":     "schema: watchful/v1\nselector:\n  wieghts: {gaze: 1}\n",
		"wrong schema":    "schema: watchful/v2\n",
		"no schema":       "selector: {switch_margin: 1}\n",
		"bad duration":    "schema: watchful/v1\nattention: {lost_grace: soon}\n",
		"weight too big":  "schema: watchful/v1\nselector: {weights: {gaze: 50}}\n",
		"deadband":        "schema: watchful/v1\nframe: {deadband: [0.5, 0.1]}\n",
		"grace too short": "schema: watchful/v1\nattention: {lost_grace: 10ms}\n",
		"max < min":       "schema: watchful/v1\nselector: {min_attend: 30s}\nattention: {max_attend: 10s}\n",
		"preset range":    "schema: watchful/v1\nsearch: {presets: [{pan: 2, tilt: 0.5}]}\n",
		"mode":            "schema: watchful/v1\nsearch: {mode: wander}\n",
		"not yaml":        "{{{",
	}
	for name, doc := range cases {
		_, err := Parse([]byte(doc))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.HasPrefix(err.Error(), "policy:") {
			t.Errorf("%s: error %q should start with policy:", name, err)
		}
	}
}

func TestStoreKeepsLastGood(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	write := func(s string, mtime time.Time) {
		if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	t0 := time.Now().Add(-time.Hour)
	write("schema: watchful/v1\nselector: {weights: {gaze: 7}}\n", t0)
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Policy().Selector.Weights.Gaze != 7 {
		t.Fatal("initial policy not loaded")
	}
	if changed, err := s.Reload(); changed || err != nil {
		t.Fatalf("unchanged file reloaded: %v %v", changed, err)
	}
	write("schema: watchful/v1\nselector: {weights: {gaze: 700}}\n", t0.Add(time.Minute))
	if _, err := s.Reload(); err == nil {
		t.Fatal("bad policy accepted")
	}
	if s.Policy().Selector.Weights.Gaze != 7 {
		t.Fatal("last good policy not kept")
	}
	write("schema: watchful/v1\nselector: {weights: {gaze: 2}}\n", t0.Add(2*time.Minute))
	if changed, err := s.Reload(); !changed || err != nil || s.Policy().Selector.Weights.Gaze != 2 {
		t.Fatalf("good reload: %v %v", changed, err)
	}
	if _, err := NewStore(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("missing policy at startup must fail")
	}
	if s, err := NewStore(""); err != nil || s.Policy().Schema != Schema {
		t.Fatal("empty path should give the default policy")
	}
}
