// Copyright 2024 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf_test

import (
	"bytes"
	"errors"
	"runtime/debug"
	"testing"

	"github.com/google/go-cmp/cmp"
	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/internal/debug/memfile"
)

func TestCopyReference(t *testing.T) {
	// build a chain of references: c -> b -> a -> 42
	orig, _ := memfile.NewPDFWriter(t, pdf.V2_0, nil)
	a := orig.Alloc()
	err := orig.Put(a, pdf.Integer(42))
	if err != nil {
		t.Fatal(err)
	}
	b := orig.Alloc()
	err = orig.Put(b, a)
	if err != nil {
		t.Fatal(err)
	}
	c := orig.Alloc()
	err = orig.Put(c, b)
	if err != nil {
		t.Fatal(err)
	}

	// copy the chain
	dest, _ := memfile.NewPDFWriter(t, pdf.V2_0, nil)
	copier := pdf.NewCopier(dest, orig)
	copiedC, err := copier.CopyReference(c)
	if err != nil {
		t.Fatal(err)
	}

	// check that copied reference points to the correct object
	obj, err := dest.Get(copiedC, true)
	if err != nil {
		t.Fatal(err)
	}
	if obj != pdf.Integer(42) {
		t.Fatalf("expected 42, got %v", obj)
	}
}

// malformedGetter is a [pdf.Getter] whose every object is unreadable, as if
// the source file were corrupt.  It models a reference to an object whose
// body cannot be parsed.
type malformedGetter struct {
	meta *pdf.MetaInfo
}

func (g malformedGetter) GetMeta() *pdf.MetaInfo { return g.meta }

func (g malformedGetter) Get(ref pdf.Reference, canObjStm bool) (pdf.Native, error) {
	return nil, &pdf.MalformedFileError{Err: errors.New("unparsable object")}
}

// A reference to a malformed source object must copy as a reference to null
// (PDF 2.0, 7.3.10), not abort the whole copy.  This mirrors a corrupt PDF
// whose stream dict carries a stray indirect reference to an unparsable
// object.
func TestCopyReferenceMalformedBecomesNull(t *testing.T) {
	dest, _ := memfile.NewPDFWriter(t, pdf.V2_0, nil)
	src := malformedGetter{meta: dest.GetMeta()}
	copier := pdf.NewCopier(dest, src)

	badRef := pdf.NewReference(1, 0)
	in := pdf.Dict{"Junk": badRef, "Width": pdf.Integer(10)}
	out, err := copier.CopyDict(in)
	if err != nil {
		t.Fatalf("copy failed: %v", err)
	}

	if out["Width"] != pdf.Integer(10) {
		t.Errorf("Width = %v, want 10", out["Width"])
	}

	ref, ok := out["Junk"].(pdf.Reference)
	if !ok {
		t.Fatalf("Junk = %T, want Reference", out["Junk"])
	}
	val, err := dest.Get(ref, true)
	if err != nil {
		t.Fatal(err)
	}
	if val != nil {
		t.Errorf("resolved value = %v, want null", val)
	}
}

// A nil dictionary value is a PDF null, which is the same as an absent
// entry.  CopyDict must drop it rather than call methods on it.  Array
// elements keep their nulls, since arrays are positional.
func TestCopyNullValues(t *testing.T) {
	src, _ := memfile.NewPDFWriter(t, pdf.V2_0, nil)
	dest, _ := memfile.NewPDFWriter(t, pdf.V2_0, nil)
	copier := pdf.NewCopier(dest, src)

	in := pdf.Dict{
		"A": nil,
		"B": pdf.Integer(1),
		"C": pdf.Array{nil, pdf.Dict{"D": nil}},
	}
	out, err := copier.Copy(in)
	if err != nil {
		t.Fatal(err)
	}

	want := pdf.Dict{
		"B": pdf.Integer(1),
		"C": pdf.Array{nil, pdf.Dict{}},
	}
	if diff := cmp.Diff(want, out); diff != "" {
		t.Errorf("copy failed (-want +got):\n%s", diff)
	}
}

