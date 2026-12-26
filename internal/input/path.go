package input

import (
	"math"
	"time"
)

// Point is a screen-space integer coordinate used for pointer trajectories.
type Point struct {
	X int
	Y int
}

// PolylineLength returns the total Euclidean length of a polyline.
func PolylineLength(points []Point) float64 {
	total := 0.0
	for i := 1; i < len(points); i++ {
		total += segmentLength(points[i-1], points[i])
	}
	return total
}

func segmentLength(a, b Point) float64 {
	return math.Hypot(float64(b.X-a.X), float64(b.Y-a.Y))
}

// ResamplePath turns a polyline into roughly steps evenly-spaced samples along
// its length, guaranteeing every original vertex is visited. The returned
// slice includes the start point and ends at the final point.
func ResamplePath(points []Point, steps int) []Point {
	if len(points) == 0 {
		return nil
	}
	if len(points) == 1 {
		return []Point{points[0]}
	}
	segments := len(points) - 1
	if steps < segments {
		steps = segments
	}
	out := make([]Point, 0, steps+1)
	out = append(out, points[0])

	total := PolylineLength(points)
	if total == 0 {
		for i := 0; i < steps; i++ {
			out = append(out, points[len(points)-1])
		}
		return out
	}

	remaining := steps
	for i := 0; i < segments; i++ {
		segLen := segmentLength(points[i], points[i+1])
		var segSteps int
		if i == segments-1 {
			segSteps = remaining
		} else {
			segSteps = int(math.Round(float64(steps) * segLen / total))
			minSteps := 1
			if segLen == 0 {
				minSteps = 0
			}
			if segSteps < minSteps {
				segSteps = minSteps
			}
			maxAllowed := remaining - (segments - 1 - i)
			if segSteps > maxAllowed {
				segSteps = maxAllowed
			}
			if segSteps < 0 {
				segSteps = 0
			}
		}
		remaining -= segSteps
		for s := 1; s <= segSteps; s++ {
			t := float64(s) / float64(segSteps)
			out = append(out, Point{
				X: int(math.Round(float64(points[i].X) + t*float64(points[i+1].X-points[i].X))),
				Y: int(math.Round(float64(points[i].Y) + t*float64(points[i+1].Y-points[i].Y))),
			})
		}
	}
	return out
}

// MaxScrollSteps caps wheel notches emitted per scroll call so a single
// oversized dy/dx cannot fling a page straight to the bottom.
const MaxScrollSteps = 10

// ClampScrollSteps limits a signed wheel-step count to [-MaxScrollSteps, MaxScrollSteps].
func ClampScrollSteps(n int) int {
	if n > MaxScrollSteps {
		return MaxScrollSteps
	}
	if n < -MaxScrollSteps {
		return -MaxScrollSteps
	}
	return n
}

const (
	minNaturalMove = 90 * time.Millisecond
	maxNaturalMove = 420 * time.Millisecond
	movePerPixel   = 250 * time.Microsecond
)

// AdaptiveMoveDuration returns a human-like pointer travel duration scaled by
// distance. Very short moves skip animation; long moves cap at 420ms.
func AdaptiveMoveDuration(from, to Point) time.Duration {
	d := segmentLength(from, to)
	if d < 1.5 {
		return 0
	}
	dur := minNaturalMove + time.Duration(d*float64(movePerPixel))
	if dur > maxNaturalMove {
		dur = maxNaturalMove
	}
	return dur
}

// NaturalPath returns a slightly bowed and jittered curve from -> to.
// Both endpoints are preserved exactly and the result is deterministic for
// identical coordinates, so replays and tests stay stable.
func NaturalPath(from, to Point) []Point {
	dx := float64(to.X - from.X)
	dy := float64(to.Y - from.Y)
	dist := math.Hypot(dx, dy)
	if dist < 6 {
		return []Point{from, to}
	}
	// Unit perpendicular to the direct line.
	perpX, perpY := -dy/dist, dx/dist
	bow := math.Min(math.Max(dist*0.025, 3), 18)
	sign := 1.0
	if (from.X+to.X+from.Y+to.Y)%2 != 0 {
		sign = -1
	}
	seed := float64(from.X*3+to.X+from.Y*5+to.Y) * 0.017
	anchors := make([]Point, 0, 5)
	anchors = append(anchors, from)
	for i := 1; i <= 3; i++ {
		t := float64(i) / 4
		offset := bow*math.Sin(math.Pi*t)*sign + math.Sin(seed+t*6.28)*1.2
		x := float64(from.X) + dx*t + perpX*offset
		y := float64(from.Y) + dy*t + perpY*offset
		anchors = append(anchors, Point{X: int(math.Round(x)), Y: int(math.Round(y))})
	}
	anchors = append(anchors, to)
	return SmoothPath(anchors, 8)
}

// SmoothPath interpolates a polyline with a Catmull-Rom spline through all
// points. Endpoints are preserved exactly. samplesPerSegment controls how many
// intermediate samples each segment contributes (default 12 when <= 0).
func SmoothPath(points []Point, samplesPerSegment int) []Point {
	if len(points) < 3 {
		return append([]Point(nil), points...)
	}
	if samplesPerSegment <= 0 {
		samplesPerSegment = 12
	}
	n := len(points)
	out := make([]Point, 0, (n-1)*samplesPerSegment+1)
	for i := 0; i < n-1; i++ {
		p0 := points[max(i-1, 0)]
		p1 := points[i]
		p2 := points[i+1]
		p3 := points[min(i+2, n-1)]
		for s := 0; s < samplesPerSegment; s++ {
			t := float64(s) / float64(samplesPerSegment)
			t2 := t * t
			t3 := t2 * t
			x := 0.5 * ((2 * float64(p1.X)) +
				(-float64(p0.X)+float64(p2.X))*t +
				(2*float64(p0.X)-5*float64(p1.X)+4*float64(p2.X)-float64(p3.X))*t2 +
				(-float64(p0.X)+3*float64(p1.X)-3*float64(p2.X)+float64(p3.X))*t3)
			y := 0.5 * ((2 * float64(p1.Y)) +
				(-float64(p0.Y)+float64(p2.Y))*t +
				(2*float64(p0.Y)-5*float64(p1.Y)+4*float64(p2.Y)-float64(p3.Y))*t2 +
				(-float64(p0.Y)+3*float64(p1.Y)-3*float64(p2.Y)+float64(p3.Y))*t3)
			out = append(out, Point{X: int(math.Round(x)), Y: int(math.Round(y))})
		}
	}
	out = append(out, points[n-1])
	return out
}
