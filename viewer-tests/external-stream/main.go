// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

// Command external-stream generates a PDF file which tests whether a viewer
// loads stream data from an external file.
//
// A stream dictionary may have an /F entry, a file specification which
// replaces the data of the stream by the contents of a file.  The filters
// for that file are given by /FFilter and /FDecodeParms.  The page shows
// four boxes, each with an image of a tick whose data is stored in a
// different place.  A box is ticked if the viewer supports the way in which
// the image is stored.  Pages 2 to 4 repeat the boxes which depend on /F one
// at a time, for viewers which stop drawing a page at the first error.
//
// Next to test.pdf, the program writes the two external files image.bin and
// image-flate.bin.
package main

import (
	"fmt"
	"io"
	"math"
	"os"

	"seehuhn.de/go/geom/matrix"
	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/document"
	"seehuhn.de/go/pdf/file"
	"seehuhn.de/go/pdf/font"
	"seehuhn.de/go/pdf/font/standard"
	"seehuhn.de/go/pdf/graphics"
	"seehuhn.de/go/pdf/graphics/color"
	"seehuhn.de/go/pdf/graphics/image"
	"seehuhn.de/go/pdf/graphics/text"
)

const (
	imageDim = 32 // pixels

	pageWidth  = 595.0
	pageHeight = 842.0
	margin     = 50.0
	boxSize    = 34.0
	boxInset   = 3.0
	textIndent = boxSize + 14
	rowHeight  = 58.0

	rawFile   = "image.bin"
	flateFile = "image-flate.bin"
)

// version is the PDF version of the generated file.
const version = pdf.V1_7

