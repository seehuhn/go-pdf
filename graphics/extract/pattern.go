// Copyright 2025 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package extract

import (
	"io"
	"math"

	"seehuhn.de/go/geom/matrix"
	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/graphics/color"
	"seehuhn.de/go/pdf/graphics/content"
	"seehuhn.de/go/pdf/graphics/pattern"
	"seehuhn.de/go/pdf/graphics/shading"
)

// Pattern extracts a pattern from a PDF file and returns a color.Pattern.
func Pattern(c pdf.Cursor, obj pdf.Object, isDirect bool) (color.Pattern, error) {

	// resolve references
	resolved, err := c.Resolve(obj)
	if err != nil {
		return nil, err
	} else if resolved == nil {
		return nil, pdf.Error("missing pattern object")
	}

	// extract dict (works for both Dict and Stream)
	var dict pdf.Dict
	switch resolved := resolved.(type) {
	case pdf.Dict:
		dict = resolved
	case *pdf.Stream:
		dict = resolved.Dict
	default:
		return nil, pdf.Error("pattern must be dictionary or stream")
	}

	// read PatternType (required)
	patternType, err := pdf.Optional(c.Integer(dict["PatternType"]))
	if err != nil {
		return nil, err
	}

	// dispatch based on type
	switch patternType {
	case 1:
		stream, ok := resolved.(*pdf.Stream)
		if !ok {
			return nil, pdf.Error("type 1 pattern must be a stream")
		}
		return extractType1(c, stream)
	case 2:
		return extractType2(c, dict, isDirect)
	default:
		return nil, pdf.Errorf("missing or unsupported PatternType %d", patternType)
	}
}

// extractType2 extracts a Type2 (shading) pattern from a PDF dictionary.
func extractType2(c pdf.Cursor, dict pdf.Dict, isDirect bool) (*pattern.Type2, error) {
	// extract required Shading
	shadingObj := dict["Shading"]
	if shadingObj == nil {
		return nil, pdf.Error("missing Shading entry in type 2 pattern")
	}

	sh, err := c.Decode(shadingObj, shading.Extract)
	if err != nil {
		return nil, err
	}

	pat := &pattern.Type2{
		Shading:   sh,
		SingleUse: isDirect,
	}

	// extract optional Matrix
	pat.Matrix, err = c.Matrix(dict["Matrix"])
	if pdf.IsMalformed(err) {
		pat.Matrix = matrix.Identity
	} else if err != nil {
		return nil, err
	}

	// extract optional ExtGState
	if extGState, err := c.DecodeOptional(dict["ExtGState"], ExtGState); err != nil {
		return nil, err
	} else {
		pat.ExtGState = extGState
	}

	return pat, nil
}

// extractType1 extracts a Type1 (tiling) pattern from a PDF stream.
func extractType1(c pdf.Cursor, stream *pdf.Stream) (*pattern.Type1, error) {
	dict := stream.Dict

	// extract required PaintType
	paintType, err := pdf.Optional(c.Integer(dict["PaintType"]))
	if err != nil {
		return nil, err
	}
	if paintType != 1 && paintType != 2 {
		return nil, pdf.Errorf("missing or invalid PaintType: %d (must be 1 or 2)", paintType)
	}

	// TilingType is required, but only selects how cell spacing is adjusted
	// to the device grid; a missing or invalid value is read as 1 (constant
	// spacing).
	tilingType, err := pdf.Optional(c.Integer(dict["TilingType"]))
	if err != nil {
		return nil, err
	}
	if tilingType < 1 || tilingType > 3 {
		tilingType = 1
	}

	// BBox, XStep and YStep (all required).  Each side of the cell can stand
	// in for the other: a missing or degenerate box falls back to a cell
	// matching the tiling step, and a missing step falls back to the
	// corresponding side of the box.  Only a pattern which gives neither is
	// unusable, since a zero step would tile forever.
	bbox, err := pdf.Optional(c.Rectangle(dict["BBox"]))
	if err != nil {
		return nil, err
	}
	if bbox != nil && (bbox.Dx() <= 0 || bbox.Dy() <= 0) {
		bbox = nil
	}

	xStep, err := pdf.Optional(c.Number(dict["XStep"]))
	if err != nil {
		return nil, err
	}
	yStep, err := pdf.Optional(c.Number(dict["YStep"]))
	if err != nil {
		return nil, err
	}
	if bbox != nil {
		if xStep == 0 {
			xStep = bbox.Dx()
		}
		if yStep == 0 {
			yStep = bbox.Dy()
		}
	}
	if xStep == 0 || yStep == 0 {
		return nil, pdf.Error("pattern has neither BBox nor tiling step")
	}
	if bbox == nil {
		bbox = &pdf.Rectangle{URx: math.Abs(xStep), URy: math.Abs(yStep)}
	}

	pat := &pattern.Type1{
		TilingType: int(tilingType),
		BBox:       *bbox,
		XStep:      xStep,
		YStep:      yStep,
		Color:      paintType == 1,
	}

	// extract optional Matrix
	pat.Matrix, err = c.Matrix(dict["Matrix"])
	if pdf.IsMalformed(err) {
		pat.Matrix = matrix.Identity
	} else if err != nil {
		return nil, err
	}

	// extract resources (required)
	pat.Res = &content.Resources{FontFallback: StandardFontFallback}
	if resObj := dict["Resources"]; resObj != nil {
		res, err := c.Decode(resObj, Resources)
		if err != nil {
			return nil, err
		}
		if res != nil {
			pat.Res = res
		}
	}

	// store a reader factory closure so each iteration re-opens the PDF stream
	stm := stream // capture for closure
	pat.Content = content.NewScanner(
		func() (io.ReadCloser, error) {
			return c.StreamReader(stm)
		},
	)

	return pat, nil
}
