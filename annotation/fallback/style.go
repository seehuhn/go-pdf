// Copyright 2025 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package fallback

import (
	"errors"
	"maps"

	"seehuhn.de/go/geom/matrix"
	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/annotation"
	"seehuhn.de/go/pdf/annotation/appearance"
	"seehuhn.de/go/pdf/annotation/colorenc"
	"seehuhn.de/go/pdf/font"
	"seehuhn.de/go/pdf/font/extended"
	"seehuhn.de/go/pdf/font/standard"
	"seehuhn.de/go/pdf/graphics"
	"seehuhn.de/go/pdf/graphics/color"
	"seehuhn.de/go/pdf/graphics/content"
	"seehuhn.de/go/pdf/graphics/content/builder"
	"seehuhn.de/go/pdf/graphics/extgstate"
	"seehuhn.de/go/pdf/graphics/form"
	"seehuhn.de/go/pdf/graphics/group"
	"seehuhn.de/go/pdf/graphics/text"
)

// The following fields are ignored when an annotation has an appearance
// stream.
//  - C: `Common.Color`
//  - Border: `Common.Border`
//  - IC: fill color for Circle, Line, Polygon, Polyline, Square
//  - BS: border style for Circle, FreeText, Ink, Line, Link, Polygon, Polyline, Square, Widget
//  - BE: border effects for Circle, FreeText, Polygon, Square
//  - H: horizontal shift for Watermark
//  - DA: default appearance for FreeText
//  - Q: alignment for FreeText
//  - DS: default style for FreeText
//  - LE: line ending style for FreeText, Line, Polyline
//  - LL: "leader lines" for Line
//  - LLE: "leader line extension" for Line
//  - MK: "appearance characteristics dictionary" for Widget; for Screen its
//    Icon is used as the appearance-generation input by addScreenAppearance
//  - Sy: "symbol" for Caret
//
// The entries of a redaction annotation which describe the redaction (IC,
// QuadPoints, RO, OverlayText, Repeat, DA, Q) are not on this list: they keep
// their meaning whatever the appearance stream shows, since they describe the
// mark drawn when the redaction is applied.  The fallback uses them to draw
// the rollover and down appearances, which show that mark.  It does not use C
// or the border of a redaction annotation.

// Style describes the look of the fallback appearance streams.  It carries no
// state tied to a particular document and can be used for any number of them;
// use [Style.New] to obtain a [Generator] for one document.
type Style struct {
	// NewContentFont chooses the font used to render the text content of
	// annotations, for example for FreeText annotations.  A nil value selects
	// the default, Helvetica.
	//
	// It is called once for each [Generator], when the generator is made, and
	// must return a new instance every time, since an instance belongs to the
	// one document its generator serves, as described for [Generator].  A
	// caller which instead wants to name the generator's font elsewhere in its
	// document, for example in a default appearance string, can call
	// [Generator.ContentFont] rather than supplying an instance here.
	NewContentFont func() (font.Layouter, error)

	// LineBreaker chooses where text content, for example for FreeText
	// annotations, may be broken into lines.  A nil value selects
	// [text.WhitespaceBreaker].
	LineBreaker text.LineBreaker
}

// NewStyle returns a Style which uses the default fonts.  This is the zero
// Style; a caller which changes some of the fields can equally well start from
// a Style literal.
func NewStyle() *Style {
	return &Style{}
}

