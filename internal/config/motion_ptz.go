package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
)

// Bounds for the per-stream camera-motion and publish-period settings. They
// mirror the engine's own checks (engine/src/config/configuration.cpp) so a bad
// value is caught here, before an engine is started with it.
const (
	MinAnalyticsPeriodMS = 100
	MaxAnalyticsPeriodMS = 10000
	MaxMotionSettleMS    = 2000
	MinMotionOverrunMS   = 100
	MaxMotionOverrunMS   = 10000
	MaxMotionShiftFrac   = 2.0
)

// RedactedPassword replaces a ptz password whenever config.json is shown.
const RedactedPassword = "********"

// MotionInputConfig turns on the engine's camera-motion feedback for a stream:
// the engine listens on <prefix>/<id>/motion for motion/v1 messages from a PTZ
// controller (Watchful) and compensates its tracker. In config.json it is
// either a bool or an object of optional tunables; an object means enabled
// unless it says "enabled": false. nil tunables use the engine defaults.
type MotionInputConfig struct {
	Enabled      bool     `json:"enabled"`
	SettleMS     *int     `json:"settle_ms,omitempty"`
	MaxOverrunMS *int     `json:"max_overrun_ms,omitempty"`
	MaxShiftFrac *float64 `json:"max_shift_frac,omitempty"`
}

// UnmarshalJSON accepts true, false, or an object.
func (m *MotionInputConfig) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	var flag bool
	if err := json.Unmarshal(b, &flag); err == nil {
		*m = MotionInputConfig{Enabled: flag}
		return nil
	}
	if len(b) == 0 || b[0] != '{' {
		return fmt.Errorf("motion_input must be true, false or an object")
	}
	type plain MotionInputConfig
	p := plain{Enabled: true}
	if err := json.Unmarshal(b, &p); err != nil {
		return fmt.Errorf("motion_input: %w", err)
	}
	*m = MotionInputConfig(p)
	return nil
}

// PTZConfig declares that a stream's camera is a PTZ driven by Watchful. The
// watcher engine ignores it beyond validation; Watchful reads it from the same
// config.json. Password and PasswordFile are mutually exclusive; prefer
// PasswordFile, since config.json is shown by the zone dashboard.
type PTZConfig struct {
	Enabled      bool   `json:"enabled"`
	ONVIF        string `json:"onvif"` // host:port of the camera's ONVIF service
	User         string `json:"user"`
	Password     string `json:"password,omitempty"`      // bench use only; redacted when shown
	PasswordFile string `json:"password_file,omitempty"` // absolute path to a file holding the password
	Profile      string `json:"profile,omitempty"`       // camera profile name or YAML path; empty = Watchful's default
	Policy       string `json:"policy,omitempty"`        // policy YAML path; empty = Watchful's built-in policy
}

func validateMotionInput(streamID string, m *MotionInputConfig) error {
	if !m.Enabled {
		return nil
	}
	bad := func(format string, a ...any) error {
		return fmt.Errorf("stream %q motion_input.%s", streamID, fmt.Sprintf(format, a...))
	}
	if m.SettleMS != nil && (*m.SettleMS < 0 || *m.SettleMS > MaxMotionSettleMS) {
		return bad("settle_ms = %d is out of range [0,%d]", *m.SettleMS, MaxMotionSettleMS)
	}
	if m.MaxOverrunMS != nil && (*m.MaxOverrunMS < MinMotionOverrunMS || *m.MaxOverrunMS > MaxMotionOverrunMS) {
		return bad("max_overrun_ms = %d is out of range [%d,%d]", *m.MaxOverrunMS, MinMotionOverrunMS, MaxMotionOverrunMS)
	}
	if m.MaxShiftFrac != nil && !(*m.MaxShiftFrac > 0 && *m.MaxShiftFrac <= MaxMotionShiftFrac) {
		return bad("max_shift_frac = %g must be in (0,%g]", *m.MaxShiftFrac, MaxMotionShiftFrac)
	}
	return nil
}

