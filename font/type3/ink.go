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

// GlyphPaintBounds returns bounds in glyph space for what the glyph procedure
// proc paints, whatever the graphics state the glyph inherits when it is shown.
//
// The rectangle box is the bounding box of the d1 operator.  It is zero if the
// glyph has no such box, or if the box has no interior.
//
// The rectangle r contains all ink, including any outside box.  Strokes with a
// line width of zero are bounded as lines of no width.  The result thin gives
// how far their ink reaches beyond r, as described for [ink.Bounds].
//
// The resources res are those of the glyph; nil stands for resources
// inherited from the page.
//
// If painted is false, the glyph has no ink, and r and thin are zero.  This is
// the case for a nil or empty procedure.  The rectangle r is infinite on all
// four sides, and thin is zero, where the ink has no bound and for a procedure
// which cannot be analysed.
func GlyphPaintBounds(proc content.Stream, res *content.Resources) (box, r rect.Rect, thin float64, painted bool) {
	a, err := analyseGlyph(proc, res, false)
	if err != nil {
		return rect.Rect{}, infiniteRect, 0, true
	}
	if a.metrics.HasBBox() {
		box = a.metrics.BBox
	}
	return box, a.ink, a.thin, a.painted
}