// Generator builds the fallback appearance streams for a single document.
//
// A Generator holds the font instances used in the streams it builds, so that
// the document needs only one copy of each.  These instances allocate character
// codes as text is laid out, which ties a Generator to one document and makes
// it unsafe for concurrent use.  A generator which needs a font it has not made
// yet makes it there and then, so even an appearance which allocates no codes
// must not be built alongside another.  A caller writing the document out must
// build every appearance stream before the fonts are written, since the codes
// are not settled until then.
//
// A caller which only draws the appearances, rather than writing them to a
// file, is under the same one-document restriction: the streams share the
// generator's fonts, so they cannot be mixed with those of another generator.
type Generator struct {
	// contentFont is the font used to render the text content of annotations.
	// It comes from the Style's NewContentFont, or, where the style leaves that
	// nil, from the default made on first use.  Use [Generator.ContentFont] to
	// read it.
	contentFont font.Layouter

	// typewriterFont is the font used to render the text of a FreeText
	// annotation with the TypeWriter intent: Courier, the fixed-width face
	// the intent's name promises.  Made on first use, like contentFont.
	// Use [Generator.typewriter] to read it.
	typewriterFont font.Layouter

	// version is the PDF version targeted by the appearance streams.  It is
	// passed through to [builder.New] so that operators the file cannot use
	// are rejected at build time, and decides whether the reset state can be
	// carried in a graphics state dictionary.
	version pdf.Version

	// iconFont is the font used to render symbols inside some of the icons for
	// text annotations.  If this is changed to be different from
	// extended.QuireSerifBold, the layout of some text icons may need to be
	// adjusted.  Use [Generator.icons] to read it.
	iconFont font.Layouter

	// dingbatsFont is ZapfDingbats, used to draw the on-glyphs of check box and
	// radio button widgets (the marker named by the MK.CA characteristic).
	// Use [Generator.dingbats] to read it.
	dingbatsFont font.Layouter

	// lineBreaker chooses where text content may be broken into lines; nil
	// means text.WhitespaceBreaker.  Use [Generator.wrap] to lay out text,
	// rather than reading this field directly.
	lineBreaker text.LineBreaker

	// resetGS holds the reset parameters which have no operator of their own,
	// or nil for a file which cannot express them.  One dictionary is shared by
	// every appearance stream, so the file holds a single copy.
	resetGS *extgstate.ExtGState
}

// ContentFont returns the font used to render the text content of annotations,
// for example for FreeText annotations.  A caller which needs to name the same
// font elsewhere in its document, for example in a default appearance string,
// reads it here rather than making a second instance.
//
// Where the [Style] supplied no font of its own, the default is made on first
// use, since most documents have no annotation which needs it and parsing a
// font program is far more expensive than building the appearance streams.
func (g *Generator) ContentFont() font.Layouter {
	if g.contentFont == nil {
		g.contentFont = font.Must(standard.Helvetica.New())
	}
	return g.contentFont
}

// typewriter returns the font used to render the text of a FreeText
// annotation with the TypeWriter intent: Courier, made on first use like
// [Generator.ContentFont].
func (g *Generator) typewriter() font.Layouter {
	if g.typewriterFont == nil {
		g.typewriterFont = font.Must(standard.Courier.New())
	}
	return g.typewriterFont
}

// breaker returns the LineBreaker to use for laying out text content: the
// Style's LineBreaker, or text.WhitespaceBreaker where that is nil.
func (g *Generator) breaker() text.LineBreaker {
	if g.lineBreaker != nil {
		return g.lineBreaker
	}
	return text.WhitespaceBreaker{}
}

// centredBaseline returns the baseline offset which vertically centres a
// single line of capital-height text in a box of the given height.
// The caller rounds the coordinate it derives from this.
func centredBaseline(F font.Layouter, height, size float64) float64 {
	return height/2 - F.GetGeometry().CapHeight*size/2
}

// icons returns the font used for the symbols inside text annotation icons.
//
// Most documents have no annotation which needs it, so it is made on first use
// rather than with the Generator.
func (g *Generator) icons() font.Layouter {
	if g.iconFont == nil {
		g.iconFont = font.Must(extended.QuireSerifBold.New(nil))
	}
	return g.iconFont
}

// dingbats returns the font used for check box and radio button on-glyphs.
// Like [Generator.icons], it is made on first use.
func (g *Generator) dingbats() font.Layouter {
	if g.dingbatsFont == nil {
		g.dingbatsFont = font.Must(standard.ZapfDingbats.New())
	}
	return g.dingbatsFont
}

