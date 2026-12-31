// Package probe measures a camera's slew timing and dead zone, to check or
// refresh its profile (`watchful probe`).
package probe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"watchful/internal/clock"
	"watchful/internal/ptz"
)

// Sample is one timed move.
type Sample struct {
	Delta float64 // distance in camera units
	Secs  float64 // wall time the move took
}

// FitLine fits secs = a + b*delta by least squares.
func FitLine(s []Sample) (a, b float64, err error) {
	if len(s) < 2 {
		return 0, 0, errors.New("need at least two samples")
	}
	var n, sx, sy, sxx, sxy float64
	for _, p := range s {
		n++
		sx += p.Delta
		sy += p.Secs
		sxx += p.Delta * p.Delta
		sxy += p.Delta * p.Secs
	}
	den := n*sxx - sx*sx
	if math.Abs(den) < 1e-12 {
		return 0, 0, errors.New("samples need different move lengths")
	}
	b = (n*sxy - sx*sy) / den
	a = (sy - b*sx) / n
	return a, b, nil
}

// Result is what a probe measured.
type Result struct {
	Pan, Tilt        []Sample
	PanOverheadS     float64
	PanSlewDegPerS   float64
	TiltOverheadS    float64
	TiltSPerUnit     float64
	DeadZoneMoveS    float64 // measured time of a short dead-zone crossing
	DeadZonePenaltyS float64 // that time minus the fitted no-dead-zone time
	DeadZoneTested   bool
}

// Run times a series of moves. It returns the camera to where it started.
func Run(ctx context.Context, cam ptz.Camera, prof *ptz.Profile, clk clock.Clock, log io.Writer) (Result, error) {
	var r Result
	st, err := cam.Status(ctx)
	if err != nil {
		return r, fmt.Errorf("status: %w", err)
	}
	orig := st.Pose
	timed := func(to ptz.Pose) (float64, error) {
		t0 := clk.Now()
		if err := cam.AbsoluteMove(ctx, to, prof.ONVIF.Speed); err != nil {
			return 0, err
		}
		if !prof.Behaviour.AbsoluteMoveBlocks {
			for {
				s, err := cam.Status(ctx)
				if err != nil {
					return 0, err
				}
				if !s.Moving {
					break
				}
				if err := clk.Sleep(ctx, 50*time.Millisecond); err != nil {
					return 0, err
				}
			}
		}
		return clk.Now().Sub(t0).Seconds(), nil
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = cam.AbsoluteMove(ctx, orig, prof.ONVIF.Speed)
	}()

	// Pan: stay on the side of the dead zone the camera is on.
	lo, hi := prof.Pan.Min, prof.Pan.Max
	if dz := prof.Pan.DeadZone; len(dz) == 2 {
		if orig.Pan <= dz[0] {
			hi = dz[0]
		} else {
			lo = dz[1]
		}
	}
	lo, hi = lo+0.02, hi-0.02
	level := prof.Tilt.Level
	start := ptz.Pose{Pan: lo, Tilt: level}
	if _, err := timed(start); err != nil {
		return r, err
	}
	for _, d := range []float64{0.1, 0.2, 0.4} {
		if lo+d > hi {
			break
		}
		for _, to := range []ptz.Pose{{Pan: lo + d, Tilt: level}, start} {
			s, err := timed(to)
			if err != nil {
				return r, err
			}
			r.Pan = append(r.Pan, Sample{Delta: d, Secs: s})
			fmt.Fprintf(log, "pan  %.2f units: %.2fs\n", d, s)
		}
	}
	// Tilt: from level towards the ceiling.
	for _, d := range []float64{0.2, 0.4, 0.6} {
		if level-d < prof.Tilt.Min {
			break
		}
		for _, to := range []ptz.Pose{{Pan: lo, Tilt: level - d}, start} {
			s, err := timed(to)
			if err != nil {
				return r, err
			}
			r.Tilt = append(r.Tilt, Sample{Delta: d, Secs: s})
			fmt.Fprintf(log, "tilt %.2f units: %.2fs\n", d, s)
		}
	}
	a, b, err := FitLine(r.Pan)
	if err != nil {
		return r, fmt.Errorf("pan fit: %w", err)
	}
	r.PanOverheadS, r.PanSlewDegPerS = a, prof.Pan.DegPerUnit/b
	if a, b, err := FitLine(r.Tilt); err == nil {
		r.TiltOverheadS, r.TiltSPerUnit = a, b
	}
	// Dead zone: a short hop across its edge.
	if dz := prof.Pan.DeadZone; len(dz) == 2 {
		from := ptz.Pose{Pan: dz[0] - 0.05, Tilt: level}
		to := ptz.Pose{Pan: dz[0] + 0.1, Tilt: level}
		if orig.Pan >= dz[1] {
			from, to = ptz.Pose{Pan: dz[1] + 0.05, Tilt: level}, ptz.Pose{Pan: dz[1] - 0.1, Tilt: level}
		}
		if _, err := timed(from); err != nil {
			return r, err
		}
		s, err := timed(to)
		if err != nil {
			return r, err
		}
		if _, err := timed(from); err != nil {
			return r, err
		}
		r.DeadZoneTested = true
		r.DeadZoneMoveS = s
		r.DeadZonePenaltyS = s - (r.PanOverheadS + 0.15*prof.Pan.DegPerUnit/r.PanSlewDegPerS)
		fmt.Fprintf(log, "dead zone hop: %.2fs\n", s)
	}
	return r, nil
}

// Report compares a result with the profile.
func Report(w io.Writer, r Result, prof *ptz.Profile) {
	row := func(name string, have, got float64) {
		flag := ""
		if have != 0 && math.Abs(got-have)/math.Abs(have) > 0.15 {
			flag = "  <-- differs by more than 15%"
		}
		fmt.Fprintf(w, "%-24s profile %8.3f   measured %8.3f%s\n", name, have, got, flag)
	}
	fmt.Fprintf(w, "\nprofile %s\n", prof.Name)
	row("pan.slew_deg_per_s", prof.Pan.SlewDegPerS, r.PanSlewDegPerS)
	row("pan.overhead_s", prof.Pan.OverheadS, r.PanOverheadS)
	row("tilt.s_per_unit", prof.Tilt.SPerUnit, r.TiltSPerUnit)
	row("tilt.overhead_s", prof.Tilt.OverheadS, r.TiltOverheadS)
	if r.DeadZoneTested {
		row("pan.dead_zone_penalty_s", prof.Pan.DeadZonePenaltyS, r.DeadZonePenaltyS)
	}
}
