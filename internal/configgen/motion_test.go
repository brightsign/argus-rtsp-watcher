package configgen

import (
	"encoding/json"
	"strings"
	"testing"

	"argus-rtsp-watcher/internal/config"
)

func renderMap(t *testing.T, s config.Stream) map[string]any {
	t.Helper()
	opts := Options{TemplateJSON: loadTemplate(t), TopicPrefix: "bs/argus", MQTTHost: "localhost", MQTTPort: 1883}
	out, err := Render(s, opts)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func firstMQTT(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	return m["publishers"].([]any)[0].(map[string]any)["mqtt"].(map[string]any)
}

func TestMotionTopics(t *testing.T) {
	if got := MotionTopic("bs/argus", "ptz"); got != "bs/argus/ptz/motion" {
		t.Errorf("MotionTopic = %q", got)
	}
	if got := MotionAckTopic("bs/argus", "ptz"); got != "bs/argus/ptz/motion_ack" {
		t.Errorf("MotionAckTopic = %q", got)
	}
}

func TestRenderOmitsMotionInputByDefault(t *testing.T) {
	m := renderMap(t, config.Stream{ID: "cam1", RTSPURL: "rtsp://h/live", TargetFPS: 10})
	if _, ok := m["motion_input"]; ok {
		t.Fatalf("motion_input rendered for a stream that did not ask for it: %v", m["motion_input"])
	}
	off := renderMap(t, config.Stream{ID: "cam1", RTSPURL: "rtsp://h/live", TargetFPS: 10,
		MotionInput: &config.MotionInputConfig{Enabled: false}})
	if _, ok := off["motion_input"]; ok {
		t.Fatal("motion_input rendered while disabled")
	}
}

func TestRenderMotionInputDefaults(t *testing.T) {
	m := renderMap(t, config.Stream{ID: "ptz", RTSPURL: "rtsp://h/live", TargetFPS: 10,
		MotionInput: &config.MotionInputConfig{Enabled: true}})
	mi, ok := m["motion_input"].(map[string]any)
	if !ok {
		t.Fatalf("motion_input missing: %v", m["motion_input"])
	}
	want := map[string]any{
		"enabled": true, "topic": "bs/argus/ptz/motion", "ack_topic": "bs/argus/ptz/motion_ack",
	}
	if len(mi) != len(want) {
		t.Fatalf("motion_input = %v, want exactly %v (engine defaults for the rest)", mi, want)
	}
	for k, v := range want {
		if mi[k] != v {
			t.Errorf("motion_input.%s = %v, want %v", k, mi[k], v)
		}
	}
}

func TestRenderMotionInputTunables(t *testing.T) {
	settle, overrun, frac := 300, 4000, 0.5
	m := renderMap(t, config.Stream{ID: "ptz", RTSPURL: "rtsp://h/live", TargetFPS: 10,
		MotionInput: &config.MotionInputConfig{Enabled: true, SettleMS: &settle, MaxOverrunMS: &overrun, MaxShiftFrac: &frac}})
	mi := m["motion_input"].(map[string]any)
	if mi["settle_ms"] != 300.0 || mi["max_overrun_ms"] != 4000.0 || mi["max_shift_frac"] != 0.5 {
		t.Fatalf("tunables not rendered: %v", mi)
	}
}

func TestRenderAnalyticsPeriod(t *testing.T) {
	base := renderMap(t, config.Stream{ID: "cam1", RTSPURL: "rtsp://h/live", TargetFPS: 10})
	tmplPeriod := firstMQTT(t, base)["period_ms"]
	m := renderMap(t, config.Stream{ID: "cam1", RTSPURL: "rtsp://h/live", TargetFPS: 10, AnalyticsPeriodMS: 200})
	if got := firstMQTT(t, m)["period_ms"]; got != 200.0 {
		t.Fatalf("period_ms = %v, want 200 (template had %v)", got, tmplPeriod)
	}
	if tmplPeriod == 200.0 {
		t.Fatal("test is vacuous: template already uses 200")
	}
}

func TestRenderNeverCarriesPTZCredentials(t *testing.T) {
	out, err := Render(config.Stream{ID: "cam9", RTSPURL: "rtsp://h/live", TargetFPS: 10,
		PTZ: &config.PTZConfig{Enabled: true, ONVIF: "cam:80", User: "admin", Password: "hunter2"}},
		Options{TemplateJSON: loadTemplate(t), TopicPrefix: "bs/argus", MQTTHost: "localhost", MQTTPort: 1883})
	if err != nil {
		t.Fatal(err)
	}
	if contains(out, "hunter2") || contains(out, "\"ptz\"") {
		t.Fatalf("engine config must not carry the ptz block: %s", out)
	}
}

func contains(b []byte, s string) bool { return strings.Contains(string(b), s) }