// reset establishes a known graphics state at the start of an appearance
// stream.  The drawing code below is written on the assumption that these
// values are in force, whatever state a viewer had set up when it invoked the
// stream.
//
// Line cap, join, miter limit and dash pattern have had operators of their own
// since PDF 1.0 and are set that way.  Text knockout has no operator and can
// be set only through a graphics state dictionary, which puts it out of reach
// before PDF 1.4; stroke adjustment travels with it, since its initial value
// is the one wanted here and it need only be restated where a dictionary is
// written anyway.
func (g *Generator) reset(b *builder.Builder) {
	b.SetLineCap(graphics.LineCapButt)
	b.SetLineJoin(graphics.LineJoinMiter)
	b.SetMiterLimit(10)
	b.SetLineDash(nil, 0)

	if g.resetGS != nil {
		b.SetExtGState(g.resetGS)
	}
}

var _ annotation.AppearanceBatcher = (*Generator)(nil)

// paint returns the colour an annotation entry asks to be painted with, or
// nil where the entry is absent or asks for no colour at all.
func paint(col color.Color) color.Color {
	if col == colorenc.Transparent {
		return nil
	}
	return col
}

// begin starts an appearance stream: a builder for the generator's PDF
// version, with the graphics state reset.
//
// The drawing is built opaque.  The annotation's transparency is applied
// when the stream is closed with [Generator.harvest], which is the only way
// to turn a builder into an appearance, so it cannot be left out by
// accident.
func (g *Generator) begin() *builder.Builder {
	b := builder.New(content.Form, nil, g.version)
	g.reset(b)
	return b
}

// New returns a Generator for a PDF file of the given version.  Appearance
// streams are built for that version, so that operators the file cannot use
// are rejected at build time.
//
// An error is returned if the Style's NewContentFont cannot make its font.  The
// default content font is made on first use instead and cannot fail, since it
// is one of the standard fonts bundled with this library.
func (s *Style) New(version pdf.Version) (*Generator, error) {
	g := &Generator{version: version, lineBreaker: s.LineBreaker}
	if s.NewContentFont != nil {
		contentFont, err := s.NewContentFont()
		if err != nil {
			return nil, err
		}
		g.contentFont = contentFont
	}
	if version >= pdf.V1_4 {
		g.resetGS = &extgstate.ExtGState{
			Set:              graphics.StateTextKnockout | graphics.StateStrokeAdjustment,
			TextKnockout:     false,
			StrokeAdjustment: false,
		}
	}
	return g, nil
}

// ErrNoFallback is returned by [Generator.AddAppearance] for an annotation
// type it cannot draw.  Callers which walk a document's annotations use it to
// tell a type they are content to skip from a fallback which was attempted and
// failed.
var ErrNoFallback = errors.New("no fallback appearance for this annotation type")

// AddAppearance generates a normal appearance stream for the annotation and
// gives the annotation an appearance dictionary holding it.  A rollover or down
// appearance of its own is content the caller supplied and is carried over,
// while one which repeated the normal appearance repeats the generated one.
// The annotation's Rect and other fields may be adjusted to match the
// generated appearance.
//
// The annotation's previous appearance dictionary is left unchanged: reading a
// file shares one dictionary between every annotation whose AP entry points at
// it, so the annotation receives a copy rather than its neighbours receiving
// the generated appearance.
//
// It returns [ErrNoFallback] if the annotation type has no fallback
// appearance.  Some types are not drawn as a matter of policy and some are
// simply not implemented yet; a caller decides which types it offers here,
// see [seehuhn.de/go/pdf/annotation.ShouldSynthesizeFallback].
//
// AddAppearance sets no appearance, and returns nil, if the bounding box of the
// generated appearance, rounded to two decimal places, has zero width or
// height.  For most types the bounding box is the annotation rectangle; for
// the others it follows from the annotation's geometry.  The annotation,
// including any appearance dictionary it already holds, is then left
// unchanged.
//
// For a redaction annotation the normal appearance marks the redaction as
// pending, and the rollover and down appearances, which are generated as well,
// show the applied redaction.  Both outline the region in near-black, inside
// its edge, with one line around the union of the quadrilaterals, except that
// a redaction with an overlay form draws the form without an outline in the
// rollover and down appearances.  The pending mark covers the region with a
// translucent light gray, through which the content stays visible.
func (g *Generator) AddAppearance(a annotation.Annotation) error {
	return g.addAppearance(a, widgetOnState)
}

