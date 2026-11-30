// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package redactmark

import (
	"cmp"
	"math"
	"slices"

	"seehuhn.de/go/geom/vec"
	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/graphics"
	"seehuhn.de/go/pdf/graphics/content/builder"
	"seehuhn.de/go/pdf/internal/brand"
)

// outlineWidth is the width of the outline drawn inside the edge of a
// region.
const outlineWidth = 1

// lineTol is the distance in page units below which an edge counts as lying
// on the line of another edge.  It is the precision which pdf.Round(…, 2)
// gives.
const lineTol = 0.01

// maxOutlineWork limits the work spent on finding the outline of one region.
// A region which needs more is outlined quadrilateral by quadrilateral.
const maxOutlineWork = 1_000_000

// segment is a line segment from its first to its second point.
type segment [2]vec.Vec2

// ConvexHull returns the convex hull of pts, in counterclockwise order and
// without collinear or duplicate vertices.  The hull of collinear points is
// a segment, and the hull of coincident points is a point.
func ConvexHull(pts []vec.Vec2) []vec.Vec2 {
	p := slices.Clone(pts)
	slices.SortFunc(p, func(a, b vec.Vec2) int {
		return cmp.Or(cmp.Compare(a.X, b.X), cmp.Compare(a.Y, b.Y))
	})
	p = slices.Compact(p)
	if len(p) < 3 {
		return p
	}

	// Andrew's monotone chain
	cross := func(a, b, c vec.Vec2) float64 { return b.Sub(a).Cross(c.Sub(a)) }
	h := make([]vec.Vec2, 0, 2*len(p))
	for _, v := range p {
		for len(h) >= 2 && cross(h[len(h)-2], h[len(h)-1], v) <= 0 {
			h = h[:len(h)-1]
		}
		h = append(h, v)
	}
	lower := len(h) + 1
	for i := len(p) - 2; i >= 0; i-- {
		v := p[i]
		for len(h) >= lower && cross(h[len(h)-2], h[len(h)-1], v) <= 0 {
			h = h[:len(h)-1]
		}
		h = append(h, v)
	}
	h = h[:len(h)-1]
	if len(h) == 2 && h[0] == h[1] {
		h = h[:1]
	}
	return h
}

// hull returns the convex hull of the corners of q, rounded as for the
// content stream, as [ConvexHull] gives it.  It returns nil if the hull has
// no area.
func hull(q Quad) []vec.Vec2 {
	var p [4]vec.Vec2
	for i, v := range q {
		p[i] = vec.Vec2{X: pdf.Round(v.X, 2), Y: pdf.Round(v.Y, 2)}
	}
	h := ConvexHull(p[:])
	if len(h) < 3 {
		return nil
	}
	return h
}

// regionHulls returns the hulls of those quadrilaterals which have area.
func regionHulls(quads []Quad) [][]vec.Vec2 {
	var res [][]vec.Vec2
	for _, q := range quads {
		if h := hull(q); h != nil {
			res = append(res, h)
		}
	}
	return res
}

// regionPath adds the hulls to the current path of b.  Since all hulls run
// counterclockwise, the nonzero winding rule covers their union.
func regionPath(b *builder.Builder, hulls [][]vec.Vec2) {
	for _, h := range hulls {
		b.MoveTo(h[0].X, h[0].Y)
		for _, v := range h[1:] {
			b.LineTo(v.X, v.Y)
		}
		b.ClosePath()
	}
}

// FillRegion fills the region covered by the quadrilaterals, the union of
// their convex hulls, with the fill colour and in the graphics state of b.
// Where quadrilaterals overlap, the region is painted once.
func FillRegion(b *builder.Builder, quads []Quad) {
	hulls := regionHulls(quads)
	if len(hulls) == 0 {
		return
	}
	regionPath(b, hulls)
	b.Fill()
}

// DrawOutline draws the outline of the region covered by the quadrilaterals:
// a line in the ink colour, 1 unit wide, which lies inside the region and
// follows the boundary of the union of the convex hulls of the
// quadrilaterals.  Where quadrilaterals meet or overlap, no line is drawn
// between them.  The graphics state of b is left as it was.
func DrawOutline(b *builder.Builder, quads []Quad) {
	_ = drawOutline(b, regionHulls(quads), func(int64) error { return nil })
}

// drawOutline implements [DrawOutline] for the hulls of a region.  The work
// done is charged as for [DrawCharged].
func drawOutline(b *builder.Builder, hulls [][]vec.Vec2, charge func(n int64) error) error {
	if len(hulls) == 0 {
		return nil
	}
	segs, work := unionBoundary(hulls, maxOutlineWork)
	if err := charge(int64(work + len(segs))); err != nil {
		return err
	}

	b.PushGraphicsState()
	regionPath(b, hulls)
	b.ClipNonZero()
	b.EndPath()

	// Half of the stroke lies outside the region and is clipped away.  The
	// round joins and caps make the inner half exact at convex corners and
	// close the line where segments meet at an angle.
	b.SetStrokeColor(brand.Ink)
	b.SetLineWidth(2 * outlineWidth)
	b.SetLineCap(graphics.LineCapRound)
	b.SetLineJoin(graphics.LineJoinRound)
	var end vec.Vec2
	for i, s := range segs {
		if i == 0 || s[0] != end {
			b.MoveTo(pdf.Round(s[0].X, 2), pdf.Round(s[0].Y, 2))
		}
		b.LineTo(pdf.Round(s[1].X, 2), pdf.Round(s[1].Y, 2))
		end = s[1]
	}
	if len(segs) > 0 {
		b.Stroke()
	}
	b.PopGraphicsState()
	return nil
}

