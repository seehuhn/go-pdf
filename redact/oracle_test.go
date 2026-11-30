// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package redact

// The marker oracle: test documents carry unique marker strings in every
// kind of carrier which Write redacts.  The markers under a region must
// vanish from the output file, also from objects which nothing refers to,
// and those clear of every region must remain.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/graphics/content"
	"seehuhn.de/go/pdf/internal/debug/memfile"
)

// A marker is a unique string planted in a test document.
type marker struct {
	text string

	// carrier names the place of the marker, for example "form/image"
	carrier string

	// under tells whether the marker lies under a region and must vanish;
	// otherwise it lies clear of every region and must remain
	under bool
}

// A markerItem is one carrier of a test document, decoded from the choice
// bytes.  The fields are small integers; markerRanges gives their ranges.
type markerItem struct {
	// container is where the content lies: 0 page content, 1 form XObject,
	// 2 tiling pattern, 3 soft-mask group, 4 appearance stream of a stamp
	// annotation, 5 a form field (whose value is the marker)
	container int

	// content is what shows the marker: 0 text, 1 image XObject,
	// 2 inline image
	content int

	// enc is how text is shown: 0 a literal string, 1 a hex string,
	// 2 a TJ array which splits the marker
	enc int

	// cell is the cell of the 3x3 grid of 100x100 cells which holds the
	// item, and page the page (0 or 1); only the cells of page 0 can hold
	// regions
	cell, page int

	// wrapper encloses the content in marked content: 0 none, 1 an inline
	// property list, 2 a property list of the resources, 3 a sequence with
	// an MCID and a structure element (page content only, else as 1); key
	// selects ActualText, Alt or E for the second marker this adds
	wrapper, key int

	// nested puts a form XObject inside another one, and a field's value
	// in a parent of the widget
	nested int

	// shared paints a form XObject also on page 1
	shared int

	// target is the cell of the content of an appearance stream; for a
	// target other than cell the content lies outside the bounding box.
	// Such content is clipped away, and nothing is promised for it unless
	// it lies under a region, so content outside the box which would be
	// clear of the regions is placed inside the box instead.
	target int

	// utf16 writes text strings in UTF-16BE
	utf16 int
}

var markerRanges = [...]int{6, 3, 3, 9, 2, 4, 3, 2, 2, 9, 2}

func (it *markerItem) fields() []*int {
	return []*int{&it.container, &it.content, &it.enc, &it.cell, &it.page,
		&it.wrapper, &it.key, &it.nested, &it.shared, &it.target, &it.utf16}
}

// maxMarkerItems bounds the number of items of a test document.
const maxMarkerItems = 24

// decodeChoices turns choice bytes into the set of region cells and the
// items of a test document.  Missing bytes count as zero.
func decodeChoices(choices []byte) (regions [9]bool, items []markerItem) {
	byteAt := func(i int) int {
		if i < len(choices) {
			return int(choices[i])
		}
		return 0
	}
	mask := byteAt(0) | byteAt(1)<<8
	for i := range regions {
		regions[i] = mask&(1<<i) != 0
	}
	n := len(markerRanges)
	for pos := 2; pos < len(choices) && len(items) < maxMarkerItems; pos += n {
		var it markerItem
		for k, f := range it.fields() {
			*f = byteAt(pos+k) % markerRanges[k]
		}
		items = append(items, it)
	}
	return regions, items
}

// encodeChoices is the inverse of [decodeChoices].
func encodeChoices(regions []int, items ...markerItem) []byte {
	mask := 0
	for _, c := range regions {
		mask |= 1 << c
	}
	res := []byte{byte(mask), byte(mask >> 8)}
	for _, it := range items {
		for _, f := range it.fields() {
			res = append(res, byte(*f))
		}
	}
	return res
}

// markerPage collects one page of a test document.
type markerPage struct {
	ref     pdf.Reference
	content strings.Builder
	res     pdf.Dict
	annots  pdf.Array

	// elems lists the structure elements of the page by MCID
	elems pdf.Array
	used  bool
}

// markerGen writes a test document.
type markerGen struct {
	b       *nestBuilder
	font    pdf.Reference
	regions [9]bool
	pages   [2]*markerPage
	markers []marker
	n       int

	rootRef pdf.Reference
	fields  pdf.Array
}