// addAppearance implements [Generator.AddAppearance], using onState to find
// the on-state name of a check box or radio button widget.
func (g *Generator) addAppearance(a annotation.Annotation, onState onStateFunc) error {
	// TODO(voss): cache appearances where possible

	var normal *form.Form
	var err error
	switch a := a.(type) {
	case *annotation.Text:
		normal, err = g.addTextAppearance(a)
	case *annotation.Link:
		normal, err = g.addLinkAppearance(a)
	case *annotation.FreeText:
		normal, err = g.addFreeTextAppearance(a)
	case *annotation.Line:
		normal, err = g.addLineAppearance(a)
	case *annotation.Square:
		normal, err = g.addSquareAppearance(a)
	case *annotation.Circle:
		normal, err = g.addCircleAppearance(a)
	case *annotation.Polygon:
		normal, err = g.addPolygonAppearance(a)
	case *annotation.PolyLine:
		normal, err = g.addPolyLineAppearance(a)
	case *annotation.Ink:
		normal, err = g.addInkAppearance(a)
	case *annotation.TextMarkup:
		normal, err = g.addTextMarkupAppearance(a)
	case *annotation.Caret:
		normal, err = g.addCaretAppearance(a)
	case *annotation.Stamp:
		normal, err = g.addStampAppearance(a)
	case *annotation.FileAttachment:
		normal, err = g.addFileAttachmentAppearance(a)
	case *annotation.Sound:
		normal, err = g.addSoundAppearance(a)
	case *annotation.Movie:
		normal, err = g.addMovieAppearance(a)
	case *annotation.Screen:
		normal, err = g.addScreenAppearance(a)
	case *annotation.Widget:
		// widgets build their own appearance dictionary (check boxes and radio
		// buttons need an on/off map, not a single normal stream)
		return g.addWidgetAppearance(a, onState)
	case *annotation.Redact:
		// the normal appearance marks the redaction as pending, while
		// rollover and down preview the applied redaction
		normal, preview, err := g.addRedactAppearance(a)
		if err != nil {
			return err
		}
		if !hasArea(normal.BBox) {
			return nil
		}
		setAppearance(a.GetCommon(), normal, preview)
		return nil
	default:
		return ErrNoFallback
	}
	if err != nil {
		return err
	}
	if !hasArea(normal.BBox) {
		return nil
	}

	setAppearance(a.GetCommon(), normal, nil)

	return nil
}

// hasArea reports whether r has positive width and height once rounded to the
// precision the generator uses for appearance geometry.  An appearance form
// needs a BBox of positive area, so an annotation for which this is false has
// nothing to show.
func hasArea(r pdf.Rectangle) bool {
	return pdf.Round(r.Dx(), 2) > 0 && pdf.Round(r.Dy(), 2) > 0
}

