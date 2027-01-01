package ingest

import (
	"strings"
	"testing"
	"time"
)

// v71 is a recorded analytics/v7.1 message (no motion object).
const v71 = `{"schema":"analytics/v7.1","ts":164.68,"device":"ptz","stream":"rtsp://cam/live","frame_seq":48213,"frame_ts":1767225600500,"det_seq":48212,"det_ts":1767225600400,"source_ts":null,"frame_w":1280,"frame_h":720,"model":"yolox_s","fw_version":"7.0.0","npu_load":42.0,"people":2,"people_confident":2,"gaze":1,"fps":10,"scene":{"person_count":2,"employee_count":0,"customer_count":0,"unknown_uniform_count":2},"roi":{"type":"border","border_frac":0.30,"rect":[384,216,896,504]},"health":{"detector_fps":10.0,"tracker_fps":10.0,"queue_latency_ms":120,"dropped_frames":0,"last_model_reload_ts":0.0},"tracks":[{"id":63,"state":"Confirmed","bbox":[52.9,227.4,286.6,560.0],"score":0.93,"zones":["roi"],"in_zone":true,"dir":"UR","deg":41.0,"dir_conf":0.80,"speed":12.3,"speed_norm":0.012,"dwell":31.03,"enter":false,"exit":false,"uniform":{"class":"unknown","confidence":0.0,"is_employee":false},"gaze":{"detected":1,"time":8.00,"face_bbox":[131.0,237.0,180.0,290.0]}},{"id":71,"state":"Confirmed","bbox":[640.0,210.0,820.0,540.0],"score":0.88,"zones":[],"dir":"?","deg":0.0,"dir_conf":0.0,"speed":0.0,"speed_norm":0.0,"dwell":4.10,"enter":true,"exit":false,"uniform":{"class":"unknown","confidence":0.0,"is_employee":false}}]}`

func withMotion(state string, epoch, applied int) string {
	m := `"motion":{"state":"` + state + `","epoch":` + itoa(epoch) + `,"applied_epoch":` + itoa(applied) + `,"moves":3},"tracks"`
	return strings.Replace(strings.Replace(v71, "analytics/v7.1", "analytics/v7.2", 1), `"tracks"`, m, 1)
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for ; i > 0; i /= 10 {
		s = string(rune('0'+i%10)) + s
	}
	return s
}

func TestParseRecordedV71(t *testing.T) {
	a, err := Parse([]byte(v71))
	if err != nil {
		t.Fatal(err)
	}
	if a.FrameW != 1280 || len(a.Tracks) != 2 || a.Motion != nil {
		t.Fatalf("parsed %+v", a)
	}
	t0 := a.Tracks[0]
	if t0.ID != 63 || !t0.Gazing() || t0.InZone == nil || !*t0.InZone || t0.Dwell != 31.03 {
		t.Fatalf("track 0 = %+v", t0)
	}
	if f, ok := t0.Face(); !ok || f[0] != 131 {
		t.Fatalf("face = %v %v", f, ok)
	}
	if _, ok := a.Tracks[1].Face(); ok || a.Tracks[1].Gazing() || a.Tracks[1].InZone != nil {
		t.Fatal("track 1 has no gaze or zone")
	}
	if !a.DetTime().Equal(time.UnixMilli(1767225600400)) {
		t.Fatalf("det time = %v", a.DetTime())
	}
}

func TestParseV72Motion(t *testing.T) {
	a, err := Parse([]byte(withMotion("moving", 9, 8)))
	if err != nil {
		t.Fatal(err)
	}
	if a.Motion == nil || a.Motion.State != "moving" || a.Motion.Epoch != 9 || a.Motion.AppliedEpoch != 8 {
		t.Fatalf("motion = %+v", a.Motion)
	}
}

func TestParseOldSchemaWithoutDetTS(t *testing.T) {
	old := `{"schema":"analytics/v7.0","ts":1,"frame_ts":1767225600500,"frame_w":640,"frame_h":480,"tracks":[]}`
	a, err := Parse([]byte(old))
	if err != nil {
		t.Fatal(err)
	}
	if !a.DetTime().Equal(time.UnixMilli(1767225600500)) {
		t.Fatal("must fall back to frame_ts")
	}
}

func TestParseRejects(t *testing.T) {
	for _, b := range []string{
		`not json`,
		`{"schema":"analytics/v6.0","frame_w":1,"frame_h":1,"frame_ts":1}`,
		`{"schema":"analytics/v7.1","frame_w":0,"frame_h":720,"frame_ts":1}`,
		`{"schema":"analytics/v7.1","frame_w":1280,"frame_h":720}`,
	} {
		if _, err := Parse([]byte(b)); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
}

func mustParse(t *testing.T, s string) *Analytics {
	t.Helper()
	a, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestGateWithMotionFeedback(t *testing.T) {
	g := &Gate{Settle: 150 * time.Millisecond}
	end := time.UnixMilli(1767225600000)
	g.MoveStarted()
	if v := g.Accept(mustParse(t, withMotion("idle", 9, 9))); v.OK {
		t.Fatal("accepted while moving")
	}
	g.MoveDone(10, end)
	// det_ts 400 ms after the end: past settle, but engine still settling.
	if v := g.Accept(mustParse(t, withMotion("settling", 10, 9))); v.OK || !strings.Contains(v.Reason, "holding") {
		t.Fatalf("verdict = %+v", v)
	}
	if v := g.Accept(mustParse(t, withMotion("idle", 10, 9))); v.OK {
		t.Fatal("accepted before the engine applied epoch 10")
	}
	if v := g.Accept(mustParse(t, withMotion("idle", 10, 10))); !v.OK {
		t.Fatalf("rejected an applied message: %+v", v)
	}
	// Later messages need no epoch check (the engine may move on).
	if v := g.Accept(mustParse(t, withMotion("idle", 10, 10))); !v.OK {
		t.Fatal("steady-state message rejected")
	}
}

func TestGateBlindWindowFallback(t *testing.T) {
	g := &Gate{Settle: 150 * time.Millisecond}
	g.MoveStarted()
	// The recorded message's det_ts is ...400; a move ending at ...300 with
	// 150 ms settle blinds until ...450.
	g.MoveDone(0, time.UnixMilli(1767225600300))
	if v := g.Accept(mustParse(t, v71)); v.OK {
		t.Fatal("accepted inside the blind window")
	}
	g.MoveDone(0, time.UnixMilli(1767225600200))
	if v := g.Accept(mustParse(t, v71)); !v.OK {
		t.Fatalf("rejected after the blind window: %+v", v)
	}
}

func TestGateEpochWraps(t *testing.T) {
	g := &Gate{}
	g.MoveDone(0xFFFFFFFF, time.Time{})
	if v := g.Accept(mustParse(t, withMotion("idle", 1, 1))); !v.OK {
		t.Fatalf("applied epoch past a wrap rejected: %+v", v)
	}
}

func TestGateStopsWaitingForAnEpochThatNeverComes(t *testing.T) {
	g := &Gate{Settle: 150 * time.Millisecond}
	// The engine restarted mid-move and will never report epoch 10.
	g.MoveDone(10, time.UnixMilli(1767225600400-500))
	if v := g.Accept(mustParse(t, withMotion("idle", 0, 0))); v.OK {
		t.Fatal("accepted before the await limit")
	}
	g.MoveDone(10, time.UnixMilli(1767225600400-4000))
	if v := g.Accept(mustParse(t, withMotion("idle", 0, 0))); !v.OK {
		t.Fatalf("still waiting after the limit: %+v", v)
	}
}
