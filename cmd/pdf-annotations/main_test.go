// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/internal/debug/memfile"
)

// listChain returns the lines printed for a page with n text annotations,
// where each annotation after the first replies to the one before it, and
// the page lists every annotation the given number of times.  The contents of
// the annotations are "note 0", "note 1", and so on.
func listChain(t *testing.T, n, copies int) []string {
	t.Helper()

	w, buf := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	put := func(ref pdf.Reference, obj pdf.Object) {
		t.Helper()
		if err := w.Put(ref, obj); err != nil {
			t.Fatal(err)
		}
	}

	var annots pdf.Array
	var prev pdf.Reference
	for i := range n {
		ref := w.Alloc()
		dict := pdf.Dict{
			"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Text"),
			"Rect":     &pdf.Rectangle{URx: 24, URy: 24},
			"Contents": pdf.Text(fmt.Sprintf("note %d", i)),
		}
		if prev != 0 {
			dict["IRT"] = prev
		}
		put(ref, dict)
		for range copies {
			annots = append(annots, ref)
		}
		prev = ref
	}

	pages, page := w.Alloc(), w.Alloc()
	put(page, pdf.Dict{
		"Type": pdf.Name("Page"), "Parent": pages,
		"MediaBox":  &pdf.Rectangle{URx: 100, URy: 100},
		"Resources": pdf.Dict{}, "Annots": annots,
	})
	put(pages, pdf.Dict{
		"Type": pdf.Name("Pages"), "Kids": pdf.Array{page}, "Count": pdf.Integer(1),
	})
	w.GetMeta().Catalog.Pages = pages
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	fname := filepath.Join(t.TempDir(), "test.pdf")
	if err := os.WriteFile(fname, buf.Data, 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := processFile(&out, fname); err != nil {
		t.Fatal(err)
	}
	return strings.Split(out.String(), "\n")
}

// checkNotes checks that each of the notes 0, ..., n-1 is printed once, and
// that the notes are printed in order.
func checkNotes(t *testing.T, lines []string, n int) {
	t.Helper()

	var got []string
	for _, line := range lines {
		if i := strings.Index(line, "note "); i >= 0 {
			got = append(got, line[i:])
		}
	}
	if len(got) != n {
		t.Fatalf("%d notes printed, want %d", len(got), n)
	}
	for i, note := range got {
		if want := fmt.Sprintf("note %d", i); note != want {
			t.Fatalf("got %q at position %d, want %q", note, i, want)
		}
	}
}

// TestRepeatedAnnotation checks that an annotation which a page lists more
// than once is printed once.
func TestRepeatedAnnotation(t *testing.T) {
	checkNotes(t, listChain(t, 8, 2), 8)
}

// TestLongReplyChain checks that all annotations of a long chain of replies
// are printed, and that the indentation stays bounded.
func TestLongReplyChain(t *testing.T) {
	const n = 1000
	lines := listChain(t, n, 1)
	checkNotes(t, lines, n)
	for _, line := range lines {
		if w := utf8.RuneCountInString(line); w > 200 {
			t.Fatalf("line with %d characters printed", w)
		}
	}
}
