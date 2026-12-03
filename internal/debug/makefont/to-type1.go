// Copyright 2024 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package makefont

import (
	"math"

	"seehuhn.de/go/geom/path"
	"seehuhn.de/go/postscript/afm"
	"seehuhn.de/go/postscript/psenc"
	"seehuhn.de/go/postscript/type1"

	"seehuhn.de/go/sfnt"
	"seehuhn.de/go/sfnt/glyf"
	"seehuhn.de/go/sfnt/glyph"
)

// toType1 constructs a Type1 font from an sfnt.
func toType1(info *sfnt.Font) (*type1.Font, error) {
	// TODO(voss): base this on ToCFF()

	info = clone(info)
	info.EnsureGlyphNames()

	newOutlines := make(map[string]*type1.Glyph)

	// convert glypf outlines to type1 outlines
	origOutlines := info.Outlines.(*glyf.Outlines)
	for i, origGlyph := range origOutlines.Glyphs {
		gid := glyph.ID(i)
		name := info.GlyphName(gid)
		newGlyph := &type1.Glyph{
			WidthX: info.GlyphWidth(gid),
		}

		if origGlyph != nil {
			glyphPath := origOutlines.Path(gid)
			cubicPath := glyphPath.ToCubic()
			for cmd, pts := range cubicPath {
				switch cmd {
				case path.CmdMoveTo:
					newGlyph.MoveTo(pts[0].X, pts[0].Y)
				case path.CmdLineTo:
					newGlyph.LineTo(pts[0].X, pts[0].Y)
				case path.CmdCubeTo:
					newGlyph.CurveTo(pts[0].X, pts[0].Y, pts[1].X, pts[1].Y, pts[2].X, pts[2].Y)
				case path.CmdClose:
					newGlyph.ClosePath()
				}
			}
		}

		newOutlines[name] = newGlyph
	}

	encoding := make([]string, 256)
	for i := range 256 {
		name := psenc.StandardEncoding[i]
		if _, ok := newOutlines[name]; ok {
			encoding[i] = name
		} else {
			encoding[i] = ".notdef"
		}
	}

	cmap, err := info.CMapTable.GetBest()
	if err != nil {
		panic("unreachable")
	}

	var topMin, topMax float64
	var bottomMin, bottomMax float64
	for c := 'A'; c <= 'Z'; c++ {
		gid := cmap.Lookup(c)

		ext := info.GlyphBBox(gid)
		top := ext.URy
		if c == 'A' || top < topMin {
			topMin = top
		}
		if c == 'A' || top > topMax {
			topMax = top
		}

		if c == 'Q' {
			continue
		}
		bottom := ext.LLy
		if c == 'A' || bottom < bottomMin {
			bottomMin = bottom
		}
		if c == 'A' || bottom > bottomMax {
			bottomMax = bottom
		}
	}

	Private := &type1.PrivateDict{
		BlueValues: []float64{
			math.Round(bottomMin),
			math.Round(bottomMax),
			math.Round(topMin),
			math.Round(topMax),
		},
	}

	res := &type1.Font{
		FontInfo: info.GetFontInfo(),
		Outlines: &type1.Outlines{
			Glyphs:   newOutlines,
			Private:  Private,
			Encoding: encoding,
		},
		CreationDate: info.CreationTime,
	}

	return res, nil
}

func toAFM(info *sfnt.Font) (*afm.Metrics, error) {
	info = clone(info)
	info.EnsureGlyphNames()

	q := 1000 / float64(info.UnitsPerEm)

	n := info.NumGlyphs()
	newGlyphs := make(map[string]*afm.GlyphInfo, n)
	for i := range n {
		gid := glyph.ID(i)
		name := info.GlyphName(gid)
		newGlyphs[name] = &afm.GlyphInfo{
			WidthX: info.GlyphWidthPDF(gid),
			BBox:   info.Outlines.GlyphBBoxPDF(info.FontMatrix, gid),
			// TODO(voss): ligatures
		}
	}

	encoding := make([]string, 256)
	for i := range 256 {
		name := psenc.StandardEncoding[i]
		if _, ok := newGlyphs[name]; ok {
			encoding[i] = name
		} else {
			encoding[i] = ".notdef"
		}
	}

	res := &afm.Metrics{
		Glyphs:             newGlyphs,
		Encoding:           encoding,
		FontName:           info.FontName,
		FullName:           info.FullName,
		CapHeight:          info.CapHeightOrMeasured().AsFloat(q),
		XHeight:            info.XHeightOrMeasured().AsFloat(q),
		Ascent:             info.Ascent.AsFloat(q),
		Descent:            info.Descent.AsFloat(q),
		UnderlinePosition:  float64(info.UnderlinePosition) * q,
		UnderlineThickness: float64(info.UnderlineThickness) * q,
		ItalicAngle:        info.ItalicAngle,
		IsFixedPitch:       info.IsFixedPitch(),
		// TODO(voss): kerning
	}

	return res, nil
}
