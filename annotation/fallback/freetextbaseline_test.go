// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package fallback

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"

	"seehuhn.de/go/geom/rect"
	"seehuhn.de/go/membudget"
	"seehuhn.de/go/postscript/type1/names"
	"seehuhn.de/go/sfnt"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/annotation"
	"seehuhn.de/go/pdf/font/loader"
	"seehuhn.de/go/pdf/font/pdfenc"
	"seehuhn.de/go/pdf/font/standard"
)

// TestFreeTextGlyphsInsideClip checks that no glyph of the first or the last
// line of a text box is cut off by the rectangle the text is clipped to.
//
// The fonts are not embedded, so a reader may draw the text with a substitute
// whose glyphs are taller than those the metrics describe.  The test checks
// the glyph boxes from the metrics as well as the outlines of the bundled font
// which stands in for the standard font.
func TestFreeTextGlyphsInsideClip(t *testing.T) {
	for _, tc := range []struct {
		name        string
		font        standard.Font
		intent      pdf.Name
		borderWidth float64
	}{
		{"text box", standard.Helvetica, "", 1},
		{"typewriter", standard.Courier, annotation.FreeTextIntentTypeWriter, 0},
	} {
		substitute := loadSubstitute(t, tc.font)
		for _, size := range []float64{8, 12, 30} {
			for _, numLines := range []int{1, 3} {
				name := fmt.Sprintf("%s/%g/%d", tc.name, size, numLines)
				t.Run(name, func(t *testing.T) {
					g := newGen(t, pdf.V2_0)

					a := &annotation.FreeText{
						Contents:          pdf.Text(strings.Repeat("x\n", numLines-1) + "x"),
						DefaultAppearance: fmt.Sprintf("/F %g Tf 0 0 0 rg", size),
						Intent:            tc.intent,
					}
					if tc.borderWidth > 0 {
						a.Border = &annotation.Border{Width: tc.borderWidth}
					}

					// the box a viewer lays the lines out in: one line height
					// per line, plus the border and the padding on both sides
					F := g.freeTextFont(a)
					if got := F.PostScriptName(); got != string(tc.font) {
						t.Fatalf("text is set in %s, want %s", got, tc.font)
					}
					lineHeight := pdf.Round(F.GetGeometry().Leading*size, 2)
					inset := tc.borderWidth + freeTextPadding
					height := float64(numLines)*lineHeight + 2*inset
					a.Rect = pdf.Rectangle{LLx: 0, LLy: 0, URx: 180, URy: height}

					if err := g.AddAppearance(a); err != nil {
						t.Fatal(err)
					}
					body := appearanceContent(t, a)

					bottom, top := clipRangeOf(t, body)
					baselines := baselinesOf(t, body)
					if len(baselines) != numLines {
						t.Fatalf("got %d lines, want %d", len(baselines), numLines)
					}
					above := (top - baselines[0]) / size
					below := (baselines[numLines-1] - bottom) / size

					metrics := make(map[rune]rect.Rect)
					for r := range latinChars {
						for _, glyph := range F.Layout(nil, 1, string(r)).Seq {
							metrics[r] = F.GetGeometry().GlyphExtents[glyph.GID]
						}
					}
					checkInside(t, "metrics", metrics, above, below)
					checkInside(t, "outlines", substitute, above, below)
				})
			}
		}
	}
}

// checkInside reports the tallest and the deepest glyph, where these reach
// further than the given distances above and below the baseline.
func checkInside(t *testing.T, what string, boxes map[rune]rect.Rect, above, below float64) {
	t.Helper()

	var highest, lowest rune
	for r, box := range boxes {
		if box.URy > boxes[highest].URy {
			highest = r
		}
		if box.LLy < boxes[lowest].LLy {
			lowest = r
		}
	}
	if y := boxes[highest].URy; y > above {
		t.Errorf("%s: %q reaches %.3f em above the baseline, clipped at %.3f",
			what, highest, y, above)
	}
	if y := -boxes[lowest].LLy; y > below {
		t.Errorf("%s: %q reaches %.3f em below the baseline, clipped at %.3f",
			what, lowest, y, below)
	}
}

// latinChars iterates over the characters of the standard Latin character set,
// which all the standard text fonts cover.
func latinChars(yield func(rune) bool) {
	for name := range pdfenc.StandardLatin.Has {
		for _, r := range names.ToUnicode(name, "") {
			if !yield(r) {
				return
			}
		}
	}
}

