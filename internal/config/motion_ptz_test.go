package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func intp(v int) *int         { return &v }
func f64p(v float64) *float64 { return &v }
func one(s Stream) Watcher    { return Watcher{Streams: []Stream{s}} }
func cam(mod func(*Stream)) Stream {
	s := Stream{ID: "ptz", RTSPURL: "rtsp://cam/live"}
	if mod != nil {
		mod(&s)
	}
	return s
}

func TestMotionInputAcceptsBoolOrObject(t *testing.T) {
	cases := []struct {
		raw     string
		enabled bool
		settle  *int
	}{
		{`true`, true, nil},
		{`false`, false, nil},
		{`{}`, true, nil},
		{`{"enabled": false, "settle_ms": 100}`, false, intp(100)},
		{`{"settle_ms": 250}`, true, intp(250)},
	}
	for _, c := range cases {
		var s Stream
		if err := json.Unmarshal([]byte(`{"id":"a","motion_input":`+c.raw+`}`), &s); err != nil {
			t.Fatalf("%s: %v", c.raw, err)
		}
		if s.MotionInput == nil {
			t.Fatalf("%s: motion_input not parsed", c.raw)
		}
		if s.MotionInput.Enabled != c.enabled {
			t.Errorf("%s: enabled = %v, want %v", c.raw, s.MotionInput.Enabled, c.enabled)
		}
		if (c.settle == nil) != (s.MotionInput.SettleMS == nil) ||
			(c.settle != nil && *c.settle != *s.MotionInput.SettleMS) {
			t.Errorf("%s: settle_ms = %v, want %v", c.raw, s.MotionInput.SettleMS, c.settle)
		}
	}
	var s Stream
	if err := json.Unmarshal([]byte(`{"id":"a","motion_input":"yes"}`), &s); err == nil {
		t.Error("a string motion_input should not parse")
	}
}

func TestValidateMotionInputRanges(t *testing.T) {
	cases := []struct {
		name string
		m    MotionInputConfig
		ok   bool
	}{
		{"defaults", MotionInputConfig{Enabled: true}, true},
		{"settle low", MotionInputConfig{Enabled: true, SettleMS: intp(-1)}, false},
		{"settle high", MotionInputConfig{Enabled: true, SettleMS: intp(2001)}, false},
		{"settle zero", MotionInputConfig{Enabled: true, SettleMS: intp(0)}, true},
		{"overrun low", MotionInputConfig{Enabled: true, MaxOverrunMS: intp(99)}, false},
		{"overrun high", MotionInputConfig{Enabled: true, MaxOverrunMS: intp(10001)}, false},
		{"shift zero", MotionInputConfig{Enabled: true, MaxShiftFrac: f64p(0)}, false},
		{"shift high", MotionInputConfig{Enabled: true, MaxShiftFrac: f64p(2.5)}, false},
		{"shift ok", MotionInputConfig{Enabled: true, MaxShiftFrac: f64p(0.5)}, true},
		{"disabled unchecked", MotionInputConfig{Enabled: false, SettleMS: intp(-5)}, true},
	}
	for _, c := range cases {
		m := c.m
		err := one(cam(func(s *Stream) { s.MotionInput = &m })).Validate()
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
		if err != nil && !strings.Contains(err.Error(), "motion_input") {
			t.Errorf("%s: error should name motion_input: %v", c.name, err)
		}
	}
}

func TestValidateAnalyticsPeriod(t *testing.T) {
	for _, c := range []struct {
		ms int
		ok bool
	}{{0, true}, {100, true}, {10000, true}, {99, false}, {10001, false}, {-1, false}} {
		err := one(cam(func(s *Stream) { s.AnalyticsPeriodMS = c.ms })).Validate()
		if (err == nil) != c.ok {
			t.Errorf("analytics_period_ms=%d: err = %v, want ok=%v", c.ms, err, c.ok)
		}
	}
}

func goodPTZ() *PTZConfig {
	return &PTZConfig{Enabled: true, ONVIF: "192.168.4.163:80", User: "admin",
		PasswordFile: "/storage/sd/configs/amcrest.pass", Profile: "amcrest-ip4m-1041b"}
}