var (
	contentNames = [...]string{"text", "image", "inline image"}
	keyNames     = [...]pdf.Name{"ActualText", "Alt", "E"}
)

// markerDoc builds a test document from choice bytes, and returns the PDF
// file data and the planted markers.  Regions cover the inner part of the
// chosen cells of page 0, from 5 to 95 in cell coordinates.  All content of
// an item lies from 10 to 90 in its cell, so that each marker lies well
// inside a region or well clear of all of them.
func markerDoc(t testing.TB, choices []byte) ([]byte, []marker) {
	t.Helper()
	regions, items := decodeChoices(choices)
	w, buf := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	b := &nestBuilder{t: t, w: w}
	g := &markerGen{b: b, regions: regions}
	g.font = b.put(pdf.Dict{
		"Type": pdf.Name("Font"), "Subtype": pdf.Name("Type1"),
		"BaseFont": pdf.Name("Helvetica"),
	})
	for i := range g.pages {
		g.pages[i] = &markerPage{
			ref: w.Alloc(),
			res: pdf.Dict{"Font": pdf.Dict{"F1": g.font}},
		}
	}
	g.pages[0].used = true
	for i := range items {
		g.add(&items[i])
	}

	pagesRef := w.Alloc()
	p0 := g.pages[0]
	for c, ok := range regions {
		if ok {
			x, y := cellOrigin(c)
			p0.annots = append(p0.annots, b.put(pdf.Dict{
				"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Redact"),
				"Rect": rect(x+5, y+5, x+95, y+95), "P": p0.ref,
			}))
		}
	}
	var kids pdf.Array
	var nums pdf.Array
	for i, pg := range g.pages {
		if !pg.used {
			continue
		}
		kids = append(kids, pg.ref)
		d := pdf.Dict{
			"Type": pdf.Name("Page"), "Parent": pagesRef,
			"MediaBox":  rect(0, 0, 300, 300),
			"Resources": pg.res,
			"Contents":  b.stream(pdf.Dict{}, pg.content.String()),
		}
		if len(pg.annots) > 0 {
			d["Annots"] = pg.annots
		}
		if len(pg.elems) > 0 {
			d["StructParents"] = pdf.Integer(i)
			nums = append(nums, pdf.Integer(i), pg.elems)
		}
		if err := w.Put(pg.ref, d); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Put(pagesRef, pdf.Dict{
		"Type": pdf.Name("Pages"), "Kids": kids, "Count": pdf.Integer(len(kids)),
	}); err != nil {
		t.Fatal(err)
	}

	cat := w.GetMeta().Catalog
	cat.Pages = pagesRef
	if g.rootRef != 0 {
		var all pdf.Array
		for _, pg := range g.pages {
			all = append(all, pg.elems...)
		}
		if err := w.Put(g.rootRef, pdf.Dict{
			"Type": pdf.Name("StructTreeRoot"), "K": all,
			"ParentTree": pdf.Dict{"Nums": nums},
		}); err != nil {
			t.Fatal(err)
		}
		cat.StructTreeRoot = g.rootRef
		cat.MarkInfo = pdf.Dict{"Marked": pdf.Boolean(true)}
	}
	if len(g.fields) > 0 {
		cat.AcroForm = pdf.Dict{
			"Fields": g.fields,
			"DA":     pdf.String("/Helv 0 Tf 0 g"),
			"DR":     pdf.Dict{"Font": pdf.Dict{"Helv": g.font}},
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Data, g.markers
}

// cellOrigin returns the lower left corner of a cell of the page grid.
func cellOrigin(cell int) (x, y int) {
	return 100 * (cell % 3), 100 * (cell / 3)
}

// mark returns a new marker.
func (g *markerGen) mark(carrier string, under bool) string {
	text := fmt.Sprintf("ZQ%03dQZ", len(g.markers))
	g.markers = append(g.markers, marker{text: text, carrier: carrier, under: under})
	return text
}

// name returns a new resource name.
func (g *markerGen) name(prefix string) pdf.Name {
	g.n++
	return pdf.Name(fmt.Sprintf("%s%d", prefix, g.n))
}

// textString returns a text string which holds the marker m.
func textString(m string, utf16 bool) pdf.String {
	if !utf16 {
		return pdf.String(m)
	}
	return pdf.String(utf16BE(m, true))
}

// utf16BE encodes an ASCII string in UTF-16BE, optionally with a byte
// order mark.
func utf16BE(s string, bom bool) []byte {
	var res []byte
	if bom {
		res = append(res, 0xFE, 0xFF)
	}
	for _, c := range []byte(s) {
		res = append(res, 0, c)
	}
	return res
}

func addRes(res pdf.Dict, category, name pdf.Name, obj pdf.Object) {
	d, _ := res[category].(pdf.Dict)
	if d == nil {
		d = pdf.Dict{}
		res[category] = d
	}
	d[name] = obj
}

// paint returns the operators which show the content of an item, with the
// lower left corner of the cell at the origin.  It adds the resources which
// the operators use to res.  The page pg is nil for content which is not
// the page content.
func (g *markerGen) paint(it *markerItem, container string, under bool, res pdf.Dict, pg *markerPage) string {
	m := g.mark(container+"/"+contentNames[it.content], under)
	var ops string
	switch it.content {
	case 0:
		var show string
		switch it.enc {
		case 0:
			show = "(" + m + ") Tj"
		case 1:
			show = fmt.Sprintf("<%X> Tj", m)
		default:
			show = "[(" + m[:3] + ") -20 (" + m[3:] + ")] TJ"
		}
		addRes(res, "Font", "F1", g.font)
		ops = "BT /F1 8 Tf 15 45 Td " + show + " ET"
	case 1:
		name := g.name("Im")
		addRes(res, "XObject", name, g.b.stream(pdf.Dict{
			"Type": pdf.Name("XObject"), "Subtype": pdf.Name("Image"),
			"Width": pdf.Integer(len(m)), "Height": pdf.Integer(2),
			"ColorSpace": pdf.Name("DeviceGray"), "BitsPerComponent": pdf.Integer(8),
		}, m+m))
		ops = fmt.Sprintf("q 60 0 0 30 20 35 cm /%s Do Q", name)
	default:
		ops = fmt.Sprintf("q 60 0 0 30 20 35 cm BI /W %d /H 2 /BPC 8 /CS /G ID %s%s EI Q",
			len(m), m, m)
	}

	if it.wrapper == 0 {
		return ops
	}
	key := keyNames[it.key]
	if it.wrapper == 3 && pg != nil {
		m := g.mark("struct element/"+string(key), under)
		if g.rootRef == 0 {
			g.rootRef = g.b.w.Alloc()
		}
		mcid := len(pg.elems)
		pg.elems = append(pg.elems, g.b.put(pdf.Dict{
			"Type": pdf.Name("StructElem"), "S": pdf.Name("P"),
			"P": g.rootRef, "Pg": pg.ref, "K": pdf.Integer(mcid),
			key: textString(m, it.utf16 != 0),
		}))
		return fmt.Sprintf("/P <</MCID %d>> BDC %s EMC", mcid, ops)
	}
	m = g.mark("property list/"+string(key), under)
	s := textString(m, it.utf16 != 0)
	if it.wrapper == 2 {
		name := g.name("MC")
		addRes(res, "Properties", name, pdf.Dict{key: s})
		return fmt.Sprintf("/Span /%s BDC %s EMC", name, ops)
	}
	return fmt.Sprintf("/Span <</%s <%X>>> BDC %s EMC", key, []byte(s), ops)
}

// translate returns the matrix of a translation by (x, y).
func translate(x, y int) pdf.Array {
	return pdf.Array{pdf.Integer(1), pdf.Integer(0), pdf.Integer(0), pdf.Integer(1),
		pdf.Integer(x), pdf.Integer(y)}
}

// add writes the objects of an item and paints it.
func (g *markerGen) add(it *markerItem) {
	b := g.b
	pg := g.pages[it.page]
	pg.used = true
	x, y := cellOrigin(it.cell)
	under := it.page == 0 && g.regions[it.cell]
	res := pdf.Dict{}

	switch it.container {
	case 0: // page content
		ops := g.paint(it, "page", under, pg.res, pg)
		fmt.Fprintf(&pg.content, "q 1 0 0 1 %d %d cm %s Q\n", x, y, ops)

	case 1: // form XObject, placed partly by the CTM and partly by /Matrix
		container := "form"
		if it.nested != 0 {
			container = "nested form"
		}
		if it.shared != 0 {
			// a page without regions paints the form unchanged
			under = false
		}
		ops := g.paint(it, container, under, res, nil)
		var fm pdf.Reference
		if it.nested != 0 {
			inner := b.form(pdf.Dict{"BBox": rect(0, 0, 100, 100), "Resources": res}, ops)
			fm = b.form(pdf.Dict{
				"BBox":      rect(0, 0, 100, 100),
				"Resources": pdf.Dict{"XObject": pdf.Dict{"In": inner}},
				"Matrix":    translate(0, y),
			}, "/In Do")
		} else {
			fm = b.form(pdf.Dict{
				"BBox": rect(0, 0, 100, 100), "Resources": res, "Matrix": translate(0, y),
			}, ops)
		}
		name := g.name("Fm")
		pages := []*markerPage{pg}
		if it.shared != 0 {
			pages = append(pages, g.pages[1])
		}
		for _, p := range pages {
			p.used = true
			addRes(p.res, "XObject", name, fm)
			fmt.Fprintf(&p.content, "q 1 0 0 1 %d 0 cm /%s Do Q\n", x, name)
		}

	case 2: // tiling pattern with one tile at the cell
		pat := b.stream(pdf.Dict{
			"Type": pdf.Name("Pattern"), "PatternType": pdf.Integer(1),
			"PaintType": pdf.Integer(1), "TilingType": pdf.Integer(1),
			"BBox":  rect(0, 0, 100, 100),
			"XStep": pdf.Integer(1000), "YStep": pdf.Integer(1000),
			"Matrix": translate(x, y), "Resources": res,
		}, g.paint(it, "pattern", under, res, nil))
		name := g.name("P")
		addRes(pg.res, "Pattern", name, pat)
		fmt.Fprintf(&pg.content, "q /Pattern cs /%s scn %d %d 80 80 re f Q\n", name, x+10, y+10)

	case 3: // soft-mask group
		grp := b.form(pdf.Dict{
			"BBox": rect(0, 0, 100, 100), "Matrix": translate(x, y), "Resources": res,
			"Group": pdf.Dict{"S": pdf.Name("Transparency"), "CS": pdf.Name("DeviceGray")},
		}, g.paint(it, "soft mask", under, res, nil))
		name := g.name("GS")
		addRes(pg.res, "ExtGState", name, pdf.Dict{
			"Type":  pdf.Name("ExtGState"),
			"SMask": pdf.Dict{"S": pdf.Name("Luminosity"), "G": grp},
		})
		fmt.Fprintf(&pg.content, "q /%s gs %d %d 80 80 re f Q\n", name, x+10, y+10)

	case 4: // appearance stream, whose content lies in the target cell
		deleted := it.page == 0 && g.regions[it.cell]
		inRegion := it.page == 0 && g.regions[it.target]
		if !deleted && !inRegion {
			it.target = it.cell
		}
		tx, ty := cellOrigin(it.target)
		under = deleted || inRegion
		container := "appearance"
		if deleted {
			container = "deleted appearance"
		}
		ops := g.paint(it, container, under, res, nil)
		ap := b.form(pdf.Dict{"BBox": rect(0, 0, 80, 80), "Resources": res},
			fmt.Sprintf("q 1 0 0 1 %d %d cm %s Q", tx-x-10, ty-y-10, ops))
		pg.annots = append(pg.annots, b.put(pdf.Dict{
			"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Stamp"),
			"F": pdf.Integer(4), "P": pg.ref,
			"Rect": rect(x+10, y+10, x+90, y+90), "AP": pdf.Dict{"N": ap},
		}))

	default: // text field
		m := g.mark("field value", under)
		ap := b.form(pdf.Dict{
			"BBox":      rect(0, 0, 80, 30),
			"Resources": pdf.Dict{"Font": pdf.Dict{"Helv": g.font}},
		}, "BT /Helv 8 Tf 2 10 Td ("+m+") Tj ET")
		widget := pdf.Dict{
			"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Widget"),
			"F": pdf.Integer(4), "P": pg.ref,
			"Rect": rect(x+10, y+30, x+90, y+60), "AP": pdf.Dict{"N": ap},
		}
		field := pdf.Dict{
			"FT": pdf.Name("Tx"), "T": pdf.String(fmt.Sprintf("f%d", len(g.fields))),
			"V": textString(m, it.utf16 != 0), "DA": pdf.String("/Helv 8 Tf 0 g"),
		}
		var ref pdf.Reference
		if it.nested != 0 {
			ref = b.w.Alloc()
			widget["Parent"] = ref
			field["Kids"] = pdf.Array{b.put(widget)}
			pg.annots = append(pg.annots, field["Kids"].(pdf.Array)[0])
			if err := b.w.Put(ref, field); err != nil {
				g.b.t.Fatal(err)
			}
		} else {
			maps.Copy(widget, field)
			ref = b.put(widget)
			pg.annots = append(pg.annots, ref)
		}
		g.fields = append(g.fields, ref)
	}
}

