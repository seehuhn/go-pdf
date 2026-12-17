// Copyright 2025 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package fallback

import (
	"bytes"
	"slices"
	"strings"

	"seehuhn.de/go/geom/path"
	"seehuhn.de/go/geom/vec"
	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/annotation"
	"seehuhn.de/go/pdf/font"
	"seehuhn.de/go/pdf/graphics"
	"seehuhn.de/go/pdf/graphics/content"
	"seehuhn.de/go/pdf/graphics/form"
	"seehuhn.de/go/pdf/graphics/text"
	"seehuhn.de/go/pdf/internal/brand"
	"seehuhn.de/go/pdf/internal/daparse"
)

const (
	freeTextFontSize = 12
	freeTextPadding  = 2

	// freeTextBaseline is how far below the top of its line the baseline of
	// FreeText content sits, as a fraction of the line height.
	//
	// The fonts' ascent is no guide here: accented capitals reach above it, and
	// the fonts are not embedded, so that a substitute with taller letters may
	// be drawn.  For the built-in fonts, with their leading of 1.2, this value
	// leaves 0.936 em above the baseline and 0.264 em below it, enough for
	// every Latin glyph of Helvetica and Courier and of their bundled
	// substitutes.
	freeTextBaseline = 0.78
)

// freeTextFont returns the font a FreeText annotation's text is drawn in:
// Courier for the Typewriter intent, and the shared content font for
// everything else.
func (g *Generator) freeTextFont(a *annotation.FreeText) font.Layouter {
	if a.Intent == annotation.FreeTextIntentTypeWriter {
		return g.typewriter()
	}
	return g.ContentFont()
}

