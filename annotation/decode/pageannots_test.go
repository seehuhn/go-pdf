// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package decode

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/acroform"
	"seehuhn.de/go/pdf/annotation"
	"seehuhn.de/go/pdf/internal/debug/memfile"
)

// pageAnnotRect is the rectangle shared by the annotations in these tests.
var pageAnnotRect = pdf.Array{
	pdf.Integer(10), pdf.Integer(10), pdf.Integer(50), pdf.Integer(50),
}

// TestPageAnnotationsIRTRepair checks the page-scoped IRT repair: a reply
// whose target is an annotation on the same page keeps its InReplyTo entry,
// while one whose target is not (table 172 requires both on the same page)
// has the entry cleared and reads as an ordinary annotation.
func TestPageAnnotationsIRTRepair(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)

	parent := w.Alloc()
	w.Put(parent, pdf.Dict{
		"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Text"),
		"Rect": pageAnnotRect,
	})
	reply := w.Alloc()
	w.Put(reply, pdf.Dict{
		"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Text"),
		"Rect": pageAnnotRect, "IRT": parent,
	})
	// the target exists as an object but is not in the /Annots array
	stray := w.Alloc()
	w.Put(stray, pdf.Dict{
		"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Text"),
		"Rect": pageAnnotRect,
	})
	dangling := w.Alloc()
	w.Put(dangling, pdf.Dict{
		"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Text"),
		"Rect": pageAnnotRect, "IRT": stray,
	})

	c := pdf.NewCursor(w)
	refs, annots, err := PageAnnotations(c, pdf.Array{parent, reply, dangling})
	if err != nil {
		t.Fatal(err)
	}
	if len(annots) != 3 || len(refs) != 3 {
		t.Fatalf("got %d annotations and %d refs, want 3 and 3", len(annots), len(refs))
	}

	if got := annots[1].(*annotation.Text).InReplyTo; got != parent {
		t.Errorf("on-page reply: InReplyTo = %v, want %v", got, parent)
	}
	if got := annots[2].(*annotation.Text).InReplyTo; got != 0 {
		t.Errorf("dangling reply: InReplyTo = %v, want 0", got)
	}
}

// TestPageAnnotationsReplyCycle checks that following the IRT entries from any
// annotation comes to an end, even where the file has them form cycles, that
// each cycle loses only one of its links, and that a reply to a member of a
// cycle keeps its link.
func TestPageAnnotationsReplyCycle(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)

	refs := make([]pdf.Reference, 7)
	for i := range refs {
		refs[i] = w.Alloc()
	}
	irt := []int{
		1, 0, // two annotations replying to each other
		2,       // a reply to itself
		5, 3, 4, // a cycle of three
		4, // a reply to a member of the cycle
	}
	var arr pdf.Array
	for i, target := range irt {
		w.Put(refs[i], pdf.Dict{
			"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Text"),
			"Rect": pageAnnotRect, "IRT": refs[target],
		})
		arr = append(arr, refs[i])
	}

	_, annots, err := PageAnnotations(pdf.NewCursor(w), arr)
	if err != nil {
		t.Fatal(err)
	}
	if len(annots) != len(refs) {
		t.Fatalf("got %d annotations, want %d", len(annots), len(refs))
	}

	target := map[pdf.Reference]pdf.Reference{}
	for i, a := range annots {
		target[refs[i]] = a.(*annotation.Text).InReplyTo
	}
	for _, start := range refs {
		steps := 0
		for ref := start; ref != 0 && steps <= len(refs); ref = target[ref] {
			steps++
		}
		if steps > len(refs) {
			t.Errorf("the replies starting at %s form a cycle", start)
		}
	}
	for _, cycle := range [][]pdf.Reference{refs[0:2], refs[2:3], refs[3:6]} {
		cleared := 0
		for _, ref := range cycle {
			if target[ref] == 0 {
				cleared++
			}
		}
		if cleared != 1 {
			t.Errorf("cycle %v: %d links cleared, want 1", cycle, cleared)
		}
	}
	if got := target[refs[6]]; got != refs[4] {
		t.Errorf("reply from outside the cycle: InReplyTo = %v, want %v", got, refs[4])
	}
}

