// Package geom converts between image positions and world directions for a
// pan/tilt camera, and models its lens.
//
// Conventions:
//   - World Angle: Pan is yaw in degrees (positive = right), Tilt is elevation
//     in degrees (positive = up, 0 = level).
//   - Image position: normalised u, v in [-1, 1]; u = 2x/W - 1 (right
//     positive), v = 2y/H - 1 (down positive). (0, 0) is the optical axis.
//   - Lens offsets: ax, ay in degrees from the optical axis; ax right
//     positive, ay down positive.
package geom

import (
	"errors"
	"math"
)

// Angle is a direction in the camera's world frame, in degrees.
type Angle struct {
	Pan  float64 `json:"pan" yaml:"pan"`
	Tilt float64 `json:"tilt" yaml:"tilt"`
}

const deg = math.Pi / 180

// WrapDeg maps an angle into [-180, 180).
func WrapDeg(a float64) float64 {
	a = math.Mod(a+180, 360)
	if a < 0 {
		a += 360
	}
	return a - 180
}

// Sub returns a-b with the pan difference wrapped into [-180, 180).
func (a Angle) Sub(b Angle) Angle { return Angle{WrapDeg(a.Pan - b.Pan), a.Tilt - b.Tilt} }

// Add returns a+b with pan wrapped.
func (a Angle) Add(b Angle) Angle { return Angle{WrapDeg(a.Pan + b.Pan), a.Tilt + b.Tilt} }

// Scale returns a*k (no wrapping; for velocities and offsets).
func (a Angle) Scale(k float64) Angle { return Angle{a.Pan * k, a.Tilt * k} }

// Dist is the angular distance between two directions in degrees (great circle).
func Dist(a, b Angle) float64 {
	va, vb := unit(a), unit(b)
	d := va[0]*vb[0] + va[1]*vb[1] + va[2]*vb[2]
	return math.Acos(math.Max(-1, math.Min(1, d))) / deg
}

func unit(a Angle) [3]float64 {
	ce := math.Cos(a.Tilt * deg)
	return [3]float64{ce * math.Sin(a.Pan*deg), math.Sin(a.Tilt * deg), ce * math.Cos(a.Pan*deg)}
}

// Lens maps a normalised image coordinate to an angle from the optical axis
// with an odd polynomial per axis: a(u) = c1*u + c3*u^3 + c5*u^5 (degrees).
// With no coefficients the axis is linear in angle across its field of view,
// a fair first guess for a wide lens with barrel distortion.
type Lens struct {
	HFOV float64   `yaml:"hfov_deg" json:"hfov_deg"`       // full horizontal field of view, degrees
	VFOV float64   `yaml:"vfov_deg" json:"vfov_deg"`       // full vertical field of view, degrees
	X    []float64 `yaml:"x,omitempty" json:"x,omitempty"` // [c1, c3, c5...] for u; empty = [HFOV/2]
	Y    []float64 `yaml:"y,omitempty" json:"y,omitempty"` // [c1, c3, c5...] for v; empty = [VFOV/2]
}

// Validate checks the lens is usable.
func (l Lens) Validate() error {
	if !(l.HFOV > 1 && l.HFOV < 179) || !(l.VFOV > 1 && l.VFOV < 179) {
		return errors.New("lens fov must be between 1 and 179 degrees")
	}
	for _, c := range [][]float64{l.xc(), l.yc()} {
		if len(c) > 3 {
			return errors.New("lens polynomial has at most 3 coefficients (c1, c3, c5)")
		}
		// Must be monotonic over [-1.2, 1.2] or the inverse is ambiguous.
		prev := math.Inf(-1)
		for i := -120; i <= 120; i++ {
			a := poly(c, float64(i)/100)
			if a <= prev {
				return errors.New("lens polynomial is not monotonic over the frame")
			}
			prev = a
		}
		if math.Abs(poly(c, 1.2)) >= 89 {
			return errors.New("lens polynomial reaches 90 degrees inside the frame")
		}
	}
	return nil
}

func (l Lens) xc() []float64 {
	if len(l.X) > 0 {
		return l.X
	}
	return []float64{l.HFOV / 2}
}

func (l Lens) yc() []float64 {
	if len(l.Y) > 0 {
		return l.Y
	}
	return []float64{l.VFOV / 2}
}

func poly(c []float64, u float64) float64 {
	a, p := 0.0, u
	for _, k := range c {
		a += k * p
		p *= u * u
	}
	return a
}

func dpoly(c []float64, u float64) float64 {
	d, p := 0.0, 1.0
	for i, k := range c {
		n := float64(2*i + 1)
		d += n * k * p
		p *= u * u
	}
	return d
}

// invPoly solves poly(c, u) = a for u by Newton's method.
func invPoly(c []float64, a float64) float64 {
	u := a / c[0]
	for i := 0; i < 30; i++ {
		f := poly(c, u) - a
		d := dpoly(c, u)
		if d == 0 {
			break
		}
		step := f / d
		u -= step
		if math.Abs(step) < 1e-12 {
			break
		}
	}
	return u
}

// Offset returns the angles from the optical axis for image point (u, v).
func (l Lens) Offset(u, v float64) (ax, ay float64) { return poly(l.xc(), u), poly(l.yc(), v) }

// Image returns the image point for angles (ax, ay) from the optical axis.
func (l Lens) Image(ax, ay float64) (u, v float64) { return invPoly(l.xc(), ax), invPoly(l.yc(), ay) }

