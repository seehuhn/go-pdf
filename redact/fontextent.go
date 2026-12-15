// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package redact

import (
	"math"

	georect "seehuhn.de/go/geom/rect"
	"seehuhn.de/go/geom/vec"

	"seehuhn.de/go/postscript/cid"

	"seehuhn.de/go/pdf/font"
	"seehuhn.de/go/pdf/font/dict"
	"seehuhn.de/go/pdf/font/standard"
	"seehuhn.de/go/pdf/internal/stdmtx"
)

// fontDescriptor returns the font descriptor of f, which may be nil, and the
// PostScript name of the font.
func fontDescriptor(f font.Instance) (desc *font.Descriptor, psName string) {
	switch d := fontDict(f).(type) {
	case *dict.Type1:
		return d.Descriptor, d.PostScriptName
	case *dict.TrueType:
		return d.Descriptor, d.PostScriptName
	case *dict.CIDFontType0:
		return d.Descriptor, d.PostScriptName
	case *dict.CIDFontType2:
		return d.Descriptor, d.PostScriptName
	}
	return nil, ""
}

// fontExtent returns the vertical extent of the glyphs of f, as the descent
// (never positive) and the ascent (positive) of the glyph boxes, in text
// space units where 1 is the font size.  The values come from the font
// descriptor, from the y-range of its font bounding box, and from the
// metrics of the standard 14 fonts, in this order.  A positive descent is
// taken to be a sign error.  A source is skipped if its values are not
// finite or if its ascent is not positive.  If no source is usable, the
// descent and the ascent are zero and the result is false.
func fontExtent(f font.Instance) (descent, ascent float64, ok bool) {
	desc, psName := fontDescriptor(f)
	if desc != nil {
		if d, a, ok := usableExtent(-math.Abs(desc.Descent), desc.Ascent); ok {
			return d, a, true
		}
		if d, a, ok := usableExtent(desc.FontBBox.LLy, desc.FontBBox.URy); ok {
			return d, a, true
		}
	}
	if m, ok := stdmtx.Metrics[psName]; ok {
		if d, a, ok := usableExtent(-math.Abs(m.Descent), m.Ascent); ok {
			return d, a, true
		}
		if d, a, ok := usableExtent(m.FontBBox.LLy, m.FontBBox.URy); ok {
			return d, a, true
		}
	}
	return 0, 0, false
}

// usableExtent converts a descent and an ascent from glyph space units
// (1000 per em) to em, extends the range down to the baseline, and checks
// that the result is usable.
func usableExtent(descent, ascent float64) (d, a float64, ok bool) {
	d, a = min(descent/1000, 0), ascent/1000
	if !isFinite(d) || !isFinite(a) || a <= 0 {
		return 0, 0, false
	}
	return d, a, true
}

// infiniteRect is the extent of ink which has no bound.
var infiniteRect = georect.Rect{
	LLx: math.Inf(-1), LLy: math.Inf(-1),
	URx: math.Inf(+1), URy: math.Inf(+1),
}

// fontBBox returns the font bounding box of f in text space units, from the
// font descriptor or, failing that, from the metrics of the standard 14
// fonts.  The result is false if there is no usable box.
func fontBBox(f font.Instance) (georect.Rect, bool) {
	desc, psName := fontDescriptor(f)
	if desc != nil {
		if b, ok := usableBBox(desc.FontBBox); ok {
			return b, true
		}
	}
	if m, ok := stdmtx.Metrics[psName]; ok {
		return usableBBox(m.FontBBox)
	}
	return georect.Rect{}, false
}

// usableBBox converts a bounding box from glyph space units (1000 per em)
// to em, extends its y-range to contain the baseline, and checks that the
// result is usable.
func usableBBox(b georect.Rect) (georect.Rect, bool) {
	b.Scale(1.0 / 1000)
	b.LLy, b.URy = min(b.LLy, 0), max(b.URy, 0)
	ok := b.IsFinite() && b.URx > b.LLx && b.URy > b.LLy
	return b, ok
}

// glyphBoxes computes the boxes of the glyphs of a single font.
type glyphBoxes struct {
	vertical bool

	// type3 is set for a Type 3 font, whose glyph procedures paint the same
	// ink in every text rendering mode which shows glyphs
	type3 bool

	// descent and ascent give the vertical extent of the advance box, in
	// text space units
	descent, ascent float64

	// xRange, if set, widens the box of every glyph horizontally.  It is
	// used where the font gives no bounds for individual glyphs.
	xRange *[2]float64

	// substituted is set for a font whose glyphs a viewer draws with a
	// substitute font, see [substLo]
	substituted bool

	// ink gives the ink bounds of individual glyphs, or is nil
	ink inkFunc

	// inks caches ink by CID
	inks map[cid.CID]glyphInk
}

