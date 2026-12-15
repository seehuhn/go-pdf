// Copyright 2024 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package font

import (
	"math"

	"seehuhn.de/go/geom/rect"
	"seehuhn.de/go/pdf"
	"seehuhn.de/go/sfnt/glyph"
)

// Geometry collects the various dimensions connected to a font and to
// the individual glyphs. All dimensions are in text space units.
//
// Leading, CapHeight and XHeight are always positive.  Fonts which report
// none, such as Type 1 fonts embedded without metrics, have them measured
// from the glyphs where possible and estimated otherwise.
type Geometry struct {
	Ascent             float64 // text space units
	Descent            float64 // negative, text space units
	Leading            float64 // text space units, always positive
	CapHeight          float64 // text space units, always positive
	XHeight            float64 // text space units, always positive
	UnderlinePosition  float64 // text space units
	UnderlineThickness float64 // text space units

	// GlyphExtents holds, for each glyph, a rectangle which contains the
	// glyph's ink.  It is the zero rectangle for a blank glyph, and infinite
	// on all four sides for a Type 3 glyph whose ink has no bound of
	// reasonable size; see [Geometry.IsUnbounded].  Strokes of zero width in
	// a Type 3 glyph are included as lines of no width; see ZeroWidthReach.
	GlyphExtents []rect.Rect // indexed by GID, text space units

	// ZeroWidthReach is only used for Type 3 fonts, and is zero for all other
	// fonts.  It gives how far strokes of zero width, which are as thin as the
	// output device can paint them, can reach beyond the GlyphExtents.  The
	// value is a multiple of the width and height of the pen the device uses
	// for such strokes, and is the largest one of all glyphs.  Glyphs which
	// are confined to the box of their d1 operator and glyphs with infinite
	// extent do not count.  The value is zero if no other glyph paints such a
	// stroke, and positive infinity if the reach has no bound.
	ZeroWidthReach float64

	Widths []float64 // indexed by GID, text space units
}

// GetGeometry returns the geometry of a font.
func (g *Geometry) GetGeometry() *Geometry {
	return g
}

// BoundingBox returns the bounding box of a glyph sequence,
// assuming that it is typeset at point (0, 0) using the given font size.
// The box is infinite on all four sides if the extent of one of the glyphs
// is.
func (g *Geometry) BoundingBox(fontSize float64, gg *GlyphSeq) *pdf.Rectangle {
	res := &pdf.Rectangle{}
	if len(gg.Seq) == 0 {
		return res
	}

	xPos := gg.Skip
	for _, glyph := range gg.Seq {
		if g.IsUnbounded(glyph.GID) {
			return &pdf.Rectangle{
				LLx: math.Inf(-1), LLy: math.Inf(-1),
				URx: math.Inf(+1), URy: math.Inf(+1),
			}
		}
		if bbox := g.GlyphExtents[glyph.GID]; !bbox.IsZero() {
			res.Extend(&pdf.Rectangle{
				LLx: bbox.LLx*fontSize + xPos,
				LLy: bbox.LLy*fontSize + glyph.Rise,
				URx: bbox.URx*fontSize + xPos,
				URy: bbox.URy*fontSize + glyph.Rise,
			})
		}
		xPos += glyph.Advance
	}
	return res
}

// IsFixedPitch returns true if all glyphs in the font have the same width.
func (g *Geometry) IsFixedPitch() bool {
	ww := g.Widths
	if len(ww) == 0 {
		return false
	}

	var width float64
	for _, w := range ww {
		if w == 0 {
			continue
		}
		if width == 0 {
			width = w
		} else if width != w {
			return false
		}
	}

	return true
}

// IsBlank reports whether the glyph is blank.
func (g *Geometry) IsBlank(gid glyph.ID) bool {
	return g.GlyphExtents[gid].IsZero()
}

// IsUnbounded reports whether the ink of the glyph has no bound of
// reasonable size.  This happens for Type 3 glyphs, for example where a
// glyph strokes a path without setting the line width, so that the width is
// that of the text which shows the glyph.
func (g *Geometry) IsUnbounded(gid glyph.ID) bool {
	return math.IsInf(g.GlyphExtents[gid].LLx, -1)
}
