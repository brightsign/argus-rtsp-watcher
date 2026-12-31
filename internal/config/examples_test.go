package config

import (
	"path/filepath"
	"testing"
)

// The shipped examples must load and validate.
func TestShippedExamplesValidate(t *testing.T) {
	files, err := filepath.Glob("../../examples/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no examples found: %v", err)
	}
	for _, f := range files {
		if _, err := Load(f); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	c, err := Load("../../examples/config-ptz.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.PTZStreams(); len(got) != 1 || !got[0].MotionInputEnabled() {
		t.Fatalf("ptz example: streams %+v", got)
	}
}
