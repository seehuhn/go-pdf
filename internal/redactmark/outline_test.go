// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package redactmark

import (
	"math"
	"slices"
	"testing"

	"seehuhn.de/go/geom/vec"
	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/font"
	"seehuhn.de/go/pdf/font/standard"
	"seehuhn.de/go/pdf/graphics/color"
	"seehuhn.de/go/pdf/graphics/content"
	"seehuhn.de/go/pdf/graphics/content/builder"
	"seehuhn.de/go/pdf/graphics/form"
)

func rectQuad(llx, lly, urx, ury float64) Quad {
	return RectQuad(pdf.Rectangle{LLx: llx, LLy: lly, URx: urx, URy: ury})
}

// boundary returns the outline segments of the union of the quads.
func boundary(quads ...Quad) []segment {
	segs, _ := unionBoundary(regionHulls(quads), maxOutlineWork)
	return segs
}

func totalLength(segs []segment) float64 {
	var l float64
	for _, s := range segs {
		l += s[1].Sub(s[0]).Length()
	}
	return l
}

// checkClosed checks that the segments form closed loops: at every point,
// as many segments start as end.
func checkClosed(t *testing.T, segs []segment) {
	t.Helper()
	key := func(v vec.Vec2) [2]float64 {
		return [2]float64{math.Round(v.X * 1e6), math.Round(v.Y * 1e6)}
	}
	deg := map[[2]float64]int{}
	for _, s := range segs {
		deg[key(s[0])]++
		deg[key(s[1])]--
	}
	for p, d := range deg {
		if d != 0 {
			t.Errorf("boundary not closed at (%g, %g)", p[0]/1e6, p[1]/1e6)
		}
	}
}

// insideQuad reports whether p lies in the convex quad q, at least eps away
// from its edges.
func insideQuad(p vec.Vec2, q Quad, eps float64) bool {
	h := hull(q)
	if h == nil {
		return false
	}
	for k := range h {
		e := h[(k+1)%len(h)].Sub(h[k])
		if e.Cross(p.Sub(h[k]))/e.Length() <= eps {
			return false
		}
	}
	return true
}

// checkNotInside checks that no segment runs through the interior of a
// quad.
func checkNotInside(t *testing.T, segs []segment, quads []Quad) {
	t.Helper()
	for _, s := range segs {
		for _, f := range []float64{0.1, 0.5, 0.9} {
			p := s[0].Add(s[1].Sub(s[0]).Mul(f))
			for _, q := range quads {
				if insideQuad(p, q, 1e-6) {
					t.Errorf("segment %v runs inside the union", s)
				}
			}
		}
	}
}

func TestUnionBoundarySharedEdge(t *testing.T) {
	quads := []Quad{rectQuad(0, 0, 10, 5), rectQuad(0, 5, 10, 10)}
	segs := boundary(quads...)
	if l := totalLength(segs); math.Abs(l-40) > 1e-9 {
		t.Errorf("length = %g, want 40", l)
	}
	for _, s := range segs {
		if s[0].Y == 5 && s[1].Y == 5 {
			t.Errorf("segment %v on the shared edge", s)
		}
	}
	checkClosed(t, segs)

	// edges which meet only up to the precision of the content stream
	tilted := Quad{{X: 0, Y: 10}, {X: 10, Y: 10}, {X: 0, Y: 5}, {X: 10, Y: 5.008}}
	segs = boundary(rectQuad(0, 0, 10, 5), tilted)
	for _, s := range segs {
		m := s[0].Add(s[1]).Mul(0.5)
		if m.X > 0 && m.X < 10 && math.Abs(m.Y-5) < 0.02 {
			t.Errorf("segment %v on the shared edge", s)
		}
	}
}

// TestUnionBoundaryStepped checks the contour of a redaction over three
// lines of text, which start and end at different positions.
func TestUnionBoundaryStepped(t *testing.T) {
	quads := []Quad{
		rectQuad(40, 20, 150, 30),
		rectQuad(0, 10, 150, 20),
		rectQuad(0, 0, 80, 10),
	}
	segs := boundary(quads...)

	// horizontal edges: 110 at the top, 80 at the bottom, steps of 40 and
	// 70; vertical edges: 30 on each side
	want := 110.0 + 80 + 40 + 70 + 30 + 30
	if l := totalLength(segs); math.Abs(l-want) > 1e-9 {
		t.Errorf("length = %g, want %g", l, want)
	}
	checkClosed(t, segs)
	checkNotInside(t, segs, quads)
}

