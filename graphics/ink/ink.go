// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

// Package ink bounds the ink a content stream paints.
package ink

import (
	"bytes"
	"io"
	"math"

	"seehuhn.de/go/geom/matrix"
	"seehuhn.de/go/geom/path"
	"seehuhn.de/go/geom/rect"
	"seehuhn.de/go/geom/vec"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/font"
	"seehuhn.de/go/pdf/font/dict"
	"seehuhn.de/go/pdf/graphics"
	"seehuhn.de/go/pdf/graphics/content"
	"seehuhn.de/go/pdf/graphics/form"
	"seehuhn.de/go/pdf/graphics/shading"
)

const (
	// textAdvanceBits are the parameters which determine how far a
	// text-showing operator moves the text position.
	textAdvanceBits = graphics.StateTextFont | graphics.StateTextMatrix |
		graphics.StateTextCharacterSpacing | graphics.StateTextWordSpacing |
		graphics.StateTextHorizontalScaling

	// textPlaceBits are the parameters which place the glyphs a
	// text-showing operator paints.
	textPlaceBits = textAdvanceBits | graphics.StateTextRise

	// extGStateInkBits are the parameters which an ExtGState can set and
	// which change where ink falls.
	extGStateInkBits = graphics.StateLineWidth | graphics.StateLineCap |
		graphics.StateLineJoin | graphics.StateMiterLimit |
		graphics.StateLineDash | graphics.StateTextFont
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

// region is a part of the stream's coordinate space: empty, the whole
// plane, or a rectangle.
type region struct {
	r         rect.Rect
	empty     bool
	unbounded bool
}

var wholePlane = region{unbounded: true}

// rectRegion returns the region r covers.  A rectangle with a side which
// is not a finite number, as a transformation which overflows can give,
// covers the whole plane.
func rectRegion(r rect.Rect) region {
	if !r.IsFinite() {
		return wholePlane
	}
	return region{r: r}
}

// pathRegion returns the region the path q, given in the stream's
// coordinate space, covers.  A path with a segment and a coordinate which
// is not a finite number, as a transformation which overflows can give, is
// bounded by the whole plane.
func pathRegion(q path.Path) region {
	if !isFinitePath(q) {
		if !hasSegment(q) {
			return region{empty: true}
		}
		return wholePlane
	}
	return boundedRegion(q.TightBBox())
}

// hasSegment reports whether the path q has a segment.  As for
// [path.Path.TightBBox], a [path.CmdMoveTo] which starts no segment does
// not count, nor does a [path.CmdClose] which follows no
// [path.CmdMoveTo].
func hasSegment(q path.Path) bool {
	moved := false
	for cmd := range q {
		switch cmd {
		case path.CmdMoveTo:
			moved = true
		case path.CmdClose:
			if moved {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// hasJoin reports whether a stroke of the path p can have joins.  This is the
// case unless every sub-path is a single straight line.  Curves count, since
// a device can draw them as a sequence of lines.
func hasJoin(p path.Path) bool {
	lines := 0
	for cmd := range p {
		switch cmd {
		case path.CmdMoveTo:
			lines = 0
		case path.CmdLineTo:
			lines++
			if lines > 1 {
				return true
			}
		case path.CmdClose:
			if lines > 0 {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// isFinitePath reports whether all coordinates of the path q are finite.
func isFinitePath(q path.Path) bool {
	for _, pts := range q {
		for _, pt := range pts {
			if !pt.IsFinite() {
				return false
			}
		}
	}
	return true
}

// isFinite reports whether x is neither infinite nor NaN.
func isFinite(x float64) bool {
	return !math.IsInf(x, 0) && !math.IsNaN(x)
}

// boundedRegion returns the region a bounding box reports, where ok is
// false for a box around nothing.
func boundedRegion(r rect.Rect, ok bool) region {
	if !ok {
		return region{empty: true}
	}
	return rectRegion(r)
}

// intersect returns the part of the plane which lies in both a and b.
func (a region) intersect(b region) region {
	switch {
	case a.empty || b.empty:
		return region{empty: true}
	case a.unbounded:
		return b
	case b.unbounded:
		return a
	}
	r := rect.Rect{
		LLx: max(a.r.LLx, b.r.LLx), LLy: max(a.r.LLy, b.r.LLy),
		URx: min(a.r.URx, b.r.URx), URy: min(a.r.URy, b.r.URy),
	}
	if r.LLx > r.URx || r.LLy > r.URy {
		return region{empty: true}
	}
	return region{r: r}
}

// nearest returns the part of b which is nearest to a, along each axis: the
// intersection of a and b where they meet, and otherwise a part of the edge
// of b.  A point of b which is at most dx from a along the x-axis and at most
// dy along the y-axis has at most the same distances from the result.
func (a region) nearest(b region) region {
	switch {
	case a.empty || b.empty:
		return region{empty: true}
	case a.unbounded:
		return b
	case b.unbounded:
		return a
	}
	return region{r: rect.Rect{
		LLx: min(max(a.r.LLx, b.r.LLx), b.r.URx), LLy: min(max(a.r.LLy, b.r.LLy), b.r.URy),
		URx: max(min(a.r.URx, b.r.URx), b.r.LLx), URy: max(min(a.r.URy, b.r.URy), b.r.LLy),
	}}
}

// union returns the smallest region containing a and b.
func union(a, b region) region {
	switch {
	case a.empty:
		return b
	case b.empty:
		return a
	case a.unbounded || b.unbounded:
		return wholePlane
	}
	// Rect.Extend would leave out a rectangle which is a point at the origin
	return region{r: rect.Rect{
		LLx: min(a.r.LLx, b.r.LLx), LLy: min(a.r.LLy, b.r.LLy),
		URx: max(a.r.URx, b.r.URx), URy: max(a.r.URy, b.r.URy),
	}}
}

// Accumulator bounds the ink a content stream paints, from its operators
// given one at a time.  The bound is given in the stream's coordinate space.
type Accumulator struct {
	st *content.State

	// resUnknown is set where the stream's resources are not known, so
	// that named resources cannot be resolved.
	resUnknown bool

	// clips caches, for a prefix of the clipping paths in the graphics
	// state, the region each path and those before it confine the ink to
	clips []clipEntry

	// fontExtents caches the union of all glyph extents of a font.
	fontExtents map[font.Instance]rect.Rect

	// ink contains the ink painted so far, except that strokes of zero
	// width reach beyond it along each axis by up to thin times the extent
	// of the pen they are painted with
	ink  region
	thin float64
}

// New returns an Accumulator for a content stream whose operators are then
// passed to [Accumulator.Apply] in order.  The arguments are as for [Bounds].
func New(ct content.Type, res *content.Resources, inherited *graphics.State) *Accumulator {
	st := content.NewState(ct, res)
	if inherited != nil && st.Usable&^st.GState.Set != 0 {
		gs := inherited.Clone()
		gs.CTM = matrix.Identity
		gs.ClipPaths = nil
		// The parameters which the content type resets keep their reset
		// values.  These are parameters an ExtGState can set, which
		// ApplyTo copies.
		st.GState.ApplyTo(gs)
		st.GState = gs
	}
	return &Accumulator{
		st:          st,
		resUnknown:  res == nil,
		fontExtents: make(map[font.Instance]rect.Rect),
		ink:         region{empty: true},
	}
}

// Apply processes the next operator of the content stream.
func (b *Accumulator) Apply(name content.OpName, args []pdf.Object) {
	if b.done() {
		return
	}
	b.apply(name, args)
}

// Result returns a bound for all ink the operators given so far paint.  The
// results are as for [Bounds].
func (b *Accumulator) Result() (r rect.Rect, thin float64, painted bool) {
	switch {
	case b.ink.empty:
		return rect.Rect{}, 0, false
	case b.ink.unbounded:
		return infiniteRect, 0, true
	}
	return b.ink.r, b.thin, true
}

// done reports whether the ink has no bound, so that no further operator
// can change the result.
func (b *Accumulator) done() bool {
	return b.ink.unbounded
}

// add records ink which lies in r, before clipping.
func (b *Accumulator) add(r region) {
	b.addClipped(r, b.st.GState.ClipPaths)
}

// addClipped records ink which lies in r, before clipping by cps.
func (b *Accumulator) addClipped(r region, cps []graphics.ClipPath) {
	b.ink = union(b.ink, r.intersect(b.clipRegion(cps)))
}

// addThin records ink which lies in r before clipping by cps, except that
// strokes of zero width reach beyond r by up to thin times the extent of the
// pen.  If thin is zero, there are no such strokes.
func (b *Accumulator) addThin(r region, cps []graphics.ClipPath, thin float64) {
	if thin == 0 {
		b.addClipped(r, cps)
		return
	}
	// the ink can reach inside the clipping path where r does not
	r = r.nearest(b.clipRegion(cps))
	if r.empty {
		return
	}
	b.ink = union(b.ink, r)
	b.thin = max(b.thin, thin)
}

// strokeThin returns how far a stroke under the current graphics state
// reaches beyond the bound for a line of no width, as for [Accumulator.addThin].
// This is zero unless the line width is zero.  The argument joins is as for
// [Accumulator.penReach].
func (b *Accumulator) strokeThin(joins bool) float64 {
	if !b.st.IsSet(graphics.StateLineWidth) || b.st.GState.LineWidth > 0 {
		return 0
	}
	return b.penReach(joins) / 2
}

// clipEntry is one entry of [Accumulator.clips].
type clipEntry struct {
	path   *path.Data
	region region
}

// clipRegion returns the region the clipping paths cps confine ink to.
//
// The clipping paths form a stack: q saves them, Q restores a saved prefix,
// and each clipping operator appends a newly allocated path.  The paths
// which cps shares with the cache are therefore those up to the last one
// with the same pointer, and each path is intersected only once.
func (b *Accumulator) clipRegion(cps []graphics.ClipPath) region {
	n := min(len(b.clips), len(cps))
	for n > 0 && b.clips[n-1].path != cps[n-1].Path {
		n--
	}
	b.clips = b.clips[:n]
	for _, cp := range cps[n:] {
		r := pathRegion(cp.Path.Iter().Transform(cp.CTM))
		if len(b.clips) > 0 {
			r = r.intersect(b.clips[len(b.clips)-1].region)
		}
		b.clips = append(b.clips, clipEntry{path: cp.Path, region: r})
	}
	if len(b.clips) == 0 {
		return wholePlane
	}
	return b.clips[len(b.clips)-1].region
}

// addRect records ink which lies in r, given in a coordinate system which M
// maps to the stream's coordinate space.  An infinite r stands for ink
// without bound.
func (b *Accumulator) addRect(r rect.Rect, M matrix.Matrix) {
	if isInfinite(r) {
		b.add(wholePlane)
		return
	}
	b.add(rectRegion(r.Transform(M)))
}

// apply processes one operator of the content stream.
func (b *Accumulator) apply(name content.OpName, args []pdf.Object) {
	st := b.st

	// an uncoloured pattern or glyph ignores shadings and images other than masks
	if st.Ignored(name, args) {
		return
	}

	numClips := len(st.GState.ClipPaths)
	leadingSet := st.IsSet(graphics.StateTextLeading)

	// state changes first: for painting operators this moves the current
	// path to the painted path, and ' and " move to the next line
	_ = st.ApplyStateChanges(name, args)
	gs := st.GState

	if pp, ok := content.PathPainting(name); ok {
		// the clipping path changes after the path is painted
		cps := gs.ClipPaths[:numClips]
		p := st.PaintedPath().Iter()
		if pp.Fill {
			b.addClipped(pathRegion(p.Transform(gs.CTM)), cps)
		}
		if pp.Stroke {
			b.addThin(b.strokeRegion(p), cps, b.strokeThin(hasJoin(p)))
		}
		return
	}

	switch name {
	case content.OpRawContent:
		// Bytes inserted into the stream verbatim.  Read from a file, these
		// are comments.
		if raw, ok := getString(args, 0); ok {
			b.applyRaw(raw)
		}

	case content.OpSetExtGState:
		if b.resUnknown {
			gs.Set &^= extGStateInkBits
		}

	case content.OpTextNextLine:
		if !leadingSet {
			gs.Set &^= graphics.StateTextMatrix
		}

	case content.OpInlineImage:
		b.addRect(rect.Rect{URx: 1, URy: 1}, gs.CTM)

	case content.OpXObject:
		name, ok := getName(args)
		if !ok {
			return
		}
		if b.resUnknown {
			b.add(wholePlane)
			return
		}
		if x := st.Resources.XObject[name]; x != nil {
			b.addXObject(x, gs.CTM)
		}

	case content.OpShading:
		name, ok := getName(args)
		if !ok {
			return
		}
		if b.resUnknown {
			b.add(wholePlane)
			return
		}
		if sh := st.Resources.Shading[name]; sh != nil {
			b.add(shadingRegion(sh, gs.CTM))
		}

	case content.OpTextShow, content.OpTextShowMoveNextLine,
		content.OpTextShowMoveNextLineSetSpacing, content.OpTextShowArray:
		if name != content.OpTextShow && name != content.OpTextShowArray && !leadingSet {
			// ' and " move to a new line by the inherited leading
			gs.Set &^= graphics.StateTextMatrix
		}
		b.showText(name, args)
		if !st.IsSet(textAdvanceBits) {
			// the text position moved by an amount which is not known
			gs.Set &^= graphics.StateTextMatrix
		}
	}
}

// showText processes the operands of a text-showing operator.
func (b *Accumulator) showText(name content.OpName, args []pdf.Object) {
	switch name {
	case content.OpTextShow, content.OpTextShowMoveNextLine:
		if s, ok := getString(args, 0); ok {
			b.addText(s)
		}
	case content.OpTextShowMoveNextLineSetSpacing:
		if s, ok := getString(args, 2); ok {
			b.addText(s)
		}
	case content.OpTextShowArray:
		if len(args) == 0 {
			return
		}
		a, _ := args[0].(pdf.Array)
		for _, obj := range a {
			if s, ok := obj.(pdf.String); ok {
				b.addText(s)
			} else if x, ok := getNumber(obj); ok {
				b.st.GState.ApplyTextKern(x)
			}
		}
	}
}

// applyRaw processes the operators in raw content stream bytes.
func (b *Accumulator) applyRaw(raw pdf.String) {
	stm := content.NewScanner(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(raw)), nil
	})
	it := stm.NewIter()
	for name, args := range it.All() {
		if name != content.OpRawContent {
			b.apply(name, args)
		}
	}
}

// addXObject records the ink of an XObject painted with the given CTM.
func (b *Accumulator) addXObject(x graphics.XObject, ctm matrix.Matrix) {
	if f, ok := x.(*form.Form); ok {
		// the form is clipped to its bounding box
		if f.BBox.IsZero() {
			return
		}
		M := f.Matrix
		if M.IsZero() {
			M = matrix.Identity
		}
		b.addRect(f.BBox.ToRect(), M.Mul(ctm))
		return
	}
	switch x.Subtype() {
	case "Image":
		// an image fills the unit square of user space
		b.addRect(rect.Rect{URx: 1, URy: 1}, ctm)
	case "PS":
		// PostScript XObjects are not painted
	default:
		b.add(wholePlane)
	}
}

// addText records the ink of the glyphs a text-showing operator paints, and
// advances the text matrix past them.
func (b *Accumulator) addText(s pdf.String) {
	st := b.st
	gs := st.GState

	// an inherited rendering mode can both fill and stroke
	mode := graphics.TextRenderingModeFillStroke
	if st.IsSet(graphics.StateTextRenderingMode) {
		mode = gs.TextRenderingMode
	}
	visible := mode != graphics.TextRenderingModeInvisible && mode != graphics.TextRenderingModeClip
	if visible && !st.IsSet(textPlaceBits) {
		// the glyphs are placed by inherited parameters
		b.add(wholePlane)
		visible = false
	}
	F := gs.TextFont
	if F == nil {
		return
	}
	geomFont, hasGeom := F.(interface{ GetGeometry() *font.Geometry })
	outliner, hasOutlines := F.(font.Outliner)

	stroked := mode == graphics.TextRenderingModeStroke ||
		mode == graphics.TextRenderingModeFillStroke ||
		mode == graphics.TextRenderingModeStrokeClip ||
		mode == graphics.TextRenderingModeFillStrokeClip
	if stroked && !hasOutlines {
		// the rendering mode does not make a Type 3 glyph procedure stroke
		_, isType3 := F.FontInfo().(*dict.FontInfoType3)
		stroked = !isType3
	}

	thin := 0.0
	if hasGeom {
		thin = geomFont.GetGeometry().ZeroWidthReach
	}
	for code := range F.Codes(s) {
		if visible {
			var ext rect.Rect
			switch {
			case !hasGeom:
				ext = infiniteRect
			case hasOutlines:
				gid, ok := outliner.GlyphID(code.CID)
				if !ok {
					gid, _ = outliner.GlyphID(code.Notdef)
				}
				if g := geomFont.GetGeometry(); int(gid) < len(g.GlyphExtents) {
					ext = g.GlyphExtents[gid]
				}
			default:
				ext = b.allExtents(F, geomFont.GetGeometry())
			}
			if !ext.IsZero() {
				b.addGlyph(ext, gs.GlyphMatrix(&code).Mul(gs.CTM), thin, stroked)
			}
		}
		gs.AdvanceTextMatrix(&code)
	}
}

// addGlyph records the ink of a glyph with extent ext, which M maps to the
// stream's coordinate space.  Strokes of zero width inside the glyph reach
// beyond the extent by thin, as for [Accumulator.addThin].  If stroked is set,
// the outline of the glyph is stroked.
func (b *Accumulator) addGlyph(ext rect.Rect, M matrix.Matrix, thin float64, stroked bool) {
	if isInfinite(ext) {
		b.add(wholePlane)
		return
	}
	r := ext.Transform(M)
	if stroked {
		reach, ok := b.strokeReach()
		if !ok {
			b.add(wholePlane)
			return
		}
		C := b.st.GState.CTM
		hx := reach * math.Hypot(C[0], C[2])
		hy := reach * math.Hypot(C[1], C[3])
		r = rect.Rect{LLx: r.LLx - hx, LLy: r.LLy - hy, URx: r.URx + hx, URy: r.URy + hy}
		thin = max(thin, b.strokeThin(true))
	}
	b.addThin(rectRegion(r), b.st.GState.ClipPaths, thin)
}

// strokeReach returns how far, in user space, the stroke of an outline
// whose corners can be of any sharpness reaches beyond the outline.  The
// result is false where there is no bound.  A line of zero width is bounded
// as a line of no width, see [strokeWidth].
func (b *Accumulator) strokeReach() (float64, bool) {
	if !b.st.IsSet(graphics.StateLineWidth) {
		return 0, false
	}
	w := strokeWidth(b.st.GState.LineWidth)
	if w == 0 {
		return 0, true
	}
	k := b.penReach(true)
	return k * w / 2, !math.IsInf(k, 1)
}

// penReach returns how far a stroke reaches beyond its path, as a multiple of
// half the line width.  If joins is set, the path can have corners of any
// sharpness, and otherwise it has none.  The result is infinite where the
// miter limit is needed but not known.
//
// The pen reaches half the line width beyond the path.  A miter join
// reaches out by at most the miter limit times this, and a square cap by the
// square root of two times this.
func (b *Accumulator) penReach(joins bool) float64 {
	st := b.st
	gs := st.GState
	k := 1.0
	if joins && (!st.IsSet(graphics.StateLineJoin) || gs.LineJoin == graphics.LineJoinMiter) {
		if !st.IsSet(graphics.StateMiterLimit) {
			return math.Inf(1)
		}
		k = max(k, gs.MiterLimit)
	}
	if !st.IsSet(graphics.StateLineCap) || gs.LineCap == graphics.LineCapSquare {
		k = max(k, math.Sqrt2)
	}
	return k
}

// strokeWidth returns the width a line of the given width parameter is
// bounded as.  A width which is not positive asks for the thinnest line the
// device can paint.  This is bounded as a line of no width, and
// [Accumulator.strokeThin] gives how far its ink reaches beyond that.
func strokeWidth(w float64) float64 {
	if w <= 0 {
		return 0
	}
	return w
}

// strokeRegion returns the region of the stream's coordinate space which
// the stroke of p, a path in user space, can cover.
func (b *Accumulator) strokeRegion(p path.Path) region {
	st := b.st
	gs := st.GState
	if !st.IsSet(graphics.StateLineWidth) {
		return wholePlane
	}

	// A square cap covers a butt or round one, except on a sub-path of
	// length zero, which only a round cap paints.  A miter join covers a
	// bevel, and a round join where it is not itself bevelled.  A miter
	// without limit is never bevelled, apart from a corner which doubles
	// back.
	caps := []graphics.LineCapStyle{gs.LineCap}
	if !st.IsSet(graphics.StateLineCap) {
		caps = []graphics.LineCapStyle{graphics.LineCapSquare, graphics.LineCapRound}
	}
	joins := []graphics.LineJoinStyle{gs.LineJoin}
	if !st.IsSet(graphics.StateLineJoin) {
		joins = []graphics.LineJoinStyle{graphics.LineJoinMiter, graphics.LineJoinRound}
	}
	width := strokeWidth(gs.LineWidth)
	if width == 0 {
		// Joins add nothing to a line of no width, but miter joins without
		// limit can leave a curve without bound.
		joins = []graphics.LineJoinStyle{graphics.LineJoinBevel}
	}
	miterLimit := gs.MiterLimit
	if !st.IsSet(graphics.StateMiterLimit) {
		miterLimit = math.Inf(1)
	}
	// the bound for a dashed stroke covers every dash pattern, including
	// none
	dashed := !st.IsSet(graphics.StateLineDash) || len(gs.DashPattern) > 0

	res := region{empty: true}
	for _, lineCap := range caps {
		for _, join := range joins {
			opt := path.StrokeOptions{
				Width:      width,
				Cap:        lineCap,
				Join:       join,
				MiterLimit: miterLimit,
				Dashed:     dashed,
			}
			res = union(res, boundedRegion(strokeBBox(p, gs.CTM, opt)))
		}
	}
	return res
}

// allExtents returns the union of the extents of all glyphs of a font, for
// fonts which cannot map a character to its glyph.
func (b *Accumulator) allExtents(F font.Instance, g *font.Geometry) rect.Rect {
	if r, ok := b.fontExtents[F]; ok {
		return r
	}
	var r rect.Rect
	for _, ext := range g.GlyphExtents {
		if isInfinite(ext) {
			r = infiniteRect
			break
		}
		r.Extend(ext)
	}
	b.fontExtents[F] = r
	return r
}

// strokeBBox returns the rectangle in the stream's coordinate space which
// contains the stroke of p, a path in user space, drawn with the options opt
// under the CTM C.
//
// The pen is a disc in user space, which the CTM can distort.  Each
// coordinate of the stream's coordinate space is a linear function of the
// user space position, so its range over the stroke is found by mapping user
// space with a rotation and uniform scaling, which keeps the pen a disc,
// onto an x-axis along which that coordinate grows.  Where this mapping
// overflows, the range is unbounded, unless the path has no segment.
func strokeBBox(p path.Path, C matrix.Matrix, opt path.StrokeOptions) (rect.Rect, bool) {
	xRange := func(a, c float64) (lo, hi float64, ok bool) {
		o := opt
		o.Width = opt.Width * math.Hypot(a, c)
		q := p.Transform(matrix.Matrix{a, -c, c, a, 0, 0})
		if !isFinite(o.Width) || !isFinitePath(q) {
			if !hasSegment(p) {
				return 0, 0, false
			}
			return math.Inf(-1), math.Inf(+1), true
		}
		r, ok := q.StrokeBBox(o)
		return r.LLx, r.URx, ok
	}
	llx, urx, okX := xRange(C[0], C[2])
	lly, ury, okY := xRange(C[1], C[3])
	if !okX || !okY {
		return rect.Rect{}, false
	}
	return rect.Rect{LLx: llx + C[4], LLy: lly + C[5], URx: urx + C[4], URy: ury + C[5]}, true
}

// shadingRegion returns the region of the stream's coordinate space which a
// shading painted with the sh operator and the given CTM can cover, before
// clipping.
func shadingRegion(sh graphics.Shading, ctm matrix.Matrix) region {
	var r region
	switch sh := sh.(type) {
	case *shading.Type1:
		domain := []float64{0, 1, 0, 1}
		if len(sh.Domain) == 4 {
			domain = sh.Domain
		}
		M := matrix.Identity
		if len(sh.Matrix) == 6 {
			M = matrix.Matrix(sh.Matrix)
		}
		d := rect.Rect{LLx: domain[0], URx: domain[1], LLy: domain[2], URy: domain[3]}
		r = rectRegion(d.Transform(M.Mul(ctm)))
	case *shading.Type3:
		r = radialRegion(sh, ctm)
	case *shading.Type4:
		pts := make([]vec.Vec2, len(sh.Vertices))
		for i, v := range sh.Vertices {
			pts[i] = vec.Vec2{X: v.X, Y: v.Y}
		}
		r = pointsRegion(pts, ctm)
	case *shading.Type5:
		pts := make([]vec.Vec2, len(sh.Vertices))
		for i, v := range sh.Vertices {
			pts[i] = vec.Vec2{X: v.X, Y: v.Y}
		}
		r = pointsRegion(pts, ctm)
	case *shading.Type6:
		var pts []vec.Vec2
		for _, patch := range sh.Patches {
			pts = append(pts, patch.ControlPoints[:]...)
			pts = append(pts, coonsInterior(&patch.ControlPoints)...)
		}
		r = pointsRegion(pts, ctm)
	case *shading.Type7:
		var pts []vec.Vec2
		for _, patch := range sh.Patches {
			pts = append(pts, patch.ControlPoints[:]...)
		}
		r = pointsRegion(pts, ctm)
	case *shading.Type2:
		// an axial shading covers a strip which is infinite across its axis
		r = wholePlane
	default:
		// a shading whose shape this does not know
		r = wholePlane
	}

	if bb := sh.GetShadingCommon().BBox; bb != nil {
		r = r.intersect(rectRegion(bb.ToRect().Transform(ctm)))
	}
	return r
}

// radialRegion returns the region a radial shading can cover.  Without
// extension, the shading is the union of circles interpolating between the
// two given ones, which lies in the convex hull of these.  An extension
// towards shrinking circles ends where the radius reaches zero.  An
// extension towards growing or equal circles has no bound.
func radialRegion(sh *shading.Type3, ctm matrix.Matrix) region {
	c1, c2 := sh.Center1, sh.Center2
	r1, r2 := sh.R1, sh.R2

	var pts []vec.Vec2
	if sh.ExtendStart {
		if r1 >= r2 {
			return wholePlane
		}
		pts = append(pts, c1.Add(c1.Sub(c2).Mul(r1/(r2-r1))))
	}
	if sh.ExtendEnd {
		if r2 >= r1 {
			return wholePlane
		}
		pts = append(pts, c2.Add(c2.Sub(c1).Mul(r2/(r1-r2))))
	}

	// a circle maps to an ellipse, whose half extents along the axes are
	// the radius times the lengths of the rows of the CTM's linear part
	sx, sy := math.Hypot(ctm[0], ctm[2]), math.Hypot(ctm[1], ctm[3])
	res := pointsRegion(pts, ctm)
	for _, c := range []struct {
		centre vec.Vec2
		radius float64
	}{{c1, r1}, {c2, r2}} {
		p := ctm.Apply(c.centre)
		hx, hy := c.radius*sx, c.radius*sy
		circle := rectRegion(rect.Rect{LLx: p.X - hx, LLy: p.Y - hy, URx: p.X + hx, URy: p.Y + hy})
		res = union(res, circle)
	}
	return res
}

// pointsRegion returns the bounding box of the given points, mapped by M.
func pointsRegion(pts []vec.Vec2, M matrix.Matrix) region {
	res := region{empty: true}
	for _, p := range pts {
		q := M.Apply(p)
		res = union(res, rectRegion(rect.Rect{LLx: q.X, LLy: q.Y, URx: q.X, URy: q.Y}))
	}
	return res
}

// coonsInterior returns the four interior control points of the bicubic
// patch which equals the Coons patch with the given boundary control
// points.  The patch lies in the convex hull of its sixteen control points,
// but the interior points can lie outside the hull of the boundary.
//
// The boundary points run round the patch in the order of a Type 6
// shading: p00, p01, p02, p03, p13, p23, p33, p32, p31, p30, p20, p10.
func coonsInterior(cp *[12]vec.Vec2) []vec.Vec2 {
	p00, p01, p02, p03 := cp[0], cp[1], cp[2], cp[3]
	p13, p23, p33, p32 := cp[4], cp[5], cp[6], cp[7]
	p31, p30, p20, p10 := cp[8], cp[9], cp[10], cp[11]

	// the interior point next to corner a, as given in the PDF specification
	interior := func(a, b1, b2, c1, c2, d1, d2, e vec.Vec2) vec.Vec2 {
		s := a.Mul(-4).
			Add(b1.Add(b2).Mul(6)).
			Add(c1.Add(c2).Mul(-2)).
			Add(d1.Add(d2).Mul(3)).
			Sub(e)
		return s.Mul(1.0 / 9)
	}
	return []vec.Vec2{
		interior(p00, p01, p10, p03, p30, p31, p13, p33), // p11
		interior(p03, p02, p13, p00, p33, p32, p10, p30), // p12
		interior(p30, p31, p20, p33, p00, p01, p23, p03), // p21
		interior(p33, p32, p23, p30, p03, p02, p20, p00), // p22
	}
}

func getName(args []pdf.Object) (pdf.Name, bool) {
	if len(args) == 0 {
		return "", false
	}
	n, ok := args[0].(pdf.Name)
	return n, ok
}

func getString(args []pdf.Object, i int) (pdf.String, bool) {
	if len(args) <= i {
		return nil, false
	}
	s, ok := args[i].(pdf.String)
	return s, ok
}

// getNumber extracts a float64 from a pdf.Object.
func getNumber(obj pdf.Object) (float64, bool) {
	switch v := obj.(type) {
	case pdf.Integer:
		return float64(v), true
	case pdf.Real:
		return float64(v), true
	case pdf.Number:
		return float64(v), true
	}
	return 0, false
}

// Bounds returns a bound for the ink the content stream stm paints, in the
// coordinate space in effect at the start of the stream, called the stream's
// coordinate space below.
//
// The rectangle r contains all ink, except for that of strokes with a line
// width of zero.  Such a stroke is as thin as the output device can paint
// it, and r bounds it as a line of no width.  The pen of the device can be an
// ellipse in the stream's coordinate space, since the scale of the device can
// depend on the direction.  If the bounding box of this ellipse has width w
// and height h, the ink reaches beyond r by at most thin times w to the left
// and right, and by at most thin times h at the top and bottom.  Where the
// stream paints no such stroke, thin is zero.  It is positive infinity where
// such a stroke can have miter joins and the miter limit is not known.  If the
// ZeroWidthReach in the [font.Geometry] of a Type 3 font is positive, all text
// shown in this font counts as painting such a stroke.  Where a glyph of a
// Type 3 font clips such a stroke and is shown rotated or sheared, the ink can
// reach further than this, by an amount comparable to the size of the pen.
//
// The ink of a stroke of zero width can reach inside the clipping path even
// if the path of the stroke lies outside.  How far it reaches depends on the
// device.  Every such stroke therefore counts as painted, and r contains the
// part of the bounding box of the clipping path which is nearest to it,
// however far away the stroke is.  Only an empty clipping path hides it.
//
// The content type ct is the kind of the stream.  It decides, for example,
// that the stream of an uncoloured pattern or glyph ignores shadings and
// images other than masks.  The resources res are those of the stream; nil
// means that they are not known, so that ink painted by named resources has
// no bound.
//
// If inherited is nil, every graphics state parameter which the stream
// inherits can take any value, and the bound holds for all of them.
// Otherwise the parameters which the content type inherits take their values
// from inherited, apart from the current transformation matrix, which is the
// identity, and the clipping paths, which are ignored.  A parameter which
// inherited does not mark as set can take any value.  A page, which inherits
// nothing, ignores inherited.
//
// If painted is false, the stream paints nothing, and r and thin are zero.
// Where the ink has no bound, r is infinite on all four sides: LLx and LLy
// are negative infinity, and URx and URy are positive infinity.  In this
// case, thin is zero.  A stream which cannot be read is treated as ink
// without bound.
func Bounds(stm content.Stream, ct content.Type, res *content.Resources, inherited *graphics.State) (r rect.Rect, thin float64, painted bool) {
	if stm == nil {
		return rect.Rect{}, 0, false
	}
	b := New(ct, res, inherited)
	it := stm.NewIter()
	for name, args := range it.All() {
		b.apply(name, args)
		if b.done() {
			break
		}
	}
	if !b.done() && it.Err() != nil {
		return infiniteRect, 0, true
	}
	return b.Result()
}
