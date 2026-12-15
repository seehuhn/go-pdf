// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package type3_test

import (
	"math"
	"testing"

	"seehuhn.de/go/geom/matrix"
	"seehuhn.de/go/geom/rect"
	"seehuhn.de/go/geom/vec"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/font/type3"
	"seehuhn.de/go/pdf/function"
	"seehuhn.de/go/pdf/graphics"
	"seehuhn.de/go/pdf/graphics/color"
	"seehuhn.de/go/pdf/graphics/content"
	"seehuhn.de/go/pdf/graphics/content/builder"
	"seehuhn.de/go/pdf/graphics/shading"
)

// glyphMatrix is the font matrix of the test fonts, which makes 1000 glyph
// space units one em
var glyphMatrix = matrix.Matrix{0.001, 0, 0, 0.001, 0, 0}

// inGlyphSpace returns a glyph extent from a font with [glyphMatrix], given
// in text space, in glyph space units.
func inGlyphSpace(ext rect.Rect) rect.Rect {
	return rect.Rect{
		LLx: ext.LLx * 1000, LLy: ext.LLy * 1000,
		URx: ext.URx * 1000, URy: ext.URy * 1000,
	}
}

// glyphExtent returns the extent of a d0 glyph drawn by draw, in glyph
// space units of a font with [glyphMatrix].  The glyph's resources are given
// to the font unless inherit is set, in which case they come from the page.
func glyphExtent(t *testing.T, inherit bool, draw func(b *builder.Builder)) rect.Rect {
	t.Helper()
	b := builder.New(content.Glyph, nil, pdf.V2_0)
	b.Type3ColoredGlyph(1000, 0)
	draw(b)
	stream, err := b.Harvest()
	if err != nil {
		t.Fatal(err)
	}
	F := &type3.Font{
		Glyphs:     []*type3.Glyph{{}, {Name: "A", Content: stream}},
		FontMatrix: glyphMatrix,
	}
	if !inherit {
		F.Resources = b.Resources
	}
	inst, err := F.New()
	if err != nil {
		t.Fatal(err)
	}
	return inGlyphSpace(inst.GetGeometry().GlyphExtents[1])
}

func isInfinite(r rect.Rect) bool {
	return math.IsInf(r.LLx, -1) && math.IsInf(r.LLy, -1) &&
		math.IsInf(r.URx, 1) && math.IsInf(r.URy, 1)
}

// tolerance for comparisons of computed coordinates
const eps = 1e-9

// A checker tests the extent of a glyph.
type checker func(t *testing.T, got rect.Rect)

// grown returns r grown by a tenth of its larger side, the slack allowed for
// ink whose extent is not fixed by the contract.
func grown(r rect.Rect) rect.Rect {
	return r.Grow(0.1 * max(r.Dx(), r.Dy()))
}

// within returns a checker for extents which contain ink and lie inside
// bound.  Infinite and NaN extents fail.
func within(ink, bound rect.Rect) checker {
	return func(t *testing.T, got rect.Rect) {
		t.Helper()
		// a comparison with NaN is false, so NaN fails
		ok := got.IsFinite() &&
			got.LLx <= ink.LLx+eps && got.LLy <= ink.LLy+eps &&
			ink.URx-eps <= got.URx && ink.URy-eps <= got.URy &&
			bound.LLx-eps <= got.LLx && bound.LLy-eps <= got.LLy &&
			got.URx <= bound.URx+eps && got.URy <= bound.URy+eps
		if !ok {
			t.Errorf("extent %v, want between %v and %v", got, ink, bound)
		}
	}
}

// tight returns a checker for an extent which covers ink and is not much
// larger.
func tight(ink rect.Rect) checker {
	return within(ink, grown(ink))
}

// infinite is a checker for ink without bound.
func infinite(t *testing.T, got rect.Rect) {
	t.Helper()
	if !isInfinite(got) {
		t.Errorf("extent %v, want infinite", got)
	}
}

// empty is a checker for a glyph without ink.
func empty(t *testing.T, got rect.Rect) {
	t.Helper()
	if !got.IsZero() {
		t.Errorf("extent %v, want the zero rectangle", got)
	}
}