// A font which is neither embedded nor one of the standard 14 fonts is drawn
// with a substitute font, whose glyphs cannot be known.  The box of such a
// glyph covers the range from substLo to substHi em around the horizontal
// glyph origin, horizontally and vertically.  The glyphs of text fonts lie
// well inside this range: the font bounding boxes of the standard 14 fonts,
// for example, lie within [-0.2, 1.2] em horizontally and [-0.3, 1.1] em
// vertically.  A viewer may scale the substitute glyphs horizontally to the
// width of the glyph, so for glyphs wider than 1 em the horizontal range is
// scaled by the width.  For a negative width, the range also covers its
// mirror image, in case a viewer mirrors the glyph.  In vertical writing
// mode, the substitute glyph is placed by the position vector of the font
// dictionary like any other glyph, so the range is relative to the horizontal
// origin there as well.
const (
	substLo = -0.5
	substHi = 1.5
)

// A glyphBoxCache holds the glyph boxes of the fonts of one document, so that
// the font program of a font is parsed once however many pages use it.  The
// key is the font instance, which the extractor of the document shares
// between all uses of one font dictionary.
type glyphBoxCache map[font.Instance]*glyphBoxes

// get returns the glyph boxes of f, creating them on first use.
func (c glyphBoxCache) get(f font.Instance) *glyphBoxes {
	gb, ok := c[f]
	if !ok {
		gb = newGlyphBoxes(f)
		c[f] = gb
	}
	return gb
}

// FontExtent returns the vertical extent of the advance box of the glyphs of
// f, the box which [Write] tests against the redaction regions together with
// the ink of each glyph.  The result is given in text space units, where 1 is
// the font size, relative to the baseline; descent is never positive and
// ascent never negative.  Ink can extend beyond this range.
//
// The extent runs from the descent to the ascent of the font, or lies on the
// baseline if the font gives no usable ascent.  A Type 3 font has no ascent
// and descent, so both values are zero.  For a font which is neither embedded
// nor one of the standard 14 fonts, a viewer draws substitute glyphs, and the
// extent also covers the range of such glyphs and the font bounding box.
func FontExtent(f font.Instance) (descent, ascent float64) {
	info := f.FontInfo()
	return advanceExtent(f, info, isSubstituted(info))
}

// advanceExtent returns the vertical extent of the advance box of the glyphs
// of f, see [FontExtent].  The argument info is the result of the FontInfo
// method of f, and substituted tells whether a viewer draws the glyphs with
// a substitute font.
func advanceExtent(f font.Instance, info any, substituted bool) (descent, ascent float64) {
	if _, isType3 := info.(*dict.FontInfoType3); isType3 {
		return 0, 0
	}
	descent, ascent, _ = fontExtent(f)
	if substituted {
		descent, ascent = min(descent, substLo), max(ascent, substHi)
		if b, ok := fontBBox(f); ok {
			descent, ascent = min(descent, b.LLy), max(ascent, b.URy)
		}
	}
	return descent, ascent
}

// isSubstituted reports whether a viewer draws the glyphs of a font with a
// substitute font: the font is neither embedded nor one of the standard 14
// fonts.  The argument is the result of the FontInfo method of the font.
func isSubstituted(info any) bool {
	switch fi := info.(type) {
	case *dict.FontInfoSimple:
		if fi.FontFile != nil {
			return false
		}
		_, ok := standard.ByName(fi.PostScriptName)
		return !ok
	case *dict.FontInfoCID:
		return fi.FontFile == nil
	case *dict.FontInfoGlyfEmbedded:
		return fi.FontFile == nil
	case *dict.FontInfoType3:
		return false
	}
	return true
}

// newGlyphBoxes returns the glyph boxes of f.
//
// The box of a glyph is the union of the advance box and the ink bounds of
// the glyph.  The advance box extends over the advance of the glyph and
// vertically over the range given by [FontExtent].  Where the font program
// does not give ink bounds for individual glyphs, since the font is
// substituted, the box also covers the range of substitute glyphs and the
// horizontal range of the font bounding box.  A font whose embedded program
// cannot be analysed has no bound.
func newGlyphBoxes(f font.Instance) *glyphBoxes {
	info := f.FontInfo()
	g := &glyphBoxes{
		vertical: f.WritingMode() == font.Vertical,
		ink:      newInkFunc(info),
		inks:     map[cid.CID]glyphInk{},
	}
	_, g.type3 = info.(*dict.FontInfoType3)
	g.substituted = isSubstituted(info)
	g.descent, g.ascent = advanceExtent(f, info, g.substituted)
	if g.substituted {
		if b, ok := fontBBox(f); ok {
			g.xRange = &[2]float64{b.LLx, b.URx}
		}
	}
	return g
}

