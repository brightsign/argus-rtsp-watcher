package iface

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTopics(t *testing.T) {
	tp := TopicsFor("ptz")
	if tp.State != "watchful/ptz/state" || tp.Events != "watchful/ptz/events" || tp.Cmd != "watchful/ptz/cmd" {
		t.Fatalf("%+v", tp)
	}
}

func TestParseCmdAccepts(t *testing.T) {
	for in, want := range map[string]Cmd{
		`{"cmd":"release"}`:              {Cmd: "release"},
		`{"cmd":"follow","argus_id":63}`: {Cmd: "follow", ArgusID: 63},
		`{"cmd":"mode","mode":"hold"}`:   {Cmd: "mode", Mode: "hold"},
	} {
		got, err := ParseCmd([]byte(in))
		if err != nil || got != want {
			t.Errorf("%s -> %+v, %v", in, got, err)
		}
	}
}

func TestParseCmdRejects(t *testing.T) {
	for _, in := range []string{
		``, `{}`, `[]`, `{"cmd":"explode"}`, `{"cmd":"follow"}`, `{"cmd":"follow","argus_id":-1}`,
		`{"cmd":"mode","mode":"party"}`, `{"cmd":"release","extra":1}`,
		`{"cmd":"release","pad":"` + strings.Repeat("x", 2000) + `"}`,
	} {
		if _, err := ParseCmd([]byte(in)); err == nil {
			t.Errorf("accepted %.60s", in)
		}
	}
}

func TestStateAndEventJSON(t *testing.T) {
	now := time.UnixMilli(1767225600123)
	s := NewState("ptz", now)
	s.State, s.Mode, s.Reason = "tracking", "auto", "tracking"
	s.Target = &Target{Key: 4, ArgusID: 63, ArgusIDs: []int{12, 63}}
	b, _ := json.Marshal(s)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["schema"] != "watchful_state/v1" || m["ts"] != 1767225600123.0 || m["target"].(map[string]any)["argus_id"] != 63.0 {
		t.Fatalf("%s", b)
	}
	e := NewEvent("ptz", now, "released")
	e.Key, e.Rule, e.Reason = 4, "max_attend", "max_attend 1m0s reached"
	b, _ = json.Marshal(e)
	if !strings.Contains(string(b), `"rule":"max_attend"`) || !strings.Contains(string(b), `"schema":"watchful_event/v1"`) {
		t.Fatalf("%s", b)
	}
}