// unionBoundary returns the boundary of the union of the convex polygons
// hulls, whose vertices run counterclockwise, as segments which keep the
// union on their left.  Each edge of each polygon is clipped against every
// other polygon its bounding box meets, and the parts inside are dropped.
//
// An edge which lies within lineTol of an edge of another polygon is not
// covered by that edge's half-plane if the two run in the same direction,
// with the interiors on the same side, and it is covered if they run in
// opposite directions.  So polygons which share an edge leave no line
// between them, and an edge which two polygons share on the same side is
// kept once, for the polygon which comes first in hulls.
//
// The returned work counts the pairs of polygons examined.  If it would
// exceed limit, unionBoundary gives up and returns the edges of all
// polygons unclipped.
func unionBoundary(hulls [][]vec.Vec2, limit int) ([]segment, int) {
	n := len(hulls)
	work := n

	type box struct{ lo, hi vec.Vec2 }
	boxes := make([]box, n)
	var sum vec.Vec2
	all := box{lo: vec.Vec2{X: math.Inf(1), Y: math.Inf(1)}, hi: vec.Vec2{X: math.Inf(-1), Y: math.Inf(-1)}}
	for i, h := range hulls {
		bb := box{lo: h[0], hi: h[0]}
		for _, v := range h[1:] {
			bb.lo = vec.Vec2{X: min(bb.lo.X, v.X), Y: min(bb.lo.Y, v.Y)}
			bb.hi = vec.Vec2{X: max(bb.hi.X, v.X), Y: max(bb.hi.Y, v.Y)}
		}
		boxes[i] = bb
		sum = sum.Add(bb.hi.Sub(bb.lo))
		all.lo = vec.Vec2{X: min(all.lo.X, bb.lo.X), Y: min(all.lo.Y, bb.lo.Y)}
		all.hi = vec.Vec2{X: max(all.hi.X, bb.hi.X), Y: max(all.hi.Y, bb.hi.Y)}
	}

	// Sweep along the axis on which the boxes overlap least: the lines of a
	// text redaction are stacked across the direction of the text.
	span := all.hi.Sub(all.lo)
	alongY := sum.Y*span.X < sum.X*span.Y
	lo := func(i int) float64 { return boxes[i].lo.X }
	hi := func(i int) float64 { return boxes[i].hi.X }
	meets := func(i, j int) bool {
		return boxes[i].lo.Y <= boxes[j].hi.Y+lineTol && boxes[j].lo.Y <= boxes[i].hi.Y+lineTol
	}
	if alongY {
		lo = func(i int) float64 { return boxes[i].lo.Y }
		hi = func(i int) float64 { return boxes[i].hi.Y }
		meets = func(i, j int) bool {
			return boxes[i].lo.X <= boxes[j].hi.X+lineTol && boxes[j].lo.X <= boxes[i].hi.X+lineTol
		}
	}
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(i, j int) int { return cmp.Compare(lo(i), lo(j)) })

	nb := make([][]int, n)
	for k, i := range order {
		for _, j := range order[k+1:] {
			if lo(j) > hi(i)+lineTol {
				break
			}
			work++
			if work > limit {
				return allEdges(hulls), work
			}
			if meets(i, j) {
				nb[i] = append(nb[i], j)
				nb[j] = append(nb[j], i)
			}
		}
	}

	var segs []segment
	var cover [][2]float64
	for i, h := range hulls {
		for k := range h {
			a, b := h[k], h[(k+1)%len(h)]
			cover = cover[:0]
			for _, j := range nb[i] {
				if t0, t1, ok := covered(a, b, i, hulls[j], j); ok {
					cover = append(cover, [2]float64{t0, t1})
				}
			}
			slices.SortFunc(cover, func(x, y [2]float64) int { return cmp.Compare(x[0], y[0]) })

			// the parts of the edge outside the covered intervals, ignoring
			// gaps shorter than lineTol
			d := b.Sub(a)
			minGap := lineTol / d.Length()
			cur := 0.0
			for _, c := range cover {
				if c[0]-cur > minGap {
					segs = append(segs, segment{a.Add(d.Mul(cur)), a.Add(d.Mul(c[0]))})
				}
				cur = max(cur, c[1])
			}
			if 1-cur > minGap {
				segs = append(segs, segment{a.Add(d.Mul(cur)), b})
			}
		}
	}
	return segs, work
}

// covered returns the interval of parameters t, with 0 <= t0 < t1 <= 1,
// for which a + t(b-a) lies in the polygon h, with the rules for shared
// edges described at [unionBoundary].  The edge belongs to polygon i and h
// is polygon j.  If no interval of positive length is covered, ok is false.
func covered(a, b vec.Vec2, i int, h []vec.Vec2, j int) (t0, t1 float64, ok bool) {
	dir := b.Sub(a)
	t0, t1 = 0, 1
	for k := range h {
		c := h[k]
		e := h[(k+1)%len(h)].Sub(c)
		l := e.Length()

		// signed distances from the line of the edge, positive inside
		da := e.Cross(a.Sub(c)) / l
		db := e.Cross(b.Sub(c)) / l
		if math.Abs(da) <= lineTol && math.Abs(db) <= lineTol {
			if dir.Dot(e) > 0 && j > i {
				return 0, 0, false
			}
			continue
		}
		switch {
		case da < 0 && db < 0:
			return 0, 0, false
		case da >= 0 && db >= 0:
			continue
		case da < 0:
			t0 = max(t0, da/(da-db))
		default:
			t1 = min(t1, da/(da-db))
		}
	}
	return t0, t1, t0 < t1
}

// allEdges returns the edges of all polygons.
func allEdges(hulls [][]vec.Vec2) []segment {
	var segs []segment
	for _, h := range hulls {
		for k := range h {
			segs = append(segs, segment{h[k], h[(k+1)%len(h)]})
		}
	}
	return segs
}