// TestPageAnnotationsRepairRoundTrip checks that an annotation whose IRT entry
// is cleared can be written, and reads back unchanged, where the file also
// gives entries which are only valid together with IRT.
func TestPageAnnotationsRepairRoundTrip(t *testing.T) {
	extra := map[string]pdf.Dict{
		"state": {
			"T": pdf.Text("reviewer"), "StateModel": pdf.Text("Review"),
			"State": pdf.Text("Accepted"),
		},
		"reply": {"RT": pdf.Name("R")},
		"group": {"RT": pdf.Name("Group")},
	}
	for name, entries := range extra {
		for _, target := range []string{"self", "off-page"} {
			t.Run(name+"/"+target, func(t *testing.T) {
				w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)
				ref := w.Alloc()
				irt := ref
				if target == "off-page" {
					irt = w.Alloc()
				}
				dict := pdf.Dict{
					"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Text"),
					"Rect": pageAnnotRect, "IRT": irt,
				}
				maps.Copy(dict, entries)
				if err := w.Put(ref, dict); err != nil {
					t.Fatal(err)
				}

				_, annots, err := PageAnnotations(pdf.NewCursor(w), pdf.Array{ref})
				if err != nil {
					t.Fatal(err)
				}
				if len(annots) != 1 {
					t.Fatalf("got %d annotations, want 1", len(annots))
				}
				roundTripFile(t, pdf.V1_7, annots[0])
			})
		}
	}
}

// TestPageAnnotationsSkip checks that array entries which are not indirect
// references, and entries which do not decode to an annotation, are skipped,
// and that the returned slices stay aligned.
func TestPageAnnotationsSkip(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)

	a := w.Alloc()
	w.Put(a, pdf.Dict{
		"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Text"),
		"Rect": pageAnnotRect,
	})
	// an annotation written directly into the array; the spec requires
	// indirect references, and the page decoder has always skipped these
	direct := pdf.Dict{
		"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Text"),
		"Rect": pageAnnotRect,
	}
	// a reference to something that is no annotation at all
	bogus := w.Alloc()
	w.Put(bogus, pdf.Integer(7))
	b := w.Alloc()
	w.Put(b, pdf.Dict{
		"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Square"),
		"Rect": pageAnnotRect,
	})

	c := pdf.NewCursor(w)
	refs, annots, err := PageAnnotations(c, pdf.Array{a, direct, bogus, b})
	if err != nil {
		t.Fatal(err)
	}
	if len(annots) != 2 {
		t.Fatalf("got %d annotations, want 2", len(annots))
	}
	if refs[0] != a || refs[1] != b {
		t.Errorf("refs = %v, want [%v %v]", refs, a, b)
	}
	if _, ok := annots[0].(*annotation.Text); !ok {
		t.Errorf("annots[0] is %T, want *annotation.Text", annots[0])
	}
	if _, ok := annots[1].(*annotation.Square); !ok {
		t.Errorf("annots[1] is %T, want *annotation.Square", annots[1])
	}
}

