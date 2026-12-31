// Package ingest parses argus analytics messages and decides which ones are
// safe to use after a camera move.
package ingest

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Gaze is a track's face match, present only when a face was matched.
type Gaze struct {
	Detected int        `json:"detected"`
	Time     float64    `json:"time"`
	FaceBBox [4]float64 `json:"face_bbox"`
}

// Track is one person in an analytics message.
type Track struct {
	ID        int        `json:"id"`
	BBox      [4]float64 `json:"bbox"` // x0, y0, x1, y1 in frame pixels
	Score     float64    `json:"score"`
	Zones     []string   `json:"zones"`
	InZone    *bool      `json:"in_zone"` // present only when the stream has a zone
	Dir       string     `json:"dir"`
	Speed     float64    `json:"speed"`
	SpeedNorm float64    `json:"speed_norm"`
	Dwell     float64    `json:"dwell"`
	Enter     bool       `json:"enter"`
	Exit      bool       `json:"exit"`
	Gaze      *Gaze      `json:"gaze"`
}

// Gazing reports whether the person is looking at the display this frame.
func (t Track) Gazing() bool { return t.Gaze != nil && t.Gaze.Detected != 0 }

// Face returns the matched face box, if any.
func (t Track) Face() ([4]float64, bool) {
	if t.Gaze == nil {
		return [4]float64{}, false
	}
	f := t.Gaze.FaceBBox
	return f, f[2] > f[0] && f[3] > f[1]
}

// Motion is the engine's camera-motion state (analytics/v7.2).
type Motion struct {
	State          string  `json:"state"`
	Epoch          uint32  `json:"epoch"`
	AppliedEpoch   uint32  `json:"applied_epoch"`
	Moves          uint64  `json:"moves"`
	IDSurvivalLast float64 `json:"id_survival_last"`
	IDSurvivalAvg  float64 `json:"id_survival_avg"`
}

// Analytics is one analytics/v7.x message.
type Analytics struct {
	Schema   string  `json:"schema"`
	TS       float64 `json:"ts"`
	Device   string  `json:"device"`
	FrameSeq uint64  `json:"frame_seq"`
	FrameTS  int64   `json:"frame_ts"` // newest frame's capture time, epoch ms
	DetSeq   uint64  `json:"det_seq"`
	DetTS    int64   `json:"det_ts"` // capture time of the frame the boxes came from, epoch ms
	FrameW   int     `json:"frame_w"`
	FrameH   int     `json:"frame_h"`
	Tracks   []Track `json:"tracks"`
	Motion   *Motion `json:"motion"`
}

// DetTime is when the frame behind the boxes was captured. Old schemas
// without det_ts fall back to frame_ts.
func (a *Analytics) DetTime() time.Time {
	ms := a.DetTS
	if ms == 0 {
		ms = a.FrameTS
	}
	return time.UnixMilli(ms)
}

// Parse decodes and sanity-checks an analytics message.
func Parse(b []byte) (*Analytics, error) {
	var a Analytics
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, fmt.Errorf("analytics: %w", err)
	}
	if !strings.HasPrefix(a.Schema, "analytics/v7.") {
		return nil, fmt.Errorf("analytics: unsupported schema %q", a.Schema)
	}
	if a.FrameW <= 0 || a.FrameH <= 0 {
		return nil, fmt.Errorf("analytics: frame size %dx%d", a.FrameW, a.FrameH)
	}
	if a.DetTS == 0 && a.FrameTS == 0 {
		return nil, fmt.Errorf("analytics: no capture time (det_ts/frame_ts)")
	}
	return &a, nil
}

// Gate drops analytics that describe a scene the camera has since moved away
// from (or was moving through). With engine motion feedback (a "motion"
// object present), a message is used only once the engine is idle and has
// applied the move Watchful is waiting for. Without it, Watchful falls back to
// a blind window: boxes captured before the move's end plus settle time are
// ignored (DESIGN-watchful 3.1).
type Gate struct {
	Settle time.Duration
	// AwaitLimit bounds how long (by capture time past the blind window) to
	// wait for the engine to report the awaited epoch; after that the blind
	// window alone decides. Zero means 3 s.
	AwaitLimit time.Duration
	moving     bool
	awaitEpoch uint32
	blindUntil time.Time
}

// MoveStarted marks the camera as moving: everything is dropped until MoveDone.
func (g *Gate) MoveStarted() { g.moving = true }

// MoveDone records the end of a move. epoch is the announced move (0 when
// the move was not announced).
func (g *Gate) MoveDone(epoch uint32, end time.Time) {
	g.moving = false
	g.awaitEpoch = epoch
	g.blindUntil = end.Add(g.Settle)
}

// Verdict says whether to use a message, and why not.
type Verdict struct {
	OK     bool
	Reason string
}

// Accept decides whether a message reflects the camera's current pose.
func (g *Gate) Accept(a *Analytics) Verdict {
	if g.moving {
		return Verdict{Reason: "camera moving"}
	}
	if a.DetTime().Before(g.blindUntil) {
		return Verdict{Reason: "captured before the move settled"}
	}
	if a.Motion != nil && g.awaitEpoch != 0 {
		if a.Motion.State != "idle" {
			return Verdict{Reason: "engine is holding its tracker (" + a.Motion.State + ")"}
		}
		limit := g.AwaitLimit
		if limit == 0 {
			limit = 3 * time.Second
		}
		// Serial-number comparison: applied_epoch at or past the awaited one.
		if int32(a.Motion.AppliedEpoch-g.awaitEpoch) < 0 && a.DetTime().Before(g.blindUntil.Add(limit)) {
			return Verdict{Reason: "engine has not finished the move yet"}
		}
		g.awaitEpoch = 0
	}
	return Verdict{OK: true}
}
