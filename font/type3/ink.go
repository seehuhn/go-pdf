// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package type3

import (
	"math"

	"seehuhn.de/go/geom/rect"

	"seehuhn.de/go/pdf/graphics/content"
)

// infiniteRect is the extent of ink which has no bound.
var infiniteRect = rect.Rect{
	LLx: math.Inf(-1), LLy: math.Inf(-1),
	URx: math.Inf(+1), URy: math.Inf(+1),
}

// isInfinite reports whether r is [infiniteRect].
func isInfinite(r rect.Rect) bool {
	return math.IsInf(r.LLx, -1)
}

// GlyphInkBounds returns a rectangle in glyph space which contains all ink
// the glyph procedure proc paints.
//
// For a d1 glyph whose bounding box has an interior, the result is this box.
// Otherwise it is derived from the painting operators, and it holds for every
// graphics state which the glyph can inherit when it is shown.  The resources
// res are those of the glyph; nil stands for resources inherited from the
// page.
//
// The result is infinite on all four sides where the ink has no bound, and
// for a procedure which cannot be analysed.  It is the zero rectangle for a
// nil or empty procedure and for a glyph which paints nothing.
func GlyphInkBounds(proc content.Stream, res *content.Resources) rect.Rect {
	g := &Glyph{Content: proc}
	_, bbox, err := g.extract(res, true)
	if err != nil {
		return infiniteRect
	}
	return bbox
}

// GlyphPaintBounds returns a rectangle in glyph space which contains the
// bounding box of the d1 operator, if the glyph has one, and all ink the
// glyph procedure proc paints.  Unlike [GlyphInkBounds], it does not rely on
// the box to confine the ink.  A d1 box without interior, such as the
// all-zero box, is ignored.
//
// The resources res are those of the glyph; nil stands for resources
// inherited from the page.  The result is infinite on all four sides where
// the ink has no bound, and for a procedure which cannot be analysed.  It is
// the zero rectangle for a nil or empty procedure and for a glyph without
// box and without ink.
func GlyphPaintBounds(proc content.Stream, res *content.Resources) rect.Rect {
	a, err := analyseGlyph(proc, res, false)
	if err != nil {
		return infiniteRect
	}
	if a.empty {
		return rect.Rect{}
	}
	hasBox := a.metrics.HasBBox()
	switch {
	case !hasBox && !a.painted:
		return rect.Rect{}
	case !hasBox:
		return a.ink
	case !a.metrics.BBox.IsFinite() || isInfinite(a.ink):
		return infiniteRect
	case !a.painted:
		return a.metrics.BBox
	}
	r := a.metrics.BBox
	r.Extend(a.ink)
	return r
}