func TestUnionBoundaryOverlap(t *testing.T) {
	rotated := Quad{{X: 15, Y: 76}, {X: 84.28, Y: 116}, {X: 30, Y: 50}, {X: 99.28, Y: 90}}
	cases := [][]Quad{
		{rectQuad(0, 0, 10, 10), rectQuad(5, 5, 15, 15)},
		{rectQuad(0, 0, 100, 100), rectQuad(20, 20, 40, 40)},
		{rectQuad(0, 0, 10, 10), rectQuad(0, 0, 10, 10)},
		{rectQuad(0, 0, 10, 10), rectQuad(0, 2, 20, 8)},
		{rectQuad(10, 60, 90, 100), rotated},
		// corners given in an order which makes the quad cross itself
		{rectQuad(0, 0, 10, 10), {{X: 5, Y: 5}, {X: 15, Y: 5}, {X: 15, Y: 15}, {X: 5, Y: 15}}},
	}
	for i, quads := range cases {
		segs := boundary(quads...)
		if len(segs) == 0 {
			t.Errorf("%d: no boundary", i)
		}
		checkClosed(t, segs)
		checkNotInside(t, segs, quads)
	}

	// a quad inside another adds nothing
	outer := boundary(rectQuad(0, 0, 100, 100))
	both := boundary(rectQuad(0, 0, 100, 100), rectQuad(20, 20, 40, 40))
	if a, b := totalLength(outer), totalLength(both); math.Abs(a-b) > 1e-9 {
		t.Errorf("length = %g, want %g", b, a)
	}

	// the left edges overlap on the same side and count once: 34 of the
	// square's perimeter and 26 of the rectangle's
	partial := boundary(rectQuad(0, 0, 10, 10), rectQuad(0, 2, 20, 8))
	if l := totalLength(partial); math.Abs(l-60) > 1e-9 {
		t.Errorf("partial overlap: length = %g, want 60", l)
	}

	// a duplicate quad adds nothing
	dup := boundary(rectQuad(0, 0, 10, 10), rectQuad(0, 0, 10, 10))
	if l := totalLength(dup); math.Abs(l-40) > 1e-9 {
		t.Errorf("duplicate: length = %g, want 40", l)
	}
}

func TestUnionBoundaryDisjoint(t *testing.T) {
	segs := boundary(rectQuad(0, 0, 10, 10), rectQuad(20, 0, 50, 5))
	if l := totalLength(segs); math.Abs(l-(40+70)) > 1e-9 {
		t.Errorf("length = %g, want %g", l, 40.0+70)
	}
	checkClosed(t, segs)
}

func TestUnionBoundaryDegenerate(t *testing.T) {
	q := rectQuad(0, 0, 10, 10)
	line := Quad{{X: 5, Y: 5}, {X: 20, Y: 5}, {X: 5, Y: 5}, {X: 20, Y: 5}}
	point := Quad{{X: 15, Y: 15}, {X: 15, Y: 15}, {X: 15, Y: 15}, {X: 15, Y: 15}}
	want := totalLength(boundary(q))
	got := boundary(q, line, point)
	if l := totalLength(got); math.Abs(l-want) > 1e-9 {
		t.Errorf("length = %g, want %g", l, want)
	}
	if segs := boundary(line, point); len(segs) != 0 {
		t.Errorf("degenerate quads give %d segments", len(segs))
	}
}

// TestUnionBoundaryManyLines checks that a redaction over many lines of text
// still gets one contour.
func TestUnionBoundaryManyLines(t *testing.T) {
	const n = 20000
	quads := make([]Quad, n)
	for i := range quads {
		quads[i] = rectQuad(0, float64(i), 100, float64(i+1))
	}
	segs := boundary(quads...)
	if l, want := totalLength(segs), 2*(100.0+n); math.Abs(l-want) > 1e-6 {
		t.Errorf("length = %g, want %g", l, want)
	}
}

