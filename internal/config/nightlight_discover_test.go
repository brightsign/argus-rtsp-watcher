package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeFile is a tiny helper for the discovery tests.
func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestDiscoverWaitReturnsOverrideImmediately(t *testing.T) {
	dir := t.TempDir()
	override := filepath.Join(dir, "sd.json")
	packaged := filepath.Join(dir, "pkg.json")
	writeFile(t, override)
	writeFile(t, packaged)

	slept := false
	got, err := DiscoverWait([]string{override, packaged}, 30*time.Second, time.Second,
		func() time.Time { return time.Unix(0, 0) },
		func(time.Duration) { slept = true })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != override {
		t.Fatalf("got %q, want override %q", got, override)
	}
	if slept {
		t.Fatalf("slept even though the override was already present")
	}
}

func TestDiscoverWaitWaitsThenFindsOverride(t *testing.T) {
	dir := t.TempDir()
	override := filepath.Join(dir, "sd.json")
	packaged := filepath.Join(dir, "pkg.json")
	writeFile(t, packaged) // packaged present at boot; override mounts later

	now := time.Unix(0, 0)
	calls := 0
	sleep := func(d time.Duration) {
		calls++
		now = now.Add(d)
		if calls == 3 { // the SD card "mounts" on the third poll
			writeFile(t, override)
		}
	}
	got, err := DiscoverWait([]string{override, packaged}, 30*time.Second, time.Second,
		func() time.Time { return now }, sleep)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != override {
		t.Fatalf("got %q, want override %q (should have waited for the mount)", got, override)
	}
	if calls < 3 {
		t.Fatalf("returned after %d polls, expected to wait at least 3", calls)
	}
}

func TestDiscoverWaitFallsBackToPackagedAfterTimeout(t *testing.T) {
	dir := t.TempDir()
	override := filepath.Join(dir, "sd.json") // never appears
	packaged := filepath.Join(dir, "pkg.json")
	writeFile(t, packaged)

	now := time.Unix(0, 0)
	got, err := DiscoverWait([]string{override, packaged}, 5*time.Second, time.Second,
		func() time.Time { return now },
		func(d time.Duration) { now = now.Add(d) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != packaged {
		t.Fatalf("got %q, want packaged fallback %q", got, packaged)
	}
}

func TestDiscoverWaitErrorsWhenNothingExists(t *testing.T) {
	dir := t.TempDir()
	override := filepath.Join(dir, "sd.json")
	packaged := filepath.Join(dir, "pkg.json") // absent too
	now := time.Unix(0, 0)
	_, err := DiscoverWait([]string{override, packaged}, 2*time.Second, time.Second,
		func() time.Time { return now },
		func(d time.Duration) { now = now.Add(d) })
	if err == nil {
		t.Fatal("expected an error when no config exists anywhere")
	}
}

// --- nightlight block ---

// loadNightlight writes a one-stream config with the given nightlight JSON and
// loads it, returning the parsed stream or the load error.
func loadNightlight(t *testing.T, nightlightJSON string) (Stream, error) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	doc := `{"streams":[{"id":"cam1","rtsp_url":"rtsp://x:554/s","nightlight":` + nightlightJSON + `}],` +
		`"engine":{"input_source":"rtsp"}}`
	if err := os.WriteFile(p, []byte(doc), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	w, err := Load(p)
	if err != nil {
		return Stream{}, err
	}
	return w.Streams[0], nil
}

func TestLoadNightlightDefaultsRequireDarkTrue(t *testing.T) {
	s, err := loadNightlight(t, `{"enabled":true,"bulb_host":"192.168.2.237"}`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s.Nightlight == nil || s.Nightlight.RequireDark == nil {
		t.Fatal("require_dark should be defaulted, not nil")
	}
	if *s.Nightlight.RequireDark != true {
		t.Fatalf("require_dark defaulted to %v, want true", *s.Nightlight.RequireDark)
	}
}

func TestLoadNightlightHonorsExplicitRequireDarkFalse(t *testing.T) {
	s, err := loadNightlight(t, `{"enabled":true,"require_dark":false,"bulb_host":"h"}`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s.Nightlight.RequireDark == nil || *s.Nightlight.RequireDark != false {
		t.Fatalf("require_dark = %v, want explicit false", s.Nightlight.RequireDark)
	}
}

func TestValidateNightlightRequiresHostWhenEnabled(t *testing.T) {
	_, err := loadNightlight(t, `{"enabled":true}`)
	if err == nil {
		t.Fatal("expected an error: enabled nightlight without bulb_host")
	}
}

func TestValidateNightlightDisabledNeedsNoHost(t *testing.T) {
	if _, err := loadNightlight(t, `{"enabled":false}`); err != nil {
		t.Fatalf("a disabled nightlight should need no host, got: %v", err)
	}
}

func TestLoadNightlightParsesAllFields(t *testing.T) {
	s, err := loadNightlight(t, `{"enabled":true,"require_dark":true,"bulb_host":"bulb.local","bulb_entity":"kauf_bulb_59629d"}`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !s.Nightlight.Enabled || s.Nightlight.BulbHost != "bulb.local" || s.Nightlight.BulbEntity != "kauf_bulb_59629d" {
		t.Fatalf("parsed nightlight wrong: %+v", s.Nightlight)
	}
}