// A glyphPoints gives the box of a glyph, in the text space of the glyph and
// relative to its horizontal origin.  The box is the convex hull of the points
// in fixed and of the ink, which strokes can widen.
type glyphPoints struct {
	// fixed holds the corners of the advance box, and of the bounding box a
	// Type 3 glyph declares
	fixed []vec.Vec2

	// ink holds the corners of rectangles which contain the ink.  It is empty
	// for a blank glyph, and equals fixed where the font gives no ink bounds
	// for individual glyphs.
	ink []vec.Vec2

	// zeroWidth is as for [glyphInk]
	zeroWidth bool
}

// points returns the box of the glyph for a code.  The result bounded is false
// if the box has no bound.  The analysis of a glyph is charged to the work
// budget with charge, once per glyph.
//
// Where the CMap of a CID-keyed font gives a notdef CID for the code, the
// box also covers the ink of that glyph, which a viewer shows if the font
// lacks the glyph of the CID.
func (g *glyphBoxes) points(code *font.Code, charge func(int64) error) (p glyphPoints, bounded bool, err error) {
	x0, x1 := min(0, code.Width), max(0, code.Width)
	if g.xRange != nil {
		x0, x1 = min(x0, g.xRange[0]), max(x1, g.xRange[1])
	}
	if g.substituted {
		s := max(1, math.Abs(code.Width))
		x0, x1 = min(x0, substLo*s), max(x1, substHi*s)
		if code.Width < 0 {
			x0 = min(x0, -substHi*s)
		}
	}
	p.fixed = []vec.Vec2{{X: x0, Y: g.descent}, {X: x1, Y: g.descent}, {X: x1, Y: g.ascent}, {X: x0, Y: g.ascent}}
	if g.vertical {
		// the box together with the displacement of the glyph
		p.fixed = append(p.fixed,
			vec.Vec2{X: code.VerticalOriginX, Y: code.VerticalOriginY},
			vec.Vec2{X: code.VerticalOriginX, Y: code.VerticalOriginY + code.VerticalAdvance})
	}

	if g.ink == nil {
		p.ink = p.fixed
		return p, true, nil
	}
	for _, c := range inkCIDs(code) {
		ink, err := g.inkOf(c, charge)
		if err != nil {
			return glyphPoints{}, false, err
		}
		if !ink.IsFinite() {
			return glyphPoints{}, false, nil
		}
		if !ink.IsZero() {
			p.zeroWidth = p.zeroWidth || ink.zeroWidth
			p.ink = appendCorners(p.ink, ink.Rect)
		}
		if !ink.box.IsZero() {
			p.fixed = appendCorners(p.fixed, ink.box)
		}
	}
	return p, true, nil
}

// appendCorners appends the corners of r to pts.
func appendCorners(pts []vec.Vec2, r georect.Rect) []vec.Vec2 {
	return append(pts,
		vec.Vec2{X: r.LLx, Y: r.LLy}, vec.Vec2{X: r.URx, Y: r.LLy},
		vec.Vec2{X: r.URx, Y: r.URy}, vec.Vec2{X: r.LLx, Y: r.URy})
}

// inkCIDs returns the CIDs whose glyphs a viewer can show for a code.
func inkCIDs(code *font.Code) []cid.CID {
	if code.Notdef != 0 && code.Notdef != code.CID {
		return []cid.CID{code.CID, code.Notdef}
	}
	return []cid.CID{code.CID}
}

// hasOutline reports whether the glyph for a code adds to the clipping path
// in the clipping text rendering modes.  This is not the case for blank glyphs
// and for the glyphs of a Type 3 font.  Where the font gives no ink bounds for
// individual glyphs, every glyph is taken to have an outline.  The argument
// charge is as for [glyphBoxes.points].
func (g *glyphBoxes) hasOutline(code *font.Code, charge func(int64) error) (bool, error) {
	if g.type3 {
		return false, nil
	}
	if g.ink == nil {
		return true, nil
	}
	for _, c := range inkCIDs(code) {
		ink, err := g.inkOf(c, charge)
		if err != nil {
			return false, err
		}
		if !ink.IsZero() {
			return true, nil
		}
	}
	return false, nil
}

// inkOf returns the ink bounds of the glyph for the CID c, analysing the
// glyph on first use.
func (g *glyphBoxes) inkOf(c cid.CID, charge func(int64) error) (glyphInk, error) {
	if ink, ok := g.inks[c]; ok {
		return ink, nil
	}
	ink, err := g.ink(c, charge)
	if err != nil {
		return glyphInk{}, err
	}
	g.inks[c] = ink
	return ink, nil
}
