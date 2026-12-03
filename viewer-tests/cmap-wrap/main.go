// Copyright 2024 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"

	"golang.org/x/image/font/gofont/gomono"

	"seehuhn.de/go/postscript/cid"

	"seehuhn.de/go/sfnt"
	"seehuhn.de/go/sfnt/glyph"
	"seehuhn.de/go/sfnt/parser"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/document"
	"seehuhn.de/go/pdf/font"
	"seehuhn.de/go/pdf/font/charcode"
	"seehuhn.de/go/pdf/font/cmap"
	"seehuhn.de/go/pdf/font/dict"
	"seehuhn.de/go/pdf/font/glyphdata"
	"seehuhn.de/go/pdf/font/glyphdata/sfntglyphs"
	"seehuhn.de/go/pdf/font/standard"
	"seehuhn.de/go/pdf/graphics/color"
	"seehuhn.de/go/pdf/graphics/text"
)

const description = `
This file tests how CID values are allocated in ranges where more than just
the last byte differs between the first and last code.  Specifically, the
test font in this file uses two-byte codes, and the range from 0x3030 to
0x3232 is mapped to a range of CIDs starting at 34 (representing the character “A”).
The text shown consists of three rows, using codes
0x3030, 0x3031, 0x3032 for the top row,
0x3130, 0x3131, 0x3132 for the middle row, and
0x3230, 0x3231, 0x3232 for the bottom row.
The rows read ABC, DEF, GHI if each byte of the code varies independently,
and ABC, abc, def if the codes are counted as two-byte numbers.
`

func main() {
	err := createDocument("test.pdf")
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func createDocument(fname string) error {
	opts := &pdf.WriterOptions{
		HumanReadable: true,
	}
	page, err := document.CreateSinglePage(fname, document.A5r, pdf.V2_0, opts)
	if err != nil {
		return err
	}

	noteFont := font.Must(standard.TimesRoman.New())
	note := text.F{
		Font:  noteFont,
		Size:  10,
		Color: color.DeviceGray(0.1),
	}

	F, err := makeTestFont()
	if err != nil {
		return err
	}

	test := text.F{
		Font:  F,
		Size:  24,
		Color: color.DeviceRGB{0, 0, 0.7},
	}

	text.Show(page.Builder,
		text.M{X: 50, Y: 370},
		note,
		text.Wrap(360, description),
		test,
		text.NL,
		pdf.String{0x30, 0x30, 0x30, 0x31, 0x30, 0x32}, text.NL,
		pdf.String{0x31, 0x30, 0x31, 0x31, 0x31, 0x32}, text.NL,
		pdf.String{0x32, 0x30, 0x32, 0x31, 0x32, 0x32},
	)

	err = page.Close()
	if err != nil {
		return err
	}

	return nil
}

func makeTestFont() (font.Instance, error) {

	// the glyph shown for a code tells how the viewer read the range
	glyphs := map[cid.CID]rune{}
	for i, r := range "ABCDEFGHI" {
		// every byte varies independently: CID 34 + 3*row + column
		glyphs[cid.CID(34+i)] = r
	}
	for i, r := range "abcdef" {
		// codes counted as two-byte numbers: CID 34 + 256*row + column
		row, col := 1+i/3, i%3
		glyphs[cid.CID(34+256*row+col)] = r
	}

	numCID := 34 + 2*256 + 3
	cidToGID := make([]glyph.ID, numCID)
	width := map[cid.CID]float64{}

	// Create a TrueType font with the required subset of glyphs.
	origFont, err := sfnt.Read(bytes.NewReader(gomono.TTF), parser.NewBudget(int64(len(gomono.TTF))))
	if err != nil {
		return nil, err
	}
	cmapTable, err := origFont.CMapTable.GetBest()
	if err != nil {
		return nil, err
	}
	var subsetGlyphs []glyph.ID
	// CID 0 = .notdef
	cidToGID[0] = glyph.ID(len(subsetGlyphs))
	subsetGlyphs = append(subsetGlyphs, 0)
	width[0] = math.Round(origFont.GlyphWidthPDF(0))
	for _, cid := range slices.Sorted(maps.Keys(glyphs)) {
		origGID := cmapTable.Lookup(glyphs[cid])
		cidToGID[cid] = glyph.ID(len(subsetGlyphs))
		width[cid] = math.Round(origFont.GlyphWidthPDF(origGID))
		subsetGlyphs = append(subsetGlyphs, origGID)
	}
	// measured before the cmap is removed
	origCapHeight := origFont.CapHeightOrMeasured()
	origFont.CMapTable = nil
	origFont.Gdef = nil
	origFont.Gsub = nil
	origFont.Gpos = nil
	subsetFont, err := origFont.Subset(subsetGlyphs)
	if err != nil {
		return nil, err
	}

	// Create a PDF font dictionary for the font.
	qv := 1000 / float64(subsetFont.UnitsPerEm)
	ascent := math.Round(float64(subsetFont.Ascent) * qv)
	descent := math.Round(float64(subsetFont.Descent) * qv)
	capHeight := math.Round(float64(origCapHeight) * qv)

	ros := &cid.SystemInfo{
		Registry:   "Adobe",
		Ordering:   "Japan1",
		Supplement: 7,
	}
	fd := &font.Descriptor{
		FontName:     "ABCDEF+" + subsetFont.FontName,
		IsFixedPitch: subsetFont.IsFixedPitch(),
		IsSerif:      subsetFont.IsSerif,
		IsSymbolic:   false,
		IsScript:     subsetFont.IsScript,
		IsItalic:     subsetFont.IsItalic,
		IsAllCap:     true,
		IsSmallCap:   false,
		FontBBox:     subsetFont.FontBBoxPDF().Rounded(),
		ItalicAngle:  subsetFont.ItalicAngle,
		Ascent:       ascent,
		Descent:      descent,
		CapHeight:    capHeight,
		StemV:        0,
	}
	cmapFile := &cmap.File{
		Name:           "Test",
		ROS:            ros,
		CodeSpaceRange: charcode.UCS2,
		CIDRanges: []cmap.Range{
			{
				First: []byte{0x30, 0x30},
				Last:  []byte{0x32, 0x32},
				Value: 34, // 'A'
			},
		},
	}
	dict := &dict.CIDFontType2{
		PostScriptName:  subsetFont.FontName,
		SubsetTag:       "ABCDEF",
		Descriptor:      fd,
		ROS:             ros,
		CMap:            cmapFile,
		Width:           dict.CIDMetricsFromMap(width),
		DefaultWidth:    width[0],
		DefaultVMetrics: dict.DefaultVMetricsDefault,
		CIDToGID:        cidToGID,
		FontFile:        sfntglyphs.ToStream(subsetFont, glyphdata.TrueType),
	}

	return dict.MakeFont(), nil
}