// A Copier whose source is the file being updated must pass references
// through unchanged: the objects already exist in the output file, and
// allocating fresh copies would duplicate them in the update.
func TestCopyReferenceSameFile(t *testing.T) {
	f, oldRef := newBaseFile(t, pdf.V2_0, nil)
	w, err := pdf.NewUpdater(f, int64(len(f.Data)), nil)
	if err != nil {
		t.Fatal(err)
	}
	before := len(f.Data)

	copier := pdf.NewCopier(w, w)
	got, err := copier.CopyReference(oldRef)
	if err != nil {
		t.Fatal(err)
	}
	if got != oldRef {
		t.Errorf("reference not passed through: got %v, want %v", got, oldRef)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(f.Data[before:], []byte("/old")); n != 0 {
		t.Errorf("source object copied into the update %d times", n)
	}
}

func TestCopyLongReferenceChain(t *testing.T) {
	// a deep chain must not exhaust the Go stack, which ends the process
	const n = 50000
	old := debug.SetMaxStack(4 << 20)
	t.Cleanup(func() { debug.SetMaxStack(old) })

	// build the chain without recursion: object i is [i+1], the last is 42
	orig, _ := memfile.NewPDFWriter(t, pdf.V2_0, nil)
	refs := make([]pdf.Reference, n)
	for i := range refs {
		refs[i] = orig.Alloc()
	}
	for i, ref := range refs {
		var obj pdf.Object = pdf.Integer(42)
		if i+1 < n {
			obj = pdf.Array{refs[i+1]}
		}
		if err := orig.Put(ref, obj); err != nil {
			t.Fatal(err)
		}
	}

	dest, _ := memfile.NewPDFWriter(t, pdf.V2_0, nil)
	copier := pdf.NewCopier(dest, orig)
	start, err := copier.CopyReference(refs[0])
	if err != nil {
		t.Fatal(err)
	}

	// walk to the far end of the copied chain
	var obj pdf.Native = start
	steps := 0
	for {
		ref, ok := obj.(pdf.Reference)
		if !ok {
			break
		}
		obj, err = dest.Get(ref, true)
		if err != nil {
			t.Fatal(err)
		}
		if arr, ok := obj.(pdf.Array); ok {
			if len(arr) != 1 {
				t.Fatalf("unexpected array length %d", len(arr))
			}
			obj = arr[0].(pdf.Native)
			steps++
		}
	}
	if steps != n-1 || obj != pdf.Integer(42) {
		t.Errorf("wrong chain end: %d steps, %v", steps, obj)
	}
}

// failingGetter is a [pdf.Getter] whose Get fails for the chosen references.
type failingGetter struct {
	pdf.Getter
	fail map[pdf.Reference]bool
}

func (g *failingGetter) Get(ref pdf.Reference, canObjStm bool) (pdf.Native, error) {
	if g.fail[ref] {
		return nil, errors.New("read failure")
	}
	return g.Getter.Get(ref, canObjStm)
}

// A source object which cannot be read makes the copy fail, also when it is
// reached only through other indirect objects.
func TestCopierReadError(t *testing.T) {
	src, _ := memfile.NewPDFWriter(t, pdf.V2_0, nil)
	outer, bad := src.Alloc(), src.Alloc()
	if err := src.Put(outer, pdf.Array{bad}); err != nil {
		t.Fatal(err)
	}
	if err := src.Put(bad, pdf.Integer(2)); err != nil {
		t.Fatal(err)
	}
	getter := &failingGetter{Getter: src, fail: map[pdf.Reference]bool{bad: true}}

	dest, _ := memfile.NewPDFWriter(t, pdf.V2_0, nil)
	copier := pdf.NewCopier(dest, getter)
	if _, err := copier.CopyDict(pdf.Dict{"A": outer}); err == nil {
		t.Error("copy of unreadable object succeeded")
	}
}
