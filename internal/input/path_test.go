package input

import "testing"

func TestResamplePathVisitsVertices(t *testing.T) {
	points := []Point{{X: 0, Y: 0}, {X: 10, Y: 0}, {X: 10, Y: 10}}
	samples := ResamplePath(points, 10)
	if len(samples) != 11 {
		t.Fatalf("expected 11 samples, got %d: %v", len(samples), samples)
	}
	if samples[0] != (Point{0, 0}) || samples[len(samples)-1] != (Point{10, 10}) {
		t.Fatalf("endpoints not preserved: %v", samples)
	}
	foundCorner := false
	for _, p := range samples {
		if p == (Point{10, 0}) {
			foundCorner = true
		}
	}
	if !foundCorner {
		t.Fatalf("polyline corner (10,0) was skipped: %v", samples)
	}
}

func TestResamplePathEnsuresEachSegment(t *testing.T) {
	points := []Point{{X: 0, Y: 0}, {X: 1, Y: 0}, {X: 1, Y: 1}, {X: 2, Y: 1}, {X: 2, Y: 2}}
	samples := ResamplePath(points, 2) // fewer steps than segments
	if len(samples) != 5 {
		t.Fatalf("expected one step per segment (5 samples), got %d: %v", len(samples), samples)
	}
	for i, want := range points {
		if samples[i] != want {
			t.Fatalf("sample %d = %v, want %v", i, samples[i], want)
		}
	}
}

func TestResamplePathZeroLength(t *testing.T) {
	points := []Point{{X: 5, Y: 5}, {X: 5, Y: 5}}
	samples := ResamplePath(points, 4)
	if len(samples) != 5 {
		t.Fatalf("expected 5 samples, got %d", len(samples))
	}
	for _, p := range samples {
		if p != (Point{5, 5}) {
			t.Fatalf("unexpected sample %v", p)
		}
	}
}

func TestClampScrollSteps(t *testing.T) {
	cases := []struct{ in, want int }{
		{0, 0}, {1, 1}, {-3, -3}, {10, 10}, {-10, -10},
		{11, 10}, {380, 10}, {-3000, -10},
	}
	for _, c := range cases {
		if got := ClampScrollSteps(c.in); got != c.want {
			t.Fatalf("ClampScrollSteps(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestAdaptiveMoveDurationScalesWithDistance(t *testing.T) {
	origin := Point{X: 100, Y: 100}
	if d := AdaptiveMoveDuration(origin, Point{X: 100, Y: 100}); d != 0 {
		t.Fatalf("same-point move should be 0, got %v", d)
	}
	near := AdaptiveMoveDuration(origin, Point{X: 120, Y: 100})
	far := AdaptiveMoveDuration(origin, Point{X: 900, Y: 100})
	if near <= 0 || far <= near {
		t.Fatalf("expected duration to grow with distance: near=%v far=%v", near, far)
	}
	if far > maxNaturalMove {
		t.Fatalf("far duration %v exceeds cap %v", far, maxNaturalMove)
	}
	if d := AdaptiveMoveDuration(origin, Point{X: 10000, Y: 10000}); d != maxNaturalMove {
		t.Fatalf("very long move should cap at %v, got %v", maxNaturalMove, d)
	}
}

func TestNaturalPathCurvesAndPreservesEndpoints(t *testing.T) {
	from := Point{X: 50, Y: 200}
	to := Point{X: 650, Y: 200}
	path := NaturalPath(from, to)
	if len(path) < 3 {
		t.Fatalf("expected a multi-point curved path, got %v", path)
	}
	if path[0] != from || path[len(path)-1] != to {
		t.Fatalf("endpoints not preserved: first=%v last=%v", path[0], path[len(path)-1])
	}
	offAxis := 0
	for _, p := range path[1 : len(path)-1] {
		if p.Y != from.Y {
			offAxis++
		}
	}
	if offAxis == 0 {
		t.Fatalf("expected slight curve/jitter off the straight line, got %v", path)
	}
	if PolylineLength(path) <= segmentLength(from, to) {
		t.Fatalf("curved path should be longer than straight line")
	}
	// Deterministic for identical input.
	again := NaturalPath(from, to)
	if len(again) != len(path) {
		t.Fatalf("path not deterministic: len %d vs %d", len(again), len(path))
	}
	for i := range path {
		if again[i] != path[i] {
			t.Fatalf("path not deterministic at %d: %v vs %v", i, path[i], again[i])
		}
	}
	// Very short hops stay a direct two-point move.
	if short := NaturalPath(Point{X: 10, Y: 10}, Point{X: 11, Y: 11}); len(short) != 2 {
		t.Fatalf("short move should remain direct, got %v", short)
	}
	if d := AdaptiveMoveDuration(from, to); d < minNaturalMove || d > maxNaturalMove {
		t.Fatalf("unexpected adaptive duration %v", d)
	}
}

func TestSmoothPathPreservesEndpointsAndCount(t *testing.T) {
	points := []Point{{X: 0, Y: 0}, {X: 10, Y: 0}, {X: 20, Y: 10}}
	samples := SmoothPath(points, 4)
	if len(samples) != 9 {
		t.Fatalf("expected 9 samples, got %d: %v", len(samples), samples)
	}
	if samples[0] != points[0] || samples[len(samples)-1] != points[len(points)-1] {
		t.Fatalf("endpoints not preserved: %v", samples)
	}
	// Catmull-Rom must produce a curve, not just linear interpolation.
	curved := false
	for _, p := range samples {
		if p.X >= 13 && p.X <= 18 && p.Y > 3 {
			curved = true
		}
	}
	if !curved {
		t.Fatalf("expected curved intermediate points, got %v", samples)
	}
	if got := SmoothPath(points[:2], 4); len(got) != 2 || got[0] != points[0] || got[1] != points[1] {
		t.Fatalf("two-point path should be unchanged, got %v", got)
	}
}