func axialShading() *shading.Type2 {
	return &shading.Type2{
		ColorSpace: color.SpaceDeviceGray,
		P0:         vec.Vec2{X: 0, Y: 0},
		P1:         vec.Vec2{X: 100, Y: 0},
		F: &function.Type2{
			XMin: 0, XMax: 1,
			C0: []float64{0}, C1: []float64{1},
			N: 1,
		},
		TMax:      1,
		SingleUse: true,
	}
}

// TestGlyphExtentUnboundedText checks that text in a font with an unbounded
// glyph gives an infinite extent.
func TestGlyphExtentUnboundedText(t *testing.T) {
	inner := builder.New(content.Glyph, nil, pdf.V2_0)
	inner.Type3ColoredGlyph(1000, 0)
	inner.DrawShading(axialShading())
	stream, err := inner.Harvest()
	if err != nil {
		t.Fatal(err)
	}
	F := &type3.Font{
		Glyphs:     []*type3.Glyph{{}, {Name: "A", Content: stream}},
		Resources:  inner.Resources,
		FontMatrix: glyphMatrix,
	}
	inst, err := F.New()
	if err != nil {
		t.Fatal(err)
	}
	got := glyphExtent(t, false, func(b *builder.Builder) {
		b.TextBegin()
		b.TextSetFont(inst, 10)
		b.TextSetCharacterSpacing(0)
		b.TextSetWordSpacing(0)
		b.TextSetHorizontalScaling(1)
		b.TextSetRise(0)
		b.TextSetRenderingMode(graphics.TextRenderingModeFill)
		b.TextFirstLine(0, 0)
		b.TextShow("A")
		b.TextEnd()
	})
	infinite(t, got)
}

// TestGlyphExtentHeights checks that a glyph without bound does not give
// the font an infinite cap height.
func TestGlyphExtentHeights(t *testing.T) {
	b := builder.New(content.Glyph, nil, pdf.V2_0)
	b.Type3ColoredGlyph(1000, 0)
	b.DrawShading(axialShading())
	stream, err := b.Harvest()
	if err != nil {
		t.Fatal(err)
	}
	F := &type3.Font{
		Glyphs:     []*type3.Glyph{{}, {Name: "H", Content: stream}},
		Resources:  b.Resources,
		FontMatrix: matrix.Matrix{0.001, 0, 0, 0.001, 0, 0},
	}
	inst, err := F.New()
	if err != nil {
		t.Fatal(err)
	}
	geom := inst.GetGeometry()
	if !isInfinite(geom.GlyphExtents[1]) {
		t.Errorf("extent %v, want infinite", geom.GlyphExtents[1])
	}
	if h := geom.CapHeight; math.IsInf(h, 0) || !(h > 0) {
		t.Errorf("cap height %g, want a positive finite value", h)
	}
}

// TestGlyphExtentD1 checks that a d1 glyph keeps the box of its d1 operator,
// and that Width reports the advance width.
func TestGlyphExtentD1(t *testing.T) {
	b := builder.New(content.Glyph, nil, pdf.V2_0)
	b.Type3UncoloredGlyph(700, 0, 10, 20, 600, 800)
	b.Rectangle(-1000, -1000, 5000, 5000)
	b.Fill()
	stream, err := b.Harvest()
	if err != nil {
		t.Fatal(err)
	}
	g := &type3.Glyph{Name: "A", Content: stream}
	F := &type3.Font{Glyphs: []*type3.Glyph{{}, g}, FontMatrix: glyphMatrix}
	inst, err := F.New()
	if err != nil {
		t.Fatal(err)
	}
	box := rect.Rect{LLx: 10, LLy: 20, URx: 600, URy: 800}
	within(box, box)(t, inGlyphSpace(inst.GetGeometry().GlyphExtents[1]))
	if w := g.Width(); w != 700 {
		t.Errorf("width %g, want 700", w)
	}
}

// d1Extent returns the extent of a glyph drawn by draw after a d1 operator
// whose bounding box has no interior, in glyph space units of a font with
// [glyphMatrix].
func d1Extent(t *testing.T, draw func(b *builder.Builder)) rect.Rect {
	t.Helper()
	b := builder.New(content.Glyph, nil, pdf.V2_0)
	b.Type3UncoloredGlyph(700, 0, 0, 0, 0, 0)
	draw(b)
	stream, err := b.Harvest()
	if err != nil {
		t.Fatal(err)
	}
	F := &type3.Font{
		Glyphs:     []*type3.Glyph{{}, {Name: "A", Content: stream}},
		Resources:  b.Resources,
		FontMatrix: glyphMatrix,
	}
	inst, err := F.New()
	if err != nil {
		t.Fatal(err)
	}
	return inGlyphSpace(inst.GetGeometry().GlyphExtents[1])
}