// loadSubstitute returns the glyph boxes, for a font size of 1, of the bundled
// font which is drawn in place of the given standard font.
func loadSubstitute(t *testing.T, f standard.Font) map[rune]rect.Rect {
	t.Helper()

	r, err := loader.NewFontLoader().Open(string(f), loader.FontTypeSfnt)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	info, err := sfnt.Read(r, membudget.New(64<<20))
	if err != nil {
		t.Fatal(err)
	}
	lookup, err := info.CMapTable.GetBest()
	if err != nil {
		t.Fatal(err)
	}

	res := make(map[rune]rect.Rect)
	for r := range latinChars {
		if gid := lookup.Lookup(r); gid != 0 {
			box := info.Outlines.GlyphBBoxPDF(info.FontMatrix, gid)
			box.Scale(0.001)
			res[r] = box
		}
	}
	if len(res) == 0 {
		t.Fatal("the substitute font covers no characters")
	}
	return res
}

// TestFreeTextFirstBaseline pins how far below the top of the content area the
// generator places the first baseline.
//
// A viewer which lays the same text out has to put its first baseline in the
// same place, and holds the leading and [freeTextBaseline] as constants of its
// own.  This test is what those constants are copied from: a change here has to
// be carried over to them.
func TestFreeTextFirstBaseline(t *testing.T) {
	const size = 100

	for _, intent := range []pdf.Name{"", annotation.FreeTextIntentTypeWriter} {
		g := newGen(t, pdf.V2_0)
		a := &annotation.FreeText{
			Rect:              pdf.Rectangle{LLx: 0, LLy: 0, URx: 180, URy: 200},
			Contents:          pdf.Text("x"),
			DefaultAppearance: fmt.Sprintf("/F %d Tf 0 0 0 rg", size),
			Intent:            intent,
		}
		if err := g.AddAppearance(a); err != nil {
			t.Fatal(err)
		}
		body := appearanceContent(t, a)
		_, top := clipRangeOf(t, body)

		const want = 0.78 * 1.2 * size
		if got := top - baselinesOf(t, body)[0]; math.Abs(got-want) > 1e-6 {
			t.Errorf("intent %q: first baseline %g below the top, want %g", intent, got, want)
		}
	}
}

// TestFreeTextCoordinatesRounded checks that the border, the clip rectangle and
// the text position are written with few decimal places, where the coordinates
// of the annotation are not integers.
func TestFreeTextCoordinatesRounded(t *testing.T) {
	g := newGen(t, pdf.V2_0)
	a := &annotation.FreeText{
		Rect:              pdf.Rectangle{LLx: 10.1, LLy: 20.2, URx: 190.3, URy: 100.1},
		Contents:          pdf.Text("x\ny"),
		DefaultAppearance: "/F 12 Tf 0 0 0 rg",
		Border:            &annotation.Border{Width: 0.7},
	}
	if err := g.AddAppearance(a); err != nil {
		t.Fatal(err)
	}

	checked := 0
	for line := range strings.SplitSeq(appearanceContent(t, a), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[len(fields)-1] {
		case "re", "Td", "TD":
			checked++
		default:
			continue
		}
		for _, arg := range fields[:len(fields)-1] {
			if _, frac, _ := strings.Cut(arg, "."); len(frac) > 4 {
				t.Errorf("unrounded number in %q", line)
			}
		}
	}
	if checked == 0 {
		t.Error("the appearance contains no coordinates")
	}
}

// clipRangeOf returns the y coordinates of the bottom and the top edge of the
// rectangle the appearance clips its text to.
func clipRangeOf(t *testing.T, content string) (bottom, top float64) {
	t.Helper()

	var last []string
	for line := range strings.SplitSeq(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 1 && fields[0] == "W" && len(last) == 5 {
			y, err := strconv.ParseFloat(last[1], 64)
			if err != nil {
				t.Fatal(err)
			}
			h, err := strconv.ParseFloat(last[3], 64)
			if err != nil {
				t.Fatal(err)
			}
			return y, y + h
		}
		if len(fields) == 5 && fields[4] == "re" {
			last = fields
		} else {
			last = nil
		}
	}
	t.Fatal("the appearance clips to nothing")
	return 0, 0
}

// baselinesOf returns the y coordinates of the text lines' baselines, summed
// from the Td, TD and T* operators that step from one to the next.
func baselinesOf(t *testing.T, content string) []float64 {
	t.Helper()

	var ys []float64
	y, step := 0.0, 0.0
	for line := range strings.SplitSeq(content, "\n") {
		fields := strings.Fields(line)
		switch {
		case len(fields) == 3 && (fields[2] == "Td" || fields[2] == "TD"):
			dy, err := strconv.ParseFloat(fields[1], 64)
			if err != nil {
				t.Fatal(err)
			}
			y += dy
			if fields[2] == "TD" {
				step = dy
			}
		case len(fields) == 1 && fields[0] == "T*":
			y += step
		default:
			continue
		}
		ys = append(ys, y)
	}
	if len(ys) == 0 {
		t.Fatal("the appearance draws no text")
	}
	return ys
}