// TestPageAnnotationsRepeated checks an array which lists annotations several
// times, under the same or under different references, together with malformed
// entries and broken replies.  Each annotation is returned once, every reply
// is to one of the annotations returned, and every chain of replies ends.
func TestPageAnnotationsRepeated(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)

	put := func(ref pdf.Reference, obj pdf.Object) {
		t.Helper()
		if err := w.Put(ref, obj); err != nil {
			t.Fatal(err)
		}
	}
	text := func(ref, irt pdf.Reference) {
		t.Helper()
		dict := pdf.Dict{
			"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Text"),
			"Rect": pageAnnotRect,
		}
		if irt != 0 {
			dict["IRT"] = irt
		}
		put(ref, dict)
	}

	parent, parentAlias, reply := w.Alloc(), w.Alloc(), w.Alloc()
	text(parent, 0)
	put(parentAlias, parent)
	text(reply, parentAlias)

	// two annotations replying to each other
	left, leftAlias, right := w.Alloc(), w.Alloc(), w.Alloc()
	text(left, right)
	put(leftAlias, left)
	text(right, left)

	stray, dangling := w.Alloc(), w.Alloc()
	text(stray, 0)
	text(dangling, stray)

	bad := w.Alloc()
	put(bad, pdf.Integer(7))

	c := pdf.NewCursor(w)
	refs, annots, err := PageAnnotations(c, pdf.Array{
		bad, parent, reply, parentAlias, bad, leftAlias, right, left,
		parent, dangling, reply, bad,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []pdf.Reference{parent, reply, leftAlias, right, dangling}
	if !slices.Equal(refs, want) {
		t.Fatalf("refs = %v, want %v", refs, want)
	}
	if len(annots) != len(refs) {
		t.Fatalf("got %d annotations for %d references", len(annots), len(refs))
	}

	target := make(map[pdf.Reference]pdf.Reference)
	for i, a := range annots {
		if slices.Contains(annots[:i], a) {
			t.Errorf("annotation %s is returned more than once", refs[i])
		}
		if b, err := c.Decode(refs[i], Annotation); err != nil || a != b {
			t.Errorf("annots[%d] was not read from refs[%d]", i, i)
		}
		irt := a.(*annotation.Text).InReplyTo
		if irt != 0 && !slices.Contains(refs, irt) {
			t.Errorf("annotation %s replies to %s, which is not returned", refs[i], irt)
		}
		target[refs[i]] = irt
	}
	for _, start := range refs {
		steps := 0
		for ref := start; ref != 0 && steps <= len(refs); ref = target[ref] {
			steps++
		}
		if steps > len(refs) {
			t.Errorf("the replies starting at %s form a cycle", start)
		}
	}
	if got := target[reply]; got != parent {
		t.Errorf("valid reply: InReplyTo = %v, want %v", got, parent)
	}
}

// TestPageAnnotationsReadError checks that an I/O error while decoding an
// annotation fails the whole read, while an annotation with a malformed
// sound is skipped.
func TestPageAnnotationsReadError(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)

	// a sound without the required /R
	snd := w.Alloc()
	stm, err := w.OpenStream(snd, pdf.Dict{"Type": pdf.Name("Sound")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stm.Write([]byte{0x80, 0x80}); err != nil {
		t.Fatal(err)
	}
	if err := stm.Close(); err != nil {
		t.Fatal(err)
	}
	badSound := w.Alloc()
	w.Put(badSound, pdf.Dict{
		"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Sound"),
		"Rect": pageAnnotRect, "Sound": snd,
	})

	unreadable := w.Alloc()
	w.Put(unreadable, pdf.Text("note"))
	text := w.Alloc()
	w.Put(text, pdf.Dict{
		"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Text"),
		"Rect": pageAnnotRect, "Contents": unreadable,
	})

	c := pdf.NewCursor(w)
	refs, _, err := PageAnnotations(c, pdf.Array{badSound, text})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0] != text {
		t.Errorf("refs = %v, want [%v]", refs, text)
	}

	c = pdf.CursorAt(pdf.NewExtractor(failingGetter{Getter: w, bad: unreadable}), nil)
	_, _, err = PageAnnotations(c, pdf.Array{badSound, text})
	if !pdf.IsReadError(err) {
		t.Errorf("got %v, want read error", err)
	}
}

// failingGetter wraps a [pdf.Getter] and fails to read the object bad with
// an I/O error, which is not a sign of a malformed file.
type failingGetter struct {
	pdf.Getter
	bad pdf.Reference
}

func (g failingGetter) Get(ref pdf.Reference, canObjStm bool) (pdf.Native, error) {
	if ref == g.bad {
		return nil, errors.New("I/O error")
	}
	return g.Getter.Get(ref, canObjStm)
}

// TestPageAnnotationsLinksWidgets checks that reading a page's annotations
// links each widget to its form field, in the layout where the field and the
// widget are separate objects.  The value of such a field is stored in the
// field dictionary, so a consumer holding only the widget would not see it.
func TestPageAnnotationsLinksWidgets(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)

	fieldRef := w.Alloc()
	widgetRef := w.Alloc()
	w.Put(fieldRef, pdf.Dict{
		"FT": pdf.Name("Tx"), "T": pdf.Text("split"),
		"V":    pdf.Text("hello"),
		"Kids": pdf.Array{widgetRef},
	})
	w.Put(widgetRef, pdf.Dict{
		"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Widget"),
		"Rect": pageAnnotRect, "Parent": fieldRef,
	})
	formRef := w.Alloc()
	w.Put(formRef, pdf.Dict{"Fields": pdf.Array{fieldRef}})
	w.GetMeta().Catalog.AcroForm = formRef

	c := pdf.NewCursor(w)
	_, annots, err := PageAnnotations(c, pdf.Array{widgetRef})
	if err != nil {
		t.Fatal(err)
	}
	if len(annots) != 1 {
		t.Fatalf("got %d annotations, want 1", len(annots))
	}
	wa, ok := annots[0].(*annotation.Widget)
	if !ok {
		t.Fatalf("annots[0] is %T, want *annotation.Widget", annots[0])
	}
	f, ok := wa.Field.(*acroform.TextField)
	if !ok {
		t.Fatalf("widget field is %T, want *acroform.TextField", wa.Field)
	}
	if f.Text == nil || f.Text.Value.String() != "hello" {
		t.Errorf("field value = %v, want %q", f.Text, "hello")
	}
}

