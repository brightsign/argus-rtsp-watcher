// Package iface is Watchful's own MQTT interface: retained state, events,
// and operator commands on watchful/<cam>/... (DESIGN-watchful 11).
package iface

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Topics for one camera.
type Topics struct{ State, Events, Cmd string }

// TopicsFor returns the topics for a camera (stream) id.
func TopicsFor(cam string) Topics {
	base := "watchful/" + cam
	return Topics{State: base + "/state", Events: base + "/events", Cmd: base + "/cmd"}
}

// Target identifies the person being watched.
type Target struct {
	Key      uint64 `json:"key"`
	ArgusID  int    `json:"argus_id"`
	ArgusIDs []int  `json:"argus_ids"`
}

// Pose is the camera position, in camera units and world degrees.
type Pose struct {
	Pan     float64 `json:"pan"`
	Tilt    float64 `json:"tilt"`
	PanDeg  float64 `json:"pan_deg"`
	TiltDeg float64 `json:"tilt_deg"`
}

// State is the retained watchful/<cam>/state message.
type State struct {
	Schema         string  `json:"schema"`
	TS             int64   `json:"ts"`
	Camera         string  `json:"camera"`
	State          string  `json:"state"`
	Mode           string  `json:"mode"`
	Target         *Target `json:"target"`
	Pose           *Pose   `json:"pose"`
	Reason         string  `json:"reason"`
	People         int     `json:"people"`
	MotionFeedback bool    `json:"motion_feedback"`
	Moves          uint64  `json:"moves"`
	MovesApplied   uint64  `json:"moves_applied"`
}

// Event is one watchful/<cam>/events message.
type Event struct {
	Schema string `json:"schema"`
	TS     int64  `json:"ts"`
	Camera string `json:"camera"`
	Event  string `json:"event"`
	Key    uint64 `json:"key,omitempty"`
	Rule   string `json:"rule,omitempty"`
	Reason string `json:"reason"`
}

// NewState stamps a state message.
func NewState(cam string, now time.Time) State {
	return State{Schema: "watchful_state/v1", TS: now.UnixMilli(), Camera: cam}
}

// NewEvent stamps an event message.
func NewEvent(cam string, now time.Time, kind string) Event {
	return Event{Schema: "watchful_event/v1", TS: now.UnixMilli(), Camera: cam, Event: kind}
}

// Cmd is a parsed operator command.
type Cmd struct {
	Cmd     string `json:"cmd"`
	ArgusID int    `json:"argus_id"`
	Mode    string `json:"mode"`
}

// MaxCmdBytes bounds a command payload.
const MaxCmdBytes = 1024

// ParseCmd validates an operator command:
//
//	{"cmd":"release"}
//	{"cmd":"follow","argus_id":63}
//	{"cmd":"mode","mode":"auto"|"search"|"hold"}
func ParseCmd(b []byte) (Cmd, error) {
	if len(b) > MaxCmdBytes {
		return Cmd{}, errors.New("command too large")
	}
	var c Cmd
	dec := json.NewDecoder(bytesReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Cmd{}, fmt.Errorf("command: %w", err)
	}
	switch c.Cmd {
	case "release":
	case "follow":
		if c.ArgusID <= 0 {
			return Cmd{}, errors.New("follow needs a positive argus_id")
		}
	case "mode":
		switch c.Mode {
		case "auto", "search", "hold":
		default:
			return Cmd{}, fmt.Errorf("mode must be auto, search or hold, not %q", c.Mode)
		}
	default:
		return Cmd{}, fmt.Errorf("unknown command %q", c.Cmd)
	}
	return c, nil
}