// fileTexts returns the byte strings of a PDF file in which [markerLeaks]
// searches for markers: the file data, the strings and names of every
// object, the decoded data of every stream, and for each stream, the
// concatenated string operands of its operators when it is read as a
// content stream.  The objects are found by number, so that those which
// nothing refers to are included.
func fileTexts(t testing.TB, data []byte) [][]byte {
	t.Helper()
	r := openPDF(t, data)
	res := [][]byte{data}

	var walk func(obj pdf.Object)
	walk = func(obj pdf.Object) {
		switch obj := obj.(type) {
		case pdf.String:
			res = append(res, obj)
		case pdf.Name:
			res = append(res, []byte(obj))
		case pdf.Array:
			for _, x := range obj {
				walk(x)
			}
		case pdf.Dict:
			for _, x := range obj {
				walk(x)
			}
		case *pdf.Stream:
			walk(obj.Dict)
			rd, err := pdf.DecodeStream(r, nil, obj)
			if err != nil {
				t.Fatalf("cannot decode a stream: %v", err)
			}
			body, err := io.ReadAll(rd)
			rd.Close()
			if err != nil {
				t.Fatalf("cannot decode a stream: %v", err)
			}
			res = append(res, body)
			res = append(res, operandStrings(body))
		}
	}

	size := xrefSize(t, r, data)
	for num := uint32(1); num < size; num++ {
		obj, err := r.Get(pdf.NewReference(num, 0), true)
		if err != nil {
			t.Fatalf("cannot read object %d: %v", num, err)
		}
		walk(obj)
	}
	return res
}