// TestGlyphExtentD1NoBox checks d1 glyphs whose box has no interior.  The
// box does not confine these, and like all uncoloured glyphs they ignore
// shadings and images other than image masks.
func TestGlyphExtentD1NoBox(t *testing.T) {
	cases := []struct {
		name  string
		draw  func(b *builder.Builder)
		check checker
	}{
		{"fill", func(b *builder.Builder) {
			b.Rectangle(1, 2, 3, 4)
			b.Fill()
		}, tight(rect.Rect{LLx: 1, LLy: 2, URx: 4, URy: 6})},
		{"shading", func(b *builder.Builder) {
			// the builder refuses to write this, but a file can contain it
			b.Resources.Shading = map[pdf.Name]graphics.Shading{"S": axialShading()}
			b.Stream = append(b.Stream, content.Operator{
				Name: content.OpShading,
				Args: []pdf.Object{pdf.Name("S")},
			})
		}, empty},
		{"image mask", func(b *builder.Builder) {
			b.Transform(matrix.Matrix{4, 0, 0, 2, 1, 1})
			b.DrawInlineImageRaw(pdf.Dict{"W": pdf.Integer(1), "H": pdf.Integer(1), "IM": pdf.Boolean(true)}, []byte{0})
		}, tight(rect.Rect{LLx: 1, LLy: 1, URx: 5, URy: 3})},
		{"image", func(b *builder.Builder) {
			b.Stream = append(b.Stream, content.Operator{
				Name: content.OpRawContent,
				Args: []pdf.Object{pdf.String("BI /W 1 /H 1 /BPC 8 /CS /G ID \x00 EI")},
			})
		}, empty},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.check(t, d1Extent(t, c.draw))
		})
	}
}

// TestGlyphExtentD1Overflow checks that a d1 box which overflows when mapped
// to text space gives an extent without bound.
func TestGlyphExtentD1Overflow(t *testing.T) {
	b := builder.New(content.Glyph, nil, pdf.V2_0)
	b.Type3UncoloredGlyph(700, 0, -1e300, -1e300, 1e300, 1e300)
	stream, err := b.Harvest()
	if err != nil {
		t.Fatal(err)
	}
	F := &type3.Font{
		Glyphs:     []*type3.Glyph{{}, {Name: "A", Content: stream}},
		FontMatrix: matrix.Matrix{1e10, 0, 0, 1, 0, 0},
	}
	inst, err := F.New()
	if err != nil {
		t.Fatal(err)
	}
	if got := inst.GetGeometry().GlyphExtents[1]; !isInfinite(got) {
		t.Errorf("extent %v, want infinite", got)
	}
}

// TestGlyphExtentReach checks that a glyph whose ink reaches far beyond its
// em square has an extent without bound, whether the ink is painted or
// declared by d1, while ink a few em across keeps its extent.
func TestGlyphExtentReach(t *testing.T) {
	cases := []struct {
		name  string
		d1    bool
		box   rect.Rect // glyph space
		check checker
	}{
		{"fill nearby", false, rect.Rect{LLx: -2000, LLy: -1000, URx: 5000, URy: 3000}, nil},
		{"fill far away", false, rect.Rect{LLx: 1e7, LLy: 0, URx: 1e7 + 500, URy: 500}, infinite},
		{"fill far across", false, rect.Rect{LLx: -1e7, LLy: 0, URx: 1e7, URy: 500}, infinite},
		{"d1 nearby", true, rect.Rect{LLx: -2000, LLy: -1000, URx: 5000, URy: 3000}, nil},
		{"d1 far away", true, rect.Rect{LLx: 0, LLy: 0, URx: 500, URy: 1e7}, infinite},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			check := c.check
			if check == nil {
				check = within(c.box, c.box)
			}
			b := builder.New(content.Glyph, nil, pdf.V2_0)
			if c.d1 {
				b.Type3UncoloredGlyph(700, 0, c.box.LLx, c.box.LLy, c.box.URx, c.box.URy)
			} else {
				b.Type3ColoredGlyph(700, 0)
				b.Rectangle(c.box.LLx, c.box.LLy, c.box.Dx(), c.box.Dy())
				b.Fill()
			}
			stream, err := b.Harvest()
			if err != nil {
				t.Fatal(err)
			}
			F := &type3.Font{
				Glyphs:     []*type3.Glyph{{}, {Name: "A", Content: stream}},
				FontMatrix: glyphMatrix,
			}
			inst, err := F.New()
			if err != nil {
				t.Fatal(err)
			}
			check(t, inGlyphSpace(inst.GetGeometry().GlyphExtents[1]))
		})
	}
}