// ToWorld returns the world direction of image point (u, v) seen from pose.
func (l Lens) ToWorld(pose Angle, u, v float64) Angle {
	ax, ay := l.Offset(u, v)
	// Camera frame: x right, y up, z forward.
	x, y, z := math.Tan(ax*deg), -math.Tan(ay*deg), 1.0
	n := math.Sqrt(x*x + y*y + z*z)
	x, y, z = x/n, y/n, z/n
	p, t := pose.Pan*deg, pose.Tilt*deg
	// Pitch up by tilt, then yaw right by pan.
	y1 := y*math.Cos(t) + z*math.Sin(t)
	z1 := -y*math.Sin(t) + z*math.Cos(t)
	x2 := x*math.Cos(p) + z1*math.Sin(p)
	z2 := -x*math.Sin(p) + z1*math.Cos(p)
	return Angle{Pan: WrapDeg(math.Atan2(x2, z2) / deg), Tilt: math.Asin(math.Max(-1, math.Min(1, y1))) / deg}
}

// ToImage returns where world direction w appears from pose. ok is false
// when w is behind the camera.
func (l Lens) ToImage(pose Angle, w Angle) (u, v float64, ok bool) {
	wv := unit(w)
	p, t := pose.Pan*deg, pose.Tilt*deg
	x1 := wv[0]*math.Cos(p) - wv[2]*math.Sin(p)
	z1 := wv[0]*math.Sin(p) + wv[2]*math.Cos(p)
	y := wv[1]*math.Cos(t) - z1*math.Sin(t)
	z := wv[1]*math.Sin(t) + z1*math.Cos(t)
	if z <= 1e-6 {
		return 0, 0, false
	}
	ax := math.Atan(x1/z) / deg
	ay := -math.Atan(y/z) / deg
	u, v = l.Image(ax, ay)
	return u, v, true
}

// AimFor returns the pose that puts world direction w at image point (u, v).
func (l Lens) AimFor(w Angle, u, v float64) Angle {
	pose := w
	for i := 0; i < 20; i++ {
		got := l.ToWorld(pose, u, v)
		e := w.Sub(got)
		pose = Angle{WrapDeg(pose.Pan + e.Pan), pose.Tilt + e.Tilt}
		if math.Abs(e.Pan) < 1e-6 && math.Abs(e.Tilt) < 1e-6 {
			break
		}
	}
	return pose
}

// Sample is one calibration observation: image coordinate u (or v) and the
// known angle from the optical axis it corresponds to.
type Sample struct{ U, A float64 }

// FitOdd fits a(u) = c1*u + c3*u^3 (terms = 2) or just c1*u (terms = 1) by
// least squares.
func FitOdd(samples []Sample, terms int) ([]float64, error) {
	if terms < 1 || terms > 2 {
		return nil, errors.New("terms must be 1 or 2")
	}
	if len(samples) < terms {
		return nil, errors.New("not enough samples")
	}
	if terms == 1 {
		var su, sa float64
		for _, s := range samples {
			su += s.U * s.U
			sa += s.U * s.A
		}
		if su == 0 {
			return nil, errors.New("degenerate samples")
		}
		return []float64{sa / su}, nil
	}
	// Normal equations for basis (u, u^3).
	var s11, s13, s33, b1, b3 float64
	for _, s := range samples {
		u1, u3 := s.U, s.U*s.U*s.U
		s11 += u1 * u1
		s13 += u1 * u3
		s33 += u3 * u3
		b1 += u1 * s.A
		b3 += u3 * s.A
	}
	det := s11*s33 - s13*s13
	if math.Abs(det) < 1e-12 {
		return nil, errors.New("degenerate samples: need points spread across the frame")
	}
	return []float64{(b1*s33 - b3*s13) / det, (s11*b3 - s13*b1) / det}, nil
}

// OffsetSample is a calibration observation where the target's bearing is
// unknown but fixed: the camera was at Pose degrees on this axis and the
// target appeared at image coordinate U.
type OffsetSample struct{ Pose, U float64 }

// FitWithOffset fits a(u) = c1*u + c3*u^3 together with the target's fixed
// bearing theta, from a(u_i) = theta - pose_i. Returns [c1, c3] and theta.
func FitWithOffset(samples []OffsetSample) ([]float64, float64, error) {
	if len(samples) < 4 {
		return nil, 0, errors.New("need at least four samples")
	}
	// Unknowns x = (c1, c3, theta); rows [u, u^3, -1] . x = -pose.
	var ata [3][3]float64
	var atb [3]float64
	for _, s := range samples {
		row := [3]float64{s.U, s.U * s.U * s.U, -1}
		for i := 0; i < 3; i++ {
			for j := 0; j < 3; j++ {
				ata[i][j] += row[i] * row[j]
			}
			atb[i] += row[i] * -s.Pose
		}
	}
	x, ok := solve3(ata, atb)
	if !ok {
		return nil, 0, errors.New("degenerate samples: spread the target across the frame")
	}
	return []float64{x[0], x[1]}, x[2], nil
}

func solve3(a [3][3]float64, b [3]float64) ([3]float64, bool) {
	// Gaussian elimination with partial pivoting.
	for c := 0; c < 3; c++ {
		p := c
		for r := c + 1; r < 3; r++ {
			if math.Abs(a[r][c]) > math.Abs(a[p][c]) {
				p = r
			}
		}
		if math.Abs(a[p][c]) < 1e-12 {
			return [3]float64{}, false
		}
		a[c], a[p] = a[p], a[c]
		b[c], b[p] = b[p], b[c]
		for r := c + 1; r < 3; r++ {
			f := a[r][c] / a[c][c]
			for k := c; k < 3; k++ {
				a[r][k] -= f * a[c][k]
			}
			b[r] -= f * b[c]
		}
	}
	var x [3]float64
	for r := 2; r >= 0; r-- {
		s := b[r]
		for k := r + 1; k < 3; k++ {
			s -= a[r][k] * x[k]
		}
		x[r] = s / a[r][r]
	}
	return x, true
}