func (g *Generator) addFreeTextAppearance(a *annotation.FreeText) (*form.Form, error) {
	// extract information from the pre-set fields
	lw := annotation.EffectiveBorderWidth(a)
	bgCol := paint(a.Color)

	calloutLine := a.CalloutLine
	hasCallout := a.Intent == annotation.FreeTextIntentCallout && len(calloutLine) >= 2

	be := a.BorderEffect
	isCloudy := be != nil && be.Style == "C" && be.Intensity > 0

	// the annotation's own default appearance says what colour its text is
	// drawn in, and what size; the generator's ink stands in where it names
	// no colour, and the default size where it names none or an invalid one
	size, textCol := daparse.Parse(a.DefaultAppearance, brand.Ink)
	if size <= 0 {
		size = freeTextFontSize
	}

	inner := applyMargins(a.Rect, a.Margin)

	outer := inner

	// The border width is not used when an appearance stream is present, but
	// it is recorded in the annotation so that the appearance can be
	// regenerated after an edit.  [annotation.SetBorderWidth] writes the width
	// to the entry the annotation reads it from and clears the other of the
	// two mutually exclusive entries, BS and Border.  Because only the width
	// changes, a border style given by the document keeps its dash pattern.
	annotation.SetBorderWidth(a, lw, g.version)

	// generate the appearance stream
	b := g.begin()

	// precompute cloud outline if applicable
	var co *cloudOutline
	if isCloudy && a.Intent != annotation.FreeTextIntentTypeWriter {
		x0 := inner.LLx + lw/2
		y0 := inner.LLy + lw/2
		x1 := inner.URx - lw/2
		y1 := inner.URy - lw/2
		verts := []vec.Vec2{
			{X: x0, Y: y0},
			{X: x1, Y: y0},
			{X: x1, Y: y1},
			{X: x0, Y: y1},
		}
		co = newCloudOutline(verts, be.Intensity, lw)
	}

	// the callout line, running from the text box to the point it marks,
	// with the points it is drawn through
	var callout []vec.Vec2
	if hasCallout {
		reversed := slices.Clone(calloutLine)
		slices.Reverse(reversed)
		if co != nil {
			reversed[0] = co.trimToCloud(reversed[1], reversed[0])
		}
		callout = roundPoints(reversed)
		clBBox := openPolylineBBox(callout, path.StrokeOptions{
			Width: lw,
			Cap:   graphics.LineCapRound,
			Join:  graphics.LineJoinRound,
		}, annotation.LineEndingStyleNone, a.LineEndingStyle)
		outer.Extend(&clBBox)
	}

	// draw border and background
	if a.Intent != annotation.FreeTextIntentTypeWriter {
		// a border width of 0 asks for no border
		hasBorder := lw > 0
		if hasBorder {
			b.SetLineWidth(lw)
			b.SetStrokeColor(brand.Ink)
		}
		if co != nil {
			if bgCol != nil {
				b.SetFillColor(bgCol)
			}
			if bgCol != nil || hasBorder {
				ink := co.draw(b, lw, bgCol != nil, hasBorder).Grow(pathPrecision)
				outer.Extend(&ink)
			}
		} else if bgCol != nil || hasBorder {
			if bgCol != nil {
				b.SetFillColor(bgCol)
			}
			b.Rectangle(
				pdf.Round(inner.LLx+lw/2, 4), pdf.Round(inner.LLy+lw/2, 4),
				pdf.Round(inner.Dx()-lw, 4), pdf.Round(inner.Dy()-lw, 4))
			switch {
			case bgCol != nil && hasBorder:
				b.FillAndStroke()
			case bgCol != nil:
				b.Fill()
			default:
				b.Stroke()
			}
		}
	}

	if hasCallout {
		b.SetLineWidth(lw)
		b.SetStrokeColor(brand.Ink)
		b.SetLineCap(graphics.LineCapRound)
		b.SetLineJoin(graphics.LineJoinRound)
		drawOpenPolyline(b, callout, annotation.LineEndingStyleNone, a.LineEndingStyle, bgCol)
	}

	// render text content if present
	if !a.Contents.IsZero() {
		F := g.freeTextFont(a)

		clipLeft := pdf.Round(inner.LLx+lw+freeTextPadding, 4)
		clipBottom := pdf.Round(inner.LLy+lw+freeTextPadding, 4)
		clipWidth := pdf.Round(inner.Dx()-2*lw-2*freeTextPadding, 4)
		clipHeight := pdf.Round(inner.Dy()-2*lw-2*freeTextPadding, 4)

		leading := F.GetGeometry().Leading
		lineHeight := pdf.Round(leading*size, 2)

		b.PushGraphicsState()
		if co != nil {
			co.fillPath(b)
		} else {
			b.Rectangle(clipLeft, clipBottom, clipWidth, clipHeight)
		}
		b.ClipNonZero()
		b.EndPath()

		b.TextBegin()
		b.TextSetFont(F, size)
		b.SetFillColor(textCol)
		b.TextSetHorizontalScaling(1)
		b.TextSetRise(0)
		wrapper := text.WrapWith(g.breaker(), clipWidth, a.Contents.String())
		yPos := pdf.Round(inner.URy-lw-freeTextPadding-pdf.Round(freeTextBaseline*leading*size, 2), 4)
		lineNo := 0
		for line := range wrapper.Lines(F, size) {
			switch lineNo {
			case 0:
				b.TextFirstLine(clipLeft, yPos)
			case 1:
				b.TextSecondLine(0, -lineHeight)
			default:
				b.TextNextLine()
			}

			switch a.Align {
			case pdf.TextAlignCenter:
				line.Align(clipWidth, 0.5)
			case pdf.TextAlignRight:
				line.Align(clipWidth, 1.0)
			default:
				// no adjustment needed for left alignment
			}
			b.TextShowGlyphs(line)

			lineNo++
		}
		b.TextEnd()

		b.PopGraphicsState()
	}

	// Finalize the outer rectangle.  It is rounded outwards, so that it still
	// contains the text box: /RD records the box as insets from this
	// rectangle, and an inset may not be negative.
	outer = roundOut(outer)
	a.Rect = outer
	if inner.NearlyEqual(&outer, 0.01) {
		a.Margin = nil
	} else {
		// insets from the outer rectangle: left, bottom, right, top
		a.Margin = []float64{
			pdf.Round(inner.LLx-outer.LLx, 4),
			pdf.Round(inner.LLy-outer.LLy, 4),
			pdf.Round(outer.URx-inner.URx, 4),
			pdf.Round(outer.URy-inner.URy, 4),
		}
	}

	// set DA to match the font/size/color used in the appearance stream
	tf := content.Operator{
		Name: content.OpTextSetFont,
		Args: []pdf.Object{b.FontName(g.freeTextFont(a)), pdf.Number(size)},
	}
	da := &bytes.Buffer{}
	// FreeText annotations need PDF 1.3, so PDF 1.2 syntax always applies
	if err := tf.Format(da, 0); err != nil {
		return nil, err
	}
	a.DefaultAppearance = strings.TrimSuffix(da.String(), "\n") + " " + daColorOperator(textCol)

	return g.harvest(b, outer, a.GetCommon())
}