func main() {
	if err := run("test.pdf"); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(filename string) error {
	pixels := makePixels()
	flate := []pdf.Filter{pdf.FilterFlate{}}

	if err := writeExternal(rawFile, pixels); err != nil {
		return err
	}
	if err := writeExternal(flateFile, pixels, flate...); err != nil {
		return err
	}

	embedded := &file.Specification{
		// no file of this name is written
		FileName: "embedded.bin",
		EmbeddedFiles: map[string]*file.Stream{
			"F": {WriteData: func(w io.Writer) error {
				_, err := w.Write(pixels)
				return err
			}},
		},
	}
	rows := []*row{
		{
			"1. Data in the PDF File",
			[]string{
				"The reference case.  This box is ticked in every viewer.",
			},
			newImage(&imageData{pixels: pixels}),
		},
		{
			"2. Data in an External File (/F)",
			[]string{
				"The stream names " + rawFile + " as the source of its data.",
				"A viewer may refuse to open external files for security",
				"reasons.",
			},
			newImage(&imageData{pixels: pixels, spec: &file.Specification{FileName: rawFile}}),
		},
		{
			"3. Compressed External File (/FFilter)",
			[]string{
				"The file " + flateFile + " is Flate-compressed.  If box 2",
				"is ticked and this box is empty or garbled, the viewer does",
				"not apply /FFilter.",
			},
			newImage(&imageData{pixels: pixels, spec: &file.Specification{FileName: flateFile}, filters: flate}),
		},
		{
			"4. Embedded File (/F with /EF)",
			[]string{
				"The file specification carries the data as an embedded file",
				"stream, so that no external file is needed.",
			},
			newImage(&imageData{pixels: pixels, spec: embedded}),
		},
	}

	paper := &pdf.Rectangle{URx: pageWidth, URy: pageHeight}
	doc, err := document.CreateMultiPage(filename, paper, version, nil)
	if err != nil {
		return err
	}

	// the overview of all boxes
	page := doc.AddPage()
	drawPage(page, rows,
		"Each row tests one way of storing the data of an image.  The",
		"image shows a tick: a ticked box means that the viewer",
		"supports the feature, and an empty box means that it does",
		"not.  Boxes 2 and 3 need the files "+rawFile+" and "+flateFile,
		"in the directory of this PDF file.  If the viewer reports an",
		"error on this page, see pages 2 to 4.",
	)
	if err := page.Close(); err != nil {
		return err
	}

	// one page for each box which depends on /F
	for i, r := range rows[1:] {
		page := doc.AddPage()
		drawPage(page, []*row{r},
			fmt.Sprintf("This page repeats box %d of page 1 on its own.", i+2),
			"A viewer may stop drawing a page at the first error, so that",
			"an empty box on page 1 can be caused by an earlier box.",
		)
		if err := page.Close(); err != nil {
			return err
		}
	}

	return doc.Close()
}

// row is one box of the test, with its description.
type row struct {
	heading string
	detail  []string
	img     *image.Dict
}

// newImage returns the image of a tick with the given data.
func newImage(data *imageData) *image.Dict {
	return &image.Dict{
		Width:            imageDim,
		Height:           imageDim,
		ColorSpace:       color.SpaceDeviceGray,
		BitsPerComponent: 1,
		Data:             data,
	}
}

// drawPage draws the title, the introduction and the given rows.  The images
// come last in the content stream, so that the text is drawn even if a
// viewer stops at an image it cannot load.
func drawPage(page *document.Page, rows []*row, intro ...string) {
	titleFont := font.Must(standard.HelveticaBold.New())
	bodyFont := font.Must(standard.Helvetica.New())
	title := text.F{Font: titleFont, Size: 14, Color: color.DeviceGray(0)}
	heading := text.F{Font: titleFont, Size: 10, Color: color.DeviceGray(0)}
	body := text.F{Font: bodyFont, Size: 10, Color: color.DeviceGray(0.1)}
	textWidth := pageWidth - 2*margin

	text.Show(page.Builder,
		text.M{X: margin, Y: pageHeight - margin - 14},
		title, "Stream Data in External Files",
	)
	text.Show(page.Builder,
		text.M{X: margin, Y: pageHeight - margin - 36},
		body, text.Wrap(textWidth, intro...),
	)

	page.SetLineWidth(0.75)
	page.SetStrokeColor(color.DeviceGray(0.3))

	top := pageHeight - margin - 100
	for i, r := range rows {
		yTop := top - float64(i)*rowHeight
		page.Rectangle(margin, yTop-boxSize, boxSize, boxSize)
		page.Stroke()
		text.Show(page.Builder,
			text.M{X: margin + textIndent, Y: yTop - 11},
			heading, r.heading,
			text.M{Y: -14},
			body, text.Wrap(textWidth-textIndent, r.detail...),
		)
	}

	size := boxSize - 2*boxInset
	for i, r := range rows {
		yTop := top - float64(i)*rowHeight
		page.PushGraphicsState()
		page.Transform(matrix.Matrix{size, 0, 0, size, margin + boxInset, yTop - boxSize + boxInset})
		page.DrawXObject(r.img)
		page.PopGraphicsState()
	}
}

// writeExternal writes data to the file name, encoded with the given
// filters.
func writeExternal(name string, data []byte, filters ...pdf.Filter) error {
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	w, err := pdf.NewFilterWriter(f, version, filters...)
	if err != nil {
		f.Close()
		return err
	}
	if _, err := w.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := w.Close(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// makePixels returns the rows of a 1-bit DeviceGray image of imageDim
// pixels in each direction, which shows a black tick on a white background
// (0 is black).
func makePixels() []byte {
	// the corners of the tick, with y pointing down
	const (
		ax, ay = 5.5, 16.5
		bx, by = 12.5, 24.5
		cx, cy = 26.5, 6.5

		halfWidth = 2.4
	)

	rowBytes := (imageDim + 7) / 8
	pixels := make([]byte, imageDim*rowBytes)
	for y := range imageDim {
		for x := range imageDim {
			px, py := float64(x)+0.5, float64(y)+0.5
			d := min(
				segmentDistance(px, py, ax, ay, bx, by),
				segmentDistance(px, py, bx, by, cx, cy),
			)
			if d > halfWidth {
				pixels[y*rowBytes+x/8] |= 0x80 >> (x % 8) // white
			}
		}
	}
	return pixels
}

// segmentDistance returns the distance of the point (px, py) from the line
// segment between (ax, ay) and (bx, by).
func segmentDistance(px, py, ax, ay, bx, by float64) float64 {
	dx, dy := bx-ax, by-ay
	t := ((px-ax)*dx + (py-ay)*dy) / (dx*dx + dy*dy)
	t = max(0, min(1, t))
	return math.Hypot(px-ax-t*dx, py-ay-t*dy)
}

// imageData is the data of an image.  If spec is nil, the pixels are stored
// in the image stream.  Otherwise the image stream has no data of its own,
// and takes the data from the file which spec describes, encoded with the
// given filters.
type imageData struct {
	pixels  []byte
	spec    *file.Specification
	filters []pdf.Filter
}

var _ graphics.ImageData = (*imageData)(nil)

// WriteStream implements [graphics.ImageData].
func (d *imageData) WriteStream(rm *pdf.EmbedHelper, ref pdf.Reference, dict pdf.Dict) error {
	if d.spec != nil {
		return pdf.PutExternalStream(rm, ref, dict, d.spec, d.filters...)
	}

	stm, err := rm.Out().OpenStream(ref, dict, pdf.FilterFlate{})
	if err != nil {
		return err
	}
	if _, err := stm.Write(d.pixels); err != nil {
		return err
	}
	return stm.Close()
}

// Pixels implements [graphics.ImageData].
func (d *imageData) Pixels() ([]byte, error) {
	return d.pixels, nil
}

// IsJPX implements [graphics.ImageData].
func (d *imageData) IsJPX() bool {
	return false
}