var sizeEntry = regexp.MustCompile(`/Size\s+(\d+)`)

// xrefSize returns the largest /Size entry of the cross-reference sections
// of the PDF file data, which bounds the object numbers of the file.  The
// first /Size after the start of a section is the one of its trailer
// dictionary or cross-reference stream dictionary.
func xrefSize(t testing.TB, r *pdf.Reader, data []byte) uint32 {
	t.Helper()
	var size uint64
	for _, off := range r.XRefOffsets() {
		m := sizeEntry.FindSubmatch(data[off:])
		if m == nil {
			t.Fatalf("cross-reference section at %d has no /Size", off)
		}
		n, err := strconv.ParseUint(string(m[1]), 10, 32)
		if err != nil {
			t.Fatal(err)
		}
		size = max(size, n)
	}
	if size == 0 {
		t.Fatal("file has no cross-reference size")
	}
	return uint32(size)
}

// operandStrings returns the concatenated string operands of the
// operators of a content stream.
func operandStrings(body []byte) []byte {
	var buf bytes.Buffer
	var walk func(obj pdf.Object)
	walk = func(obj pdf.Object) {
		switch obj := obj.(type) {
		case pdf.String:
			buf.Write(obj)
		case pdf.Array:
			for _, x := range obj {
				walk(x)
			}
		case pdf.Dict:
			for _, x := range obj {
				walk(x)
			}
		}
	}
	stm := content.NewScanner(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	})
	for _, args := range stm.NewIter().All() {
		for _, a := range args {
			walk(a)
		}
	}
	return buf.Bytes()
}