// setAppearance gives the annotation its own copy of its appearance dictionary
// holding the generated normal appearance.  If preview is not nil, it
// replaces the rollover and down appearances, which then show the same
// thing; otherwise these are carried over.  If the annotation has an
// appearance state, the replaced rollover and down appearances hold the
// preview for that state only, and any other states they had are dropped.
func setAppearance(c *annotation.Common, normal, preview *form.Form) {
	c.Appearance = ownAppearance(c.Appearance)
	// the normal appearance is replaced, and rollover and down only if there
	// is a preview; a single stream and a per-state map are alternatives for
	// the same entry, so setting one clears the other
	if c.AppearanceState == "" {
		c.Appearance.SetNormal(normal, nil)
		if preview != nil {
			c.Appearance.RollOver, c.Appearance.RollOverMap = preview, nil
			c.Appearance.Down, c.Appearance.DownMap = preview, nil
		}
	} else {
		// SetNormal needs the current map intact to work out which entries
		// repeat it, so the new state goes into a copy
		byState := maps.Clone(c.Appearance.NormalMap)
		if byState == nil {
			byState = make(map[pdf.Name]*form.Form)
		}
		byState[c.AppearanceState] = normal
		c.Appearance.SetNormal(nil, byState)
		if preview != nil {
			one := map[pdf.Name]*form.Form{c.AppearanceState: preview}
			c.Appearance.RollOver, c.Appearance.RollOverMap = nil, one
			c.Appearance.Down, c.Appearance.DownMap = nil, maps.Clone(one)
		}
	}
	syncAppearanceState(c)
}

// ownAppearance returns an appearance dictionary the caller may change, given
// the one an annotation currently holds.  A dictionary read from a file is
// shared with every other annotation whose AP entry points at it, so this
// package works on a copy rather than writing through to its neighbours: it
// never modifies a dictionary it did not create itself.
func ownAppearance(d *appearance.Dict) *appearance.Dict {
	if d == nil {
		return &appearance.Dict{SingleUse: true}
	}
	return d.Clone()
}

// syncAppearanceState brings the annotation's appearance state in line with
// its appearance dictionary, after a generated normal appearance replaced the
// previous one.
//
// The rollover and down appearances survive the replacement, so a dictionary
// can still select by state after a stateless normal appearance went in, and
// then needs a state to select with.  One which no longer selects by state has
// no use for the entry.
func syncAppearanceState(c *annotation.Common) {
	if state := c.Appearance.AnyState(); state == "" {
		c.AppearanceState = ""
	} else if c.AppearanceState == "" {
		c.AppearanceState = state
	}
}

// harvest finalizes the builder into a form with the given bounding box, and
// gives the annotation's transparency effect.  It returns an error if the
// content stream cannot be built, for example because it uses operators
// unavailable in the target PDF version.
//
// c is the annotation the appearance belongs to, or nil for an appearance
// which paints nothing and so has no transparency to carry.
func (g *Generator) harvest(b *builder.Builder, bbox pdf.Rectangle, c *annotation.Common) (*form.Form, error) {
	ops, err := b.Harvest()
	if err != nil {
		return nil, err
	}
	return g.applyAlpha(&form.Form{
		Content: ops,
		Res:     b.Resources,
		BBox:    bbox,
	}, c)
}

// applyAlpha paints an opaque drawing once at the annotation's opacity, as a
// transparency group, so that the annotation composites with the page as a
// single object.
//
// Carrying the opacity is the generator's job: §12.5.2 says a /CA entry
// "shall not be used if the annotation has an appearance stream", which
// leaves the stream as the only place the value can still live.
//
// Setting the alpha in the drawing's own graphics state instead would apply
// it to each painting operation separately, so that ink painted over other
// ink -- an icon's symbol on its card, a cloudy border's stroke over its
// fill -- let the lower paint show through the upper one.  §11.7.4.5 grants
// exactly this treatment to a path both filled and stroked in one operation,
// and its NOTE 2 gives the reason: to avoid a "double border effect that is
// usually undesirable".  Viewers extend that to the annotation as a whole.
//
// The group names no colour space of its own, so that it blends in the one
// the page uses: §11.6.6 makes the page's space the default for a group
// which is an annotation appearance, and naming a space here would convert
// the annotation's colours into it.  For the same reason the group is not
// isolated, which changes nothing while its contents are opaque.
func (g *Generator) applyAlpha(ap *form.Form, c *annotation.Common) (*form.Form, error) {
	if c == nil || (c.StrokingTransparency == 0 && c.NonStrokingTransparency == 0) {
		return ap, nil
	}

	// the group is painted where the drawing was, so the form matrix moves
	// out to the wrapper and the group itself is left untransformed
	m := ap.Matrix
	ap.Matrix = matrix.Matrix{}
	ap.Group = &group.TransparencyAttributes{SingleUse: true}

	b := builder.New(content.Form, nil, g.version)
	// the alpha is one minus the transparency, a subtraction which for an
	// ordinary value such as 0.7 is not exact in binary; it is rounded so
	// that the file carries 0.3 rather than 0.30000000000000004
	b.SetExtGState(&extgstate.ExtGState{
		Set:         graphics.StateStrokeAlpha | graphics.StateFillAlpha,
		StrokeAlpha: pdf.Round(1-c.StrokingTransparency, 10),
		FillAlpha:   pdf.Round(1-c.NonStrokingTransparency, 10),
		SingleUse:   true,
	})
	b.DrawXObject(ap)

	ops, err := b.Harvest()
	if err != nil {
		return nil, err
	}
	return &form.Form{
		Content: ops,
		Res:     b.Resources,
		BBox:    ap.BBox,
		Matrix:  m,
	}, nil
}