func TestValidatePTZ(t *testing.T) {
	cases := []struct {
		name string
		mod  func(p *PTZConfig)
		want string // "" = valid
	}{
		{"good", func(p *PTZConfig) {}, ""},
		{"inline password instead", func(p *PTZConfig) { p.PasswordFile = ""; p.Password = "x" }, ""},
		{"no onvif", func(p *PTZConfig) { p.ONVIF = "" }, "onvif"},
		{"onvif no port", func(p *PTZConfig) { p.ONVIF = "192.168.4.163" }, "onvif"},
		{"onvif bad port", func(p *PTZConfig) { p.ONVIF = "cam:http" }, "onvif"},
		{"onvif port range", func(p *PTZConfig) { p.ONVIF = "cam:70000" }, "onvif"},
		{"no user", func(p *PTZConfig) { p.User = "" }, "user"},
		{"no password", func(p *PTZConfig) { p.PasswordFile = "" }, "password"},
		{"both passwords", func(p *PTZConfig) { p.Password = "x" }, "password"},
		{"relative password file", func(p *PTZConfig) { p.PasswordFile = "amcrest.pass" }, "password_file"},
		{"disabled unchecked", func(p *PTZConfig) { p.Enabled = false; p.ONVIF = "" }, ""},
	}
	for _, c := range cases {
		p := goodPTZ()
		c.mod(p)
		err := one(cam(func(s *Stream) { s.PTZ = p })).Validate()
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: unexpected error %v", c.name, err)
		case c.want != "" && err == nil:
			t.Errorf("%s: expected an error naming %q", c.name, c.want)
		case c.want != "" && !strings.Contains(err.Error(), "ptz."+c.want):
			t.Errorf("%s: error %q should name ptz.%s", c.name, err, c.want)
		}
	}
}

func TestPTZWithoutMotionInputWarns(t *testing.T) {
	w := one(cam(func(s *Stream) { s.PTZ = goodPTZ() }))
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	warns := w.Warnings()
	if len(warns) != 1 || !strings.Contains(warns[0], "motion_input") {
		t.Fatalf("warnings = %q, want one about motion_input", warns)
	}
	w.Streams[0].MotionInput = &MotionInputConfig{Enabled: true}
	if warns := w.Warnings(); len(warns) != 0 {
		t.Fatalf("warnings = %q, want none", warns)
	}
}

func TestPTZEnabledStreams(t *testing.T) {
	w := Watcher{Streams: []Stream{
		cam(nil),
		{ID: "b", RTSPURL: "rtsp://b", PTZ: goodPTZ()},
		{ID: "c", RTSPURL: "rtsp://c", PTZ: &PTZConfig{Enabled: false}},
	}}
	got := w.PTZStreams()
	if len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("PTZStreams = %v, want [b]", got)
	}
}

func TestRedactSecrets(t *testing.T) {
	in := []byte(`{"streams":[{"id":"a","ptz":{"enabled":true,"user":"admin","password":"hunter2","password_file":"/p"}},{"id":"b"}],"engine":{"x":1}}`)
	out, err := RedactSecrets(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "hunter2") {
		t.Fatalf("password leaked: %s", out)
	}
	var w map[string]any
	if err := json.Unmarshal(out, &w); err != nil {
		t.Fatal(err)
	}
	ptz := w["streams"].([]any)[0].(map[string]any)["ptz"].(map[string]any)
	if ptz["password"] != RedactedPassword || ptz["user"] != "admin" || ptz["password_file"] != "/p" {
		t.Fatalf("ptz after redaction = %v", ptz)
	}
	if w["engine"].(map[string]any)["x"] != 1.0 {
		t.Fatal("unrelated keys must survive")
	}
	// A config without secrets passes through unchanged in meaning.
	if _, err := RedactSecrets([]byte(`{"streams":[]}`)); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreSecrets(t *testing.T) {
	// The dashboard round-trips the redacted placeholder: a save must keep the
	// stored password rather than writing the placeholder over it.
	stored := []byte(`{"streams":[{"id":"a","ptz":{"password":"hunter2"}}]}`)
	incoming := []byte(`{"streams":[{"id":"a","ptz":{"password":"` + RedactedPassword + `"}}]}`)
	out, err := RestoreSecrets(incoming, stored)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "hunter2") {
		t.Fatalf("stored password not restored: %s", out)
	}
	// A real new value wins.
	incoming = []byte(`{"streams":[{"id":"a","ptz":{"password":"newpass"}}]}`)
	out, _ = RestoreSecrets(incoming, stored)
	if !strings.Contains(string(out), "newpass") || strings.Contains(string(out), "hunter2") {
		t.Fatalf("new password not kept: %s", out)
	}
}
