// Package calib fits a camera's lens model by stepping the camera past a
// stationary person and watching where argus places them (`watchful
// calibrate`). Run it with the stream's motion_input off, so the engine does
// no compensation.
package calib

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"watchful/internal/clock"
	"watchful/internal/geom"
	"watchful/internal/ptz"
)

// Observe returns the normalised image position (u, v in -1..1) of the one
// person in view, averaged over a few frames captured after the camera
// settled.
type Observe func(ctx context.Context) (u, v float64, err error)

// Mover moves the camera.
type Mover interface {
	MoveTo(ctx context.Context, to ptz.Pose) (ptz.Move, error)
}

// Steps are the offsets, in degrees, applied to each axis.
var Steps = []float64{-30, -20, -10, 0, 10, 20, 30}

// Run steps pan, then tilt, around start and fits the lens. Steps that
// lose the person or cross the dead zone are skipped.
func Run(ctx context.Context, mv Mover, observe Observe, prof *ptz.Profile, start ptz.Pose,
	clk clock.Clock, settle time.Duration, log io.Writer) (geom.Lens, error) {

	lens := prof.Lens
	base := prof.ToAngle(start)
	collect := func(axis string) ([]geom.OffsetSample, error) {
		var out []geom.OffsetSample
		for _, step := range Steps {
			a := base
			if axis == "pan" {
				a.Pan += step
			} else {
				a.Tilt += step / 2 // the vertical field of view is narrower
			}
			to, clamped := prof.FromAngle(a)
			if clamped || prof.CrossesDeadZone(start, to) {
				fmt.Fprintf(log, "%s %+5.1f deg: skipped (out of reach)\n", axis, step)
				continue
			}
			m, err := mv.MoveTo(ctx, to)
			if err != nil {
				return nil, err
			}
			if err := clk.Sleep(ctx, settle); err != nil {
				return nil, err
			}
			u, v, err := observe(ctx)
			if err != nil {
				fmt.Fprintf(log, "%s %+5.1f deg: no observation (%v)\n", axis, step, err)
				continue
			}
			got := prof.ToAngle(m.To)
			// Image y grows downward; the lens maps v to an angle below the
			// axis, i.e. a(v) = pose_elevation - target_elevation.
			if axis == "pan" {
				out = append(out, geom.OffsetSample{Pose: got.Pan, U: u})
			} else {
				out = append(out, geom.OffsetSample{Pose: -got.Tilt, U: v})
			}
			fmt.Fprintf(log, "%s %+5.1f deg: u=%+.3f v=%+.3f\n", axis, step, u, v)
		}
		return out, nil
	}
	ps, err := collect("pan")
	if err != nil {
		return lens, err
	}
	ts, err := collect("tilt")
	if err != nil {
		return lens, err
	}
	if _, err := mv.MoveTo(ctx, start); err != nil {
		return lens, err
	}
	x, _, err := geom.FitWithOffset(ps)
	if err != nil {
		return lens, fmt.Errorf("pan: %w", err)
	}
	lens.X = x
	if y, _, err := geom.FitWithOffset(ts); err == nil {
		lens.Y = y
	} else {
		fmt.Fprintf(log, "tilt fit skipped: %v\n", err)
	}
	if err := lens.Validate(); err != nil {
		return prof.Lens, fmt.Errorf("fitted lens is not usable: %w", err)
	}
	// Keep the nominal field of view consistent with the fitted curve.
	ex, ey := lens.Offset(1, 1)
	lens.HFOV, lens.VFOV = 2*math.Abs(ex), 2*math.Abs(ey)
	return lens, nil
}

// ErrNoPerson is returned by an Observe when the frame does not hold exactly
// one person.
var ErrNoPerson = errors.New("need exactly one person in view")