// TestOutlineWorkBounded checks that the work for a region of many
// overlapping quads is not quadratic in their number.
func TestOutlineWorkBounded(t *testing.T) {
	const n = 20000
	quads := make([]Quad, n)
	for i := range quads {
		quads[i] = rectQuad(float64(i)*1e-3, 0, 100, 100)
	}
	var total int64
	b := builder.New(content.Form, nil, pdf.V1_7)
	err := DrawCharged(b, &Mark{Quads: quads}, func(k int64) error {
		total += k
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Harvest(); err != nil {
		t.Fatal(err)
	}
	if total >= n*n/2 {
		t.Errorf("charged %d for %d quads", total, n)
	}
}

// paintsInside checks that everything the content paints lies inside one
// of the quads: filled subpaths lie inside a quad, and strokes and text are
// clipped to such subpaths.
func paintsInside(t *testing.T, ops []content.Operator, quads []Quad) {
	t.Helper()

	num := func(o pdf.Object) float64 {
		switch x := o.(type) {
		case pdf.Integer:
			return float64(x)
		case pdf.Real:
			return float64(x)
		case pdf.Number:
			return float64(x)
		}
		t.Fatalf("unexpected operand %v", o)
		return 0
	}
	var path [][]vec.Vec2
	pathInside := func() bool {
		for _, sp := range path {
			ok := false
			for _, q := range quads {
				in := true
				for _, p := range sp {
					in = in && insideQuad(p, q, -1e-9)
				}
				ok = ok || in
			}
			if !ok {
				return false
			}
		}
		return true
	}

	type gstate struct{ clipped, transformed bool }
	var st gstate
	var stack []gstate
	pendingClip := false
	painted := false
	for _, op := range ops {
		switch op.Name {
		case content.OpPushGraphicsState:
			stack = append(stack, st)
		case content.OpPopGraphicsState:
			st = stack[len(stack)-1]
			stack = stack[:len(stack)-1]
		case content.OpTransform:
			st.transformed = true
		case content.OpMoveTo:
			path = append(path, []vec.Vec2{{X: num(op.Args[0]), Y: num(op.Args[1])}})
		case content.OpLineTo:
			path[len(path)-1] = append(path[len(path)-1], vec.Vec2{X: num(op.Args[0]), Y: num(op.Args[1])})
		case content.OpClosePath:
		case content.OpClipNonZero, content.OpClipEvenOdd:
			pendingClip = true
		case content.OpTextShow, content.OpTextShowArray:
			painted = true
			if !st.clipped {
				t.Error("text not clipped to the region")
			}
		default:
			pp, ok := content.PathPainting(op.Name)
			if !ok {
				continue
			}
			if st.transformed && len(path) > 0 {
				t.Fatalf("path in transformed coordinates")
			}
			if pendingClip && pathInside() {
				st.clipped = true
			}
			if pp.Fill || pp.Stroke {
				painted = true
			}
			if pp.Stroke && !st.clipped || pp.Fill && !st.clipped && !pathInside() {
				t.Errorf("%s paints outside the region", op.Name)
			}
			path = nil
			pendingClip = false
		}
	}
	if !painted {
		t.Error("nothing painted")
	}
}

func TestDrawInsideRegion(t *testing.T) {
	F := font.Must(standard.Helvetica.New())
	rotated := Quad{{X: 15, Y: 176}, {X: 84.28, Y: 216}, {X: 30, Y: 150}, {X: 99.28, Y: 190}}
	regions := [][]Quad{
		{rectQuad(10, 20, 210, 60)},
		{rectQuad(40, 20, 150, 30), rectQuad(0, 10, 150, 20), rectQuad(0, 0, 80, 10)},
		{rotated, rectQuad(0, 0, 50, 50)},
	}
	for i, quads := range regions {
		for _, fill := range []color.Color{nil, color.DeviceGray(0.5)} {
			for _, text := range []*Text{nil, {Font: F, Color: color.DeviceGray(0), String: "REDACTED", Repeat: true}} {
				b := builder.New(content.Form, nil, pdf.V1_7)
				Draw(b, &Mark{Quads: quads, Fill: fill, Text: text})
				ops, err := b.Harvest()
				if err != nil {
					t.Fatal(err)
				}
				paintsInside(t, ops.Ops, quads)
				if !strokes(ops.Ops) {
					t.Errorf("%d: no outline", i)
				}
			}
		}
	}
}

// strokes reports whether the content strokes a path.
func strokes(ops []content.Operator) bool {
	for _, op := range ops {
		if pp, ok := content.PathPainting(op.Name); ok && pp.Stroke {
			return true
		}
	}
	return false
}

func TestOverlayHasNoOutline(t *testing.T) {
	overlay := &form.Form{Res: &content.Resources{}, BBox: pdf.Rectangle{URx: 10, URy: 10}}
	b := builder.New(content.Form, nil, pdf.V1_7)
	Draw(b, &Mark{
		Quads:   []Quad{rectQuad(0, 0, 10, 10)},
		Overlay: overlay,
	})
	ops, err := b.Harvest()
	if err != nil {
		t.Fatal(err)
	}
	if strokes(ops.Ops) {
		t.Error("overlay mark has an outline")
	}
}

func TestConvexHull(t *testing.T) {
	v := func(x, y float64) vec.Vec2 { return vec.Vec2{X: x, Y: y} }

	got := ConvexHull([]vec.Vec2{v(0, 0), v(2, 1), v(2, 0), v(0, 1), v(1, 0), v(1, 0.5), v(0, 0)})
	want := []vec.Vec2{v(0, 0), v(2, 0), v(2, 1), v(0, 1)}
	if len(got) != len(want) {
		t.Fatalf("hull = %v, want %v", got, want)
	}
	// same cyclic sequence, so counterclockwise without extra vertices
	k := slices.Index(got, want[0])
	for i := range want {
		if k < 0 || got[(k+i)%len(got)] != want[i] {
			t.Fatalf("hull = %v, want %v", got, want)
		}
	}

	if h := ConvexHull([]vec.Vec2{v(0, 0), v(1, 1), v(2, 2), v(0.5, 0.5)}); len(h) != 2 {
		t.Errorf("collinear points: got %v, want a segment", h)
	}
	if h := ConvexHull([]vec.Vec2{v(3, 3), v(3, 3)}); len(h) != 1 {
		t.Errorf("coincident points: got %v, want a point", h)
	}
	if h := ConvexHull(nil); len(h) != 0 {
		t.Errorf("no points: got %v", h)
	}
}