// TestGlyphPaintBounds checks that the d1 box and the ink outside it are
// reported separately.
func TestGlyphPaintBounds(t *testing.T) {
	for _, fill := range []bool{false, true} {
		b := builder.New(content.Glyph, nil, pdf.V2_0)
		b.Type3UncoloredGlyph(700, 0, 10, 20, 600, 800)
		if fill {
			b.Rectangle(-100, 30, 200, 1000)
			b.Fill()
		}
		stream, err := b.Harvest()
		if err != nil {
			t.Fatal(err)
		}
		box, got, _, painted := type3.GlyphPaintBounds(stream, nil)
		if want := (rect.Rect{LLx: 10, LLy: 20, URx: 600, URy: 800}); box != want {
			t.Errorf("got box %v, want %v", box, want)
		}
		if painted != fill {
			t.Errorf("got painted=%t, want %t", painted, fill)
		}
		if fill {
			tight(rect.Rect{LLx: -100, LLy: 30, URx: 100, URy: 1030})(t, got)
		} else {
			empty(t, got)
		}
	}
}

// TestGlyphPaintBoundsZeroBox checks that a d1 box without interior is
// not reported.
func TestGlyphPaintBoundsZeroBox(t *testing.T) {
	ink := rect.Rect{LLx: 100, LLy: 200, URx: 300, URy: 400}
	for _, fill := range []bool{false, true} {
		b := builder.New(content.Glyph, nil, pdf.V2_0)
		b.Type3UncoloredGlyph(700, 0, 0, 0, 0, 0)
		if fill {
			b.Rectangle(ink.LLx, ink.LLy, ink.Dx(), ink.Dy())
			b.Fill()
		}
		stream, err := b.Harvest()
		if err != nil {
			t.Fatal(err)
		}
		box, got, _, painted := type3.GlyphPaintBounds(stream, nil)
		if !box.IsZero() {
			t.Errorf("got box %v, want none", box)
		}
		if painted != fill {
			t.Errorf("got painted=%t, want %t", painted, fill)
		}
		if !fill {
			if !got.IsZero() {
				t.Errorf("got %v, want the zero rectangle", got)
			}
			continue
		}
		tight(ink)(t, got)
	}
}

// TestGlyphPaintBoundsUnpainted checks the bounds of procedures which paint
// nothing, and of a procedure which cannot be analysed.
func TestGlyphPaintBoundsUnpainted(t *testing.T) {
	empty := &content.Operators{}
	if _, got, thin, painted := type3.GlyphPaintBounds(nil, nil); painted || !got.IsZero() || thin != 0 {
		t.Errorf("nil procedure: got %v, %g, %t; want nothing", got, thin, painted)
	}
	if _, got, thin, painted := type3.GlyphPaintBounds(empty, nil); painted || !got.IsZero() || thin != 0 {
		t.Errorf("empty procedure: got %v, %g, %t; want nothing", got, thin, painted)
	}
	malformed := &content.Operators{Ops: []content.Operator{
		{Name: content.OpFill},
	}}
	_, got, _, painted := type3.GlyphPaintBounds(malformed, nil)
	if !painted {
		t.Error("malformed procedure reported as blank")
	}
	infinite(t, got)
}

// TestGlyphPaintBoundsThin checks the bounds of glyphs which stroke a line of
// zero width.
func TestGlyphPaintBoundsThin(t *testing.T) {
	line := rect.Rect{LLx: 100, LLy: 800, URx: 400, URy: 800}
	box := rect.Rect{LLx: 10, LLy: 20, URx: 500, URy: 700}
	draw := func(d1 bool) content.Stream {
		t.Helper()
		b := builder.New(content.Glyph, nil, pdf.V2_0)
		if d1 {
			b.Type3UncoloredGlyph(700, 0, box.LLx, box.LLy, box.URx, box.URy)
		} else {
			b.Type3ColoredGlyph(700, 0)
		}
		b.SetLineWidth(0)
		b.SetLineCap(graphics.LineCapButt)
		b.MoveTo(line.LLx, line.LLy)
		b.LineTo(line.URx, line.URy)
		b.Stroke()
		stream, err := b.Harvest()
		if err != nil {
			t.Fatal(err)
		}
		return stream
	}

	for _, tc := range []struct {
		name string
		d1   bool
	}{
		{"d0", false},
		{"d1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, got, thin, _ := type3.GlyphPaintBounds(draw(tc.d1), nil)
			within(line, line)(t, got)
			if math.Abs(thin-0.5) > eps {
				t.Errorf("got reach %g, want 0.5", thin)
			}
		})
	}
}