// TestAnnotationReadsFormFirst checks that decoding a widget on its own reads
// the interactive form first, so that the form's repairs apply to the widget's
// field. Two merged fields share a fully qualified name with different values;
// after the repair both carry the first value and the form can be written.
func TestAnnotationReadsFormFirst(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)

	var refs pdf.Array
	for _, v := range []string{"first", "second"} {
		ref := w.Alloc()
		w.Put(ref, pdf.Dict{
			"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Widget"),
			"Rect": pageAnnotRect,
			"FT":   pdf.Name("Tx"), "T": pdf.Text("a"),
			"V": pdf.Text(v), "DA": pdf.String("/Helv 0 Tf"),
		})
		refs = append(refs, ref)
	}
	formRef := w.Alloc()
	w.Put(formRef, pdf.Dict{"Fields": refs})
	w.GetMeta().Catalog.AcroForm = formRef

	x := pdf.NewExtractor(w)
	for _, ref := range refs {
		a, err := pdf.CursorAt(x, nil).Decode(ref, Annotation)
		if err != nil {
			t.Fatal(err)
		}
		wa, ok := a.(*annotation.Widget)
		if !ok {
			t.Fatalf("annotation is %T, want *annotation.Widget", a)
		}
		f, ok := wa.Field.(*acroform.TextField)
		if !ok {
			t.Fatalf("widget field is %T, want *acroform.TextField", wa.Field)
		}
		if f.Text == nil || f.Text.Value.String() != "first" {
			t.Errorf("field value = %v, want %q", f.Text, "first")
		}
	}

	idx, err := DocumentForm(x)
	if err != nil {
		t.Fatal(err)
	}
	roundTripForm(t, pdf.V1_7, idx.Form)
}

// A widget dictionary carrying field entries, in a document without a form,
// has no field, but it is still an annotation and gets the appearance
// repairs.
func TestDecodeUnnamedMergedWidgetAppearance(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V2_0, nil)
	ref := w.Alloc()
	if err := w.Put(ref, pdf.Dict{
		"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Widget"),
		"Rect": pageAnnotRect,
		"FT":   pdf.Name("Tx"), "DA": pdf.String("/Helv 0 Tf"),
	}); err != nil {
		t.Fatal(err)
	}

	x := pdf.NewExtractor(w)
	a, err := pdf.CursorAt(x, nil).Decode(ref, Annotation)
	if err != nil {
		t.Fatal(err)
	}
	wa, ok := a.(*annotation.Widget)
	if !ok {
		t.Fatalf("annotation is %T, want *annotation.Widget", a)
	}
	if wa.Field != nil {
		t.Errorf("widget has field %T, want nil", wa.Field)
	}
	if wa.Appearance == nil {
		t.Error("missing appearance was not repaired")
	}
}

// A widget given as a direct dictionary is decoded as itself, not as the
// object enclosing it.
func TestAnnotationDirectWidget(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	widget := pdf.Dict{
		"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Widget"),
		"Rect": pageAnnotRect,
		"FT":   pdf.Name("Tx"), "T": pdf.Text("a"),
		"DA": pdf.String("/Helv 0 Tf"),
	}
	pageRef := w.Alloc()
	if err := w.Put(pageRef, pdf.Dict{
		"Type": pdf.Name("Page"), "Annots": pdf.Array{widget},
	}); err != nil {
		t.Fatal(err)
	}

	x := pdf.NewExtractor(w)
	first := func(c pdf.Cursor, obj pdf.Object, _ bool) (annotation.Annotation, error) {
		dict, err := c.Dict(obj)
		if err != nil {
			return nil, err
		}
		annots, err := c.Array(dict["Annots"])
		if err != nil {
			return nil, err
		}
		return c.Decode(annots[0], Annotation)
	}
	a, err := pdf.CursorAt(x, nil).Decode(pageRef, first)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.(*annotation.Widget); !ok {
		t.Fatalf("annotation is %T, want *annotation.Widget", a)
	}
}
