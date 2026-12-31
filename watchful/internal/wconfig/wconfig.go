// Package wconfig reads the parts of the watcher's config.json that Watchful
// needs: each stream's ptz block and whether its engine has motion feedback.
package wconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// PTZ is a stream's ptz block (see internal/config in the watcher).
type PTZ struct {
	Enabled      bool   `json:"enabled"`
	ONVIF        string `json:"onvif"`
	User         string `json:"user"`
	Password     string `json:"password"`
	PasswordFile string `json:"password_file"`
	Profile      string `json:"profile"`
	Policy       string `json:"policy"`
}

// Camera is one Watchful-driven stream.
type Camera struct {
	ID       string
	PTZ      PTZ
	Feedback bool // the engine's motion_input is on
	SettleMS int  // engine settle time (default 150)
	PeriodMS int  // analytics publish period (0 = template default)
}

// DefaultProfile is used when a ptz block names none.
const DefaultProfile = "amcrest-ip4m-1041b"

type motionInput struct {
	Enabled  bool
	SettleMS *int
}

func (m *motionInput) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	var flag bool
	if err := json.Unmarshal(b, &flag); err == nil {
		m.Enabled = flag
		return nil
	}
	var o struct {
		Enabled  *bool `json:"enabled"`
		SettleMS *int  `json:"settle_ms"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return fmt.Errorf("motion_input: %w", err)
	}
	m.Enabled = o.Enabled == nil || *o.Enabled
	m.SettleMS = o.SettleMS
	return nil
}

// Load returns every stream with ptz enabled.
func Load(path string) ([]Camera, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse decodes config.json content.
func Parse(data []byte) ([]Camera, error) {
	var doc struct {
		Streams []struct {
			ID                string       `json:"id"`
			PTZ               *PTZ         `json:"ptz"`
			MotionInput       *motionInput `json:"motion_input"`
			AnalyticsPeriodMS int          `json:"analytics_period_ms"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	var out []Camera
	for _, s := range doc.Streams {
		if s.PTZ == nil || !s.PTZ.Enabled {
			continue
		}
		c := Camera{ID: s.ID, PTZ: *s.PTZ, SettleMS: 150, PeriodMS: s.AnalyticsPeriodMS}
		if c.PTZ.Profile == "" {
			c.PTZ.Profile = DefaultProfile
		}
		if s.MotionInput != nil && s.MotionInput.Enabled {
			c.Feedback = true
			if s.MotionInput.SettleMS != nil {
				c.SettleMS = *s.MotionInput.SettleMS
			}
		}
		if c.ID == "" || c.PTZ.ONVIF == "" || c.PTZ.User == "" {
			return nil, fmt.Errorf("config: stream %q: ptz needs onvif and user", c.ID)
		}
		out = append(out, c)
	}
	return out, nil
}

// Password returns the camera password, reading password_file when set.
func (c Camera) Password() (string, error) {
	if c.PTZ.PasswordFile != "" {
		b, err := os.ReadFile(c.PTZ.PasswordFile)
		if err != nil {
			return "", fmt.Errorf("stream %q: password_file: %w", c.ID, err)
		}
		pw := strings.TrimRight(string(b), "\r\n")
		if pw == "" {
			return "", fmt.Errorf("stream %q: password_file %s is empty", c.ID, c.PTZ.PasswordFile)
		}
		return pw, nil
	}
	if c.PTZ.Password == "" {
		return "", errors.New("no camera password configured")
	}
	return c.PTZ.Password, nil
}