func validatePTZ(streamID string, p *PTZConfig) error {
	if !p.Enabled {
		return nil
	}
	bad := func(field, format string, a ...any) error {
		return fmt.Errorf("stream %q ptz.%s %s", streamID, field, fmt.Sprintf(format, a...))
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(p.ONVIF))
	if err != nil || host == "" {
		return bad("onvif", "= %q must be host:port", p.ONVIF)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return bad("onvif", "= %q has an invalid port", p.ONVIF)
	}
	if strings.TrimSpace(p.User) == "" {
		return bad("user", "is required when ptz.enabled is true")
	}
	switch {
	case p.Password == "" && p.PasswordFile == "":
		return bad("password", "or ptz.password_file is required when ptz.enabled is true")
	case p.Password != "" && p.PasswordFile != "":
		return bad("password", "and ptz.password_file are mutually exclusive")
	case p.PasswordFile != "" && !filepath.IsAbs(p.PasswordFile):
		return bad("password_file", "= %q must be an absolute path", p.PasswordFile)
	}
	return nil
}

func validateAnalyticsPeriod(streamID string, ms int) error {
	if ms != 0 && (ms < MinAnalyticsPeriodMS || ms > MaxAnalyticsPeriodMS) {
		return fmt.Errorf("stream %q analytics_period_ms = %d is out of range [%d,%d]",
			streamID, ms, MinAnalyticsPeriodMS, MaxAnalyticsPeriodMS)
	}
	return nil
}

// MotionInputEnabled reports whether the stream asks for camera-motion feedback.
func (s Stream) MotionInputEnabled() bool { return s.MotionInput != nil && s.MotionInput.Enabled }

// PTZEnabled reports whether Watchful should drive this stream's camera.
func (s Stream) PTZEnabled() bool { return s.PTZ != nil && s.PTZ.Enabled }

// PTZStreams returns the streams Watchful drives, in config order.
func (w Watcher) PTZStreams() []Stream {
	var out []Stream
	for _, s := range w.Streams {
		if s.PTZEnabled() {
			out = append(out, s)
		}
	}
	return out
}

// Warnings lists valid-but-questionable settings worth logging at startup.
func (w Watcher) Warnings() []string {
	var out []string
	for _, s := range w.Streams {
		if s.PTZEnabled() && !s.MotionInputEnabled() {
			out = append(out, fmt.Sprintf("stream %q has ptz enabled but motion_input off: "+
				"the engine will not compensate for camera moves and track IDs will churn", s.ID))
		}
	}
	return out
}

// RedactSecrets returns config.json with every ptz.password replaced by
// RedactedPassword, for display. Everything else is preserved.
func RedactSecrets(raw []byte) ([]byte, error) {
	return rewritePasswords(raw, func(_ int, _ string, pw string) string {
		if pw == "" {
			return ""
		}
		return RedactedPassword
	})
}

// RestoreSecrets undoes RedactSecrets on a config being saved: any ptz.password
// still equal to RedactedPassword is replaced by the stored config's password
// for the stream with the same id.
func RestoreSecrets(incoming, stored []byte) ([]byte, error) {
	old := map[string]string{}
	if len(bytes.TrimSpace(stored)) > 0 {
		if _, err := rewritePasswords(stored, func(_ int, id string, pw string) string {
			old[id] = pw
			return pw
		}); err != nil {
			return nil, err
		}
	}
	return rewritePasswords(incoming, func(_ int, id string, pw string) string {
		if pw == RedactedPassword {
			return old[id]
		}
		return pw
	})
}

// rewritePasswords calls fn for each stream that has a ptz object and stores
// its return value as that stream's ptz.password ("" removes the key).
func rewritePasswords(raw []byte, fn func(idx int, id, pw string) string) ([]byte, error) {
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	streams, _ := doc["streams"].([]any)
	for i, sv := range streams {
		s, ok := sv.(map[string]any)
		if !ok {
			continue
		}
		ptz, ok := s["ptz"].(map[string]any)
		if !ok {
			continue
		}
		id, _ := s["id"].(string)
		pw, _ := ptz["password"].(string)
		if nv := fn(i, id, pw); nv != "" {
			ptz["password"] = nv
		} else {
			delete(ptz, "password")
		}
	}
	return json.MarshalIndent(doc, "", "  ")
}