// markerLeaks returns the markers under a region which occur in the texts,
// and those clear of the regions which do not.
func markerLeaks(texts [][]byte, markers []marker) (leaked, lost []marker) {
	for _, m := range markers {
		found := markerFound(texts, m.text)
		switch {
		case m.under && found:
			leaked = append(leaked, m)
		case !m.under && !found:
			lost = append(lost, m)
		}
	}
	return leaked, lost
}

// markerFound reports whether the marker text occurs in one of the texts,
// as ASCII or as UTF-16BE.
func markerFound(texts [][]byte, text string) bool {
	plain, wide := []byte(text), utf16BE(text, false)
	for _, s := range texts {
		if bytes.Contains(s, plain) || bytes.Contains(s, wide) {
			return true
		}
	}
	return false
}

// checkMarkers redacts the test document for the choice bytes, and checks
// the markers and the invariant of [checkNoLeak] on the output.  It returns
// the markers, or the error of Write.
func checkMarkers(t testing.TB, choices []byte) ([]marker, error) {
	t.Helper()
	data, markers := markerDoc(t, choices)
	in := openPDF(t, data)
	var out bytes.Buffer
	if err := Write(&out, in, nil); err != nil {
		return nil, err
	}
	leaked, lost := markerLeaks(fileTexts(t, out.Bytes()), markers)
	for _, m := range leaked {
		t.Errorf("%s marker %s under a region remains in the output", m.carrier, m.text)
	}
	for _, m := range lost {
		t.Errorf("%s marker %s clear of the regions was removed", m.carrier, m.text)
	}
	r2 := openPDF(t, out.Bytes())
	if pc, ok := pageContents(t, r2); ok {
		checkNoLeak(t, inputRegions(t, in), pc)
	}
	return markers, nil
}

