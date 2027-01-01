package main

import (
	"argus-rtsp-watcher/internal/configgen"
	"os"
	"path/filepath"
	"testing"

	"argus-rtsp-watcher/internal/config"
)

func ptzWatcher(policy string) config.Watcher {
	return config.Watcher{Streams: []config.Stream{
		{ID: "front", RTSPURL: "rtsp://a"},
		{ID: "ptz", RTSPURL: "rtsp://b", MotionInput: &config.MotionInputConfig{Enabled: true},
			PTZ: &config.PTZConfig{Enabled: true, ONVIF: "cam:80", User: "admin",
				PasswordFile: "/p", Policy: policy}},
	}}
}

func TestWatchfulSpecOmittedWithoutPTZ(t *testing.T) {
	w := config.Watcher{Streams: []config.Stream{{ID: "a", RTSPURL: "rtsp://a"},
		{ID: "b", RTSPURL: "rtsp://b", PTZ: &config.PTZConfig{Enabled: false}}}}
	if _, ok := watchfulSpec(w, testOptions(t), "/ext", "/sd/config.json"); ok {
		t.Fatal("watchful should not run when no stream enables ptz")
	}
}

func TestWatchfulSpecRunsWithConfig(t *testing.T) {
	spec, ok := watchfulSpec(ptzWatcher(""), testOptions(t), "/ext", "/sd/config.json")
	if !ok {
		t.Fatal("watchful spec missing")
	}
	if spec.ID != watchfulID || spec.Bin != "/ext/watchful" {
		t.Errorf("spec = %+v", spec)
	}
	want := []string{"run", "--config", "/sd/config.json", "--profiles", "/ext/profiles",
		"--mqtt", "localhost:1883", "--topic-prefix", "bs/argus"}
	if len(spec.Args) != len(want) {
		t.Fatalf("args = %q, want %q", spec.Args, want)
	}
	for i := range want {
		if spec.Args[i] != want[i] {
			t.Fatalf("args = %q, want %q", spec.Args, want)
		}
	}
}

func TestWatchfulFingerprintTracksPTZAndPolicy(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy.yaml")
	if err := os.WriteFile(policy, []byte("select: largest\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a, _ := watchfulSpec(ptzWatcher(policy), testOptions(t), "/ext", "/sd/config.json")
	b, _ := watchfulSpec(ptzWatcher(policy), testOptions(t), "/ext", "/sd/config.json")
	if a.Fingerprint != b.Fingerprint {
		t.Fatal("fingerprint must be stable")
	}

	// Unrelated stream edits do not restart Watchful.
	w := ptzWatcher(policy)
	w.Streams[0].TargetFPS = 15
	if c, _ := watchfulSpec(w, testOptions(t), "/ext", "/sd/config.json"); c.Fingerprint != a.Fingerprint {
		t.Error("an unrelated stream edit changed watchful's fingerprint")
	}

	// A ptz edit does.
	w = ptzWatcher(policy)
	w.Streams[1].PTZ.ONVIF = "cam2:80"
	if c, _ := watchfulSpec(w, testOptions(t), "/ext", "/sd/config.json"); c.Fingerprint == a.Fingerprint {
		t.Error("a ptz edit did not change watchful's fingerprint")
	}

	// So does a policy file edit.
	if err := os.WriteFile(policy, []byte("select: closest\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c, _ := watchfulSpec(ptzWatcher(policy), testOptions(t), "/ext", "/sd/config.json"); c.Fingerprint == a.Fingerprint {
		t.Error("a policy edit did not change watchful's fingerprint")
	}
}

func TestBuildSpecsIncludesWatchful(t *testing.T) {
	w := ptzWatcher("")
	specs, err := buildSpecs(w, testOptions(t), "/ext/engine", "/ext", "/sd/config.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range specs {
		if s.ID == watchfulID {
			return
		}
	}
	t.Fatal("buildSpecs did not include watchful")
}

func testOptions(t *testing.T) configgen.Options {
	t.Helper()
	return configgen.Options{TemplateJSON: loadTemplateForTest(t), TopicPrefix: "bs/argus", MQTTHost: "localhost", MQTTPort: 1883}
}