// TestZeroWidthReach checks that the geometry of a font gives the largest
// reach of the zero-width strokes in its glyphs.
func TestZeroWidthReach(t *testing.T) {
	draw := func(d1 bool, x, width float64, lineCap graphics.LineCapStyle) content.Stream {
		t.Helper()
		b := builder.New(content.Glyph, nil, pdf.V2_0)
		if d1 {
			b.Type3UncoloredGlyph(500, 0, 100, 0, 400, 100)
		} else {
			b.Type3ColoredGlyph(500, 0)
		}
		b.SetLineWidth(width)
		b.SetLineCap(lineCap)
		b.MoveTo(x, 100)
		b.LineTo(x+300, 100)
		b.Stroke()
		stream, err := b.Harvest()
		if err != nil {
			t.Fatal(err)
		}
		return stream
	}
	wide := &type3.Glyph{Name: "A", Content: draw(false, 100, 10, graphics.LineCapSquare)}
	butt := &type3.Glyph{Name: "B", Content: draw(false, 100, 0, graphics.LineCapButt)}
	square := &type3.Glyph{Name: "C", Content: draw(false, 100, 0, graphics.LineCapSquare)}
	confined := &type3.Glyph{Name: "D", Content: draw(true, 100, 0, graphics.LineCapSquare)}
	unbounded := &type3.Glyph{Name: "E", Content: draw(false, 1e7, 0, graphics.LineCapSquare)}

	for _, tc := range []struct {
		name   string
		glyphs []*type3.Glyph
		want   float64
	}{
		{"positive width", []*type3.Glyph{{}, wide}, 0},
		{"zero width", []*type3.Glyph{{}, wide, butt}, 0.5},
		{"largest of several", []*type3.Glyph{{}, square, butt}, math.Sqrt2 / 2},
		{"confined to d1 box", []*type3.Glyph{{}, confined}, 0},
		{"infinite extent", []*type3.Glyph{{}, unbounded, butt}, 0.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			F := &type3.Font{Glyphs: tc.glyphs, FontMatrix: glyphMatrix}
			inst, err := F.New()
			if err != nil {
				t.Fatal(err)
			}
			if got := inst.GetGeometry().ZeroWidthReach; math.Abs(got-tc.want) > eps {
				t.Errorf("got reach %g, want %g", got, tc.want)
			}
		})
	}
}

// TestGlyphExtentOrigin checks that a glyph which only paints a dot at the
// origin is not reported as blank.
func TestGlyphExtentOrigin(t *testing.T) {
	got := glyphExtent(t, false, func(b *builder.Builder) {
		b.SetLineWidth(0)
		b.SetLineCap(graphics.LineCapRound)
		b.MoveTo(0, 0)
		b.LineTo(0, 0)
		b.Stroke()
	})
	if got.IsZero() {
		t.Error("glyph reported as blank")
	}
	within(rect.Rect{}, rect.Rect{})(t, got)
}

// TestGlyphPaintBoundsDot checks that a glyph which only paints a dot at the
// origin differs from a blank one.
func TestGlyphPaintBoundsDot(t *testing.T) {
	b := builder.New(content.Glyph, nil, pdf.V2_0)
	b.Type3ColoredGlyph(500, 0)
	b.SetLineWidth(0)
	b.SetLineCap(graphics.LineCapRound)
	b.MoveTo(0, 0)
	b.LineTo(0, 0)
	b.Stroke()
	stream, err := b.Harvest()
	if err != nil {
		t.Fatal(err)
	}
	_, got, _, painted := type3.GlyphPaintBounds(stream, nil)
	if !painted {
		t.Error("glyph reported as blank")
	}
	within(rect.Rect{}, rect.Rect{})(t, got)
}