// markerCases returns choice bytes which together place every carrier
// both under and clear of a region.
func markerCases() []struct {
	name    string
	choices []byte
} {
	// regions cover the even cells; cell 4 is under a region, 1, 3, 5 and
	// 7 are clear
	regions := []int{0, 2, 4, 6, 8}
	type mi = markerItem

	// contents returns an item for each content, under a region and
	// clear of the regions, varying the remaining choices
	contents := func(base mi) []mi {
		var res []mi
		for c := range 3 {
			for k, cell := range []int{4, 1} {
				it := base
				it.content, it.cell = c, cell
				it.enc = (c + k) % 3
				it.wrapper = (c + 2*k) % 3
				it.key = (c + k) % 3
				it.utf16 = k
				if base.container == 4 {
					it.target = cell
				}
				res = append(res, it)
			}
		}
		return res
	}

	var wrappers []mi
	for w := 1; w <= 3; w++ {
		for key := range 3 {
			for k, cell := range []int{4, 7} {
				wrappers = append(wrappers, mi{
					cell: cell, wrapper: w, key: key,
					enc: key, utf16: (w + key + k) % 2,
				})
			}
		}
	}

	return []struct {
		name    string
		choices []byte
	}{
		{"page", encodeChoices(regions, contents(mi{container: 0})...)},
		{"form", encodeChoices(regions, contents(mi{container: 1})...)},
		{"nested form", encodeChoices(regions, contents(mi{container: 1, nested: 1})...)},
		{"shared form", encodeChoices(regions, contents(mi{container: 1, shared: 1})...)},
		{"shared nested form", encodeChoices(regions, contents(mi{container: 1, nested: 1, shared: 1})...)},
		{"pattern", encodeChoices(regions, contents(mi{container: 2})...)},
		{"soft mask", encodeChoices(regions, contents(mi{container: 3})...)},
		{"appearance", encodeChoices(regions, contents(mi{container: 4})...)},
		{"appearance outside bbox", encodeChoices(regions,
			mi{container: 4, cell: 1, target: 4},
			mi{container: 4, content: 1, cell: 3, target: 4, wrapper: 1},
			mi{container: 4, content: 2, cell: 5, target: 8, wrapper: 2, key: 2},
		)},
		{"property lists and structure", encodeChoices(regions, wrappers...)},
		{"fields", encodeChoices(regions,
			mi{container: 5, cell: 4},
			mi{container: 5, cell: 6, nested: 1, utf16: 1},
			mi{container: 5, cell: 1, utf16: 1},
			mi{container: 5, cell: 7, nested: 1},
		)},
		{"second page", encodeChoices(regions,
			mi{container: 0, page: 1, cell: 4, wrapper: 3},
			mi{container: 1, page: 1, cell: 4, content: 1},
			mi{container: 2, page: 1, cell: 0, content: 2},
			mi{container: 3, page: 1, cell: 2},
			mi{container: 4, page: 1, cell: 8, target: 8},
			mi{container: 5, page: 1, cell: 6},
			mi{container: 0, cell: 4, wrapper: 3, key: 2},
		)},
		{"mixed", encodeChoices([]int{1, 5},
			mi{container: 0, cell: 1, enc: 2, wrapper: 3},
			mi{container: 1, cell: 5, content: 1, nested: 1, wrapper: 2},
			mi{container: 2, cell: 1, content: 2, wrapper: 1, key: 2, utf16: 1},
			mi{container: 3, cell: 5, enc: 1},
			mi{container: 4, cell: 0, target: 1},
			mi{container: 5, cell: 5, nested: 1},
			mi{container: 0, cell: 4, wrapper: 3, key: 1},
			mi{container: 1, cell: 8, content: 2},
			mi{container: 2, cell: 3},
			mi{container: 3, cell: 7, content: 1, wrapper: 2},
		)},
	}
}