// fitToInk grows the annotation rectangle to take in ink which reached
// outside the outer edge of its border, and records where that edge was in
// the margins.  This is what /RD is for (§12.5.6.8): a border effect pushes
// the rectangle out beyond the square or ellipse itself, and the margins
// give the difference back.  The rectangle the appearance is drawn in is
// returned.
//
// Where the ink stayed inside the outer edge there is nothing to record, and
// the rectangle and the margins are left as the file gave them, as they are
// for a plain border.  The margins are dropped where the file could not
// carry them: the specification asks for values which are not negative and
// whose sums leave a rectangle behind, which an annotation with no extent
// has no room for.
func fitToInk(c *annotation.Common, margin *[]float64, outer, ink pdf.Rectangle) pdf.Rectangle {
	// The ink is measured from the exact path, while the path written to the
	// file carries two decimals, so a point of it can land a little outside
	// what was measured.  The allowance is made only on the sides the ink
	// reached past: where it stayed inside, rounding the outer edge itself
	// outwards covers the rounding of the path.
	bbox := outer
	grown := false
	if ink.LLx < outer.LLx {
		bbox.LLx = ink.LLx - pathPrecision
		grown = true
	}
	if ink.LLy < outer.LLy {
		bbox.LLy = ink.LLy - pathPrecision
		grown = true
	}
	if ink.URx > outer.URx {
		bbox.URx = ink.URx + pathPrecision
		grown = true
	}
	if ink.URy > outer.URy {
		bbox.URy = ink.URy + pathPrecision
		grown = true
	}
	if !grown {
		return roundOut(c.Rect)
	}
	bbox = roundOut(bbox)

	m := []float64{
		pdf.Round(outer.LLx-bbox.LLx, 4),
		pdf.Round(outer.LLy-bbox.LLy, 4),
		pdf.Round(bbox.URx-outer.URx, 4),
		pdf.Round(bbox.URy-outer.URy, 4),
	}

	c.Rect = bbox
	if m[0]+m[2] < bbox.Dx() && m[1]+m[3] < bbox.Dy() {
		*margin = m
	} else {
		*margin = nil
	}
	return bbox
}

// applyMargins moves the edges of rect inwards by the margins the annotation
// gives in its /RD entry.  Margins which leave no rectangle at all are
// dropped, so that a file giving unusable ones reads as one giving none.
func applyMargins(rect pdf.Rectangle, margin []float64) pdf.Rectangle {
	if len(margin) != 4 {
		return rect
	}
	// RD format: [left, bottom, right, top]
	inner := pdf.Rectangle{
		LLx: rect.LLx + margin[0],
		LLy: rect.LLy + margin[1],
		URx: rect.URx - margin[2],
		URy: rect.URy - margin[3],
	}
	// accepting the valid case rather than rejecting the invalid one, so
	// that a NaN margin is refused too
	if !(inner.Dx() > 0 && inner.Dy() > 0) {
		return rect
	}
	return inner
}