// TestMarkerOracle checks that the markers under the regions vanish from
// the output and the others remain.
func TestMarkerOracle(t *testing.T) {
	// cover records for each carrier whether it was tested under a region
	// (index 1) and clear of the regions (index 0)
	cover := map[string]*[2]bool{}
	for _, c := range markerCases() {
		t.Run(c.name, func(t *testing.T) {
			markers, err := checkMarkers(t, c.choices)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range markers {
				if cover[m.carrier] == nil {
					cover[m.carrier] = new([2]bool)
				}
				if m.under {
					cover[m.carrier][1] = true
				} else {
					cover[m.carrier][0] = true
				}
			}
		})
	}

	var carriers []string
	for _, c := range []string{"page", "form", "nested form", "pattern", "soft mask", "appearance", "deleted appearance"} {
		for _, x := range contentNames {
			carriers = append(carriers, c+"/"+x)
		}
	}
	for _, k := range keyNames {
		carriers = append(carriers, "property list/"+string(k), "struct element/"+string(k))
	}
	carriers = append(carriers, "field value")
	for _, c := range carriers {
		got := cover[c]
		switch {
		case got == nil || !got[1]:
			t.Errorf("no case places a %s marker under a region", c)
		case !got[0] && !strings.HasPrefix(c, "deleted "):
			t.Errorf("no case places a %s marker clear of the regions", c)
		}
	}
}

// TestMarkerOracleSeesInput checks that the oracle finds every marker in
// the unredacted input, so that a marker which remains in the output would
// be reported.  Text shown by hex strings and split TJ arrays is found only
// in the operands of the content streams.
func TestMarkerOracleSeesInput(t *testing.T) {
	for _, c := range markerCases() {
		t.Run(c.name, func(t *testing.T) {
			data, markers := markerDoc(t, c.choices)
			texts := fileTexts(t, data)
			leaked, _ := markerLeaks(texts, markers)
			n := 0
			for _, m := range markers {
				if m.under {
					n++
				}
				if !markerFound(texts, m.text) {
					t.Errorf("oracle misses the %s marker %s", m.carrier, m.text)
				}
			}
			if len(leaked) != n {
				t.Errorf("oracle reports %d of %d markers under a region", len(leaked), n)
			}
		})
	}
}

// FuzzMarkers checks the marker oracle for test documents built from
// arbitrary choice bytes.
func FuzzMarkers(f *testing.F) {
	for _, c := range markerCases() {
		f.Add(c.choices)
	}
	f.Fuzz(func(t *testing.T, choices []byte) {
		if _, err := checkMarkers(t, choices); errors.Is(err, ErrTooComplex) {
			t.Skip()
		} else if err != nil {
			t.Fatal(err)
		}
	})
}
