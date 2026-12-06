// Copyright 2024 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package color

import (
	"bytes"
	"errors"
	"fmt"
	gocolor "image/color"
	"math"
	"slices"

	"seehuhn.de/go/icc"
	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/function"
	"seehuhn.de/go/pdf/internal/limits"
)

// Space represents a PDF color space which can be embedded in a PDF file.
//
// This interface extends Go's standard [gocolor.Model] interface, allowing
// PDF color spaces to be used with Go's image package.
//
// To extract a color space from a PDF file, use
// [seehuhn.de/go/pdf/graphics/extract.ColorSpace].
type Space interface {
	// Family returns the family of the color space.
	Family() pdf.Name

	// Channels returns the dimensionality of the color space.
	// This returns 0 for colored tiling patterns and shading patterns.
	Channels() int

	// ComponentRange returns the value range of component i, which must be
	// less than Channels().  The component takes values in [lo, hi].
	ComponentRange(i int) (lo, hi float64)

	// Default returns the default color of the color space.
	Default() Color

	// ToXYZ converts component values to CIE XYZ tristimulus values adapted
	// to the white point of the ICC Profile Connection Space,
	// [icc.PCSWhitePoint].  The rendering intent ri selects the conversion;
	// under [icc.AbsoluteColorimetric] a space with its own white point
	// returns values relative to that white point instead.  DeviceGray and
	// DeviceRGB have no white point of their own and ignore ri; DeviceCMYK
	// converts through its built-in profile under ri.
	//
	// A component outside the range reported by ComponentRange is adjusted
	// to the nearest value within it.  Callers therefore need not clamp, and
	// the result is always finite.  The input is not modified.
	//
	// ws supplies reusable scratch buffers to avoid per-call allocation in a
	// hot loop; it must be non-nil (the zero value &icc.Workspace{} is valid)
	// and must not be used from more than one goroutine at a time.
	ToXYZ(values []float64, ri icc.RenderingIntent, ws *icc.Workspace) (X, Y, Z float64)

	// SourceBlackPoint returns the black point of the space, as the source
	// of a conversion under ri, for use in black point compensation.  The
	// result is in media-relative PCS XYZ whatever ri is; black point
	// compensation is not used with absolute colorimetric conversions.
	SourceBlackPoint(ri icc.RenderingIntent) [3]float64

	pdf.Embedder

	gocolor.Model
}

// BidirectionalSpace is a colour space which converts in both directions
// between its component values and CIE XYZ.  Such a space can be the
// destination of a colour conversion, for example as a blending colour space.
type BidirectionalSpace interface {
	Space

	// FromXYZ converts CIE XYZ tristimulus values adapted to the white
	// point of the ICC Profile Connection Space to component values, which
	// are written to dst.  dst must have length Channels().  The rendering
	// intent ri selects the conversion as for ToXYZ.
	//
	// ws supplies reusable scratch buffers to avoid per-call allocation in a
	// hot loop; it must be non-nil (the zero value &icc.Workspace{} is valid)
	// and must not be used from more than one goroutine at a time.
	FromXYZ(X, Y, Z float64, ri icc.RenderingIntent, dst []float64, ws *icc.Workspace)

	// DestinationBlackPoint returns the black point of the space, as the
	// destination of a conversion under ri, for use in black point
	// compensation.  The result is in media-relative PCS XYZ whatever ri is.
	DestinationBlackPoint(ri icc.RenderingIntent) [3]float64
}

var (
	_ BidirectionalSpace = SpaceDeviceGray
	_ BidirectionalSpace = SpaceDeviceRGB
	_ BidirectionalSpace = SpaceDeviceCMYK
	_ BidirectionalSpace = SpaceSRGB
	_ BidirectionalSpace = (*SpaceCalGray)(nil)
	_ BidirectionalSpace = (*SpaceCalRGB)(nil)
	_ BidirectionalSpace = (*SpaceLab)(nil)
	_ BidirectionalSpace = (*SpaceICCBased)(nil)
)

// IsSpecial reports whether the color space is a special color space.
// The special color spaces are Pattern, Indexed, Separation, and DeviceN.
func IsSpecial(s Space) bool {
	switch s.Family() {
	case FamilyPattern, FamilyIndexed, FamilySeparation, FamilyDeviceN:
		return true
	default:
		return false
	}
}

// IsPattern reports whether the color space is a Pattern color space.
// This covers both colored tiling patterns / shading patterns (the
// Pattern color space with no underlying space) and uncolored tiling
// patterns (Pattern color spaces with an underlying space).
func IsPattern(s Space) bool {
	return s.Family() == FamilyPattern
}

// Color space families supported by PDF.
const (
	FamilyDeviceGray pdf.Name = "DeviceGray"
	FamilyDeviceRGB  pdf.Name = "DeviceRGB"
	FamilyDeviceCMYK pdf.Name = "DeviceCMYK"
	FamilyCalGray    pdf.Name = "CalGray"
	FamilyCalRGB     pdf.Name = "CalRGB"
	FamilyLab        pdf.Name = "Lab"
	FamilyICCBased   pdf.Name = "ICCBased"
	FamilyPattern    pdf.Name = "Pattern"
	FamilyIndexed    pdf.Name = "Indexed"
	FamilySeparation pdf.Name = "Separation"
	FamilyDeviceN    pdf.Name = "DeviceN"
)

// Singleton objects for the color spaces which do not require any parameters.
var (
	SpaceDeviceGray     = spaceDeviceGray{}
	SpaceDeviceRGB      = spaceDeviceRGB{}
	SpaceDeviceCMYK     = spaceDeviceCMYK{}
	SpacePatternColored = spacePatternColored{}
	SpaceSRGB           = spaceSRGB{}
)

// ExtractSpace extracts a color space from a PDF file.
//
// The argument desc is typically a value in the ColorSpace sub-dictionary of
// a Resources dictionary.
func ExtractSpace(c pdf.Cursor, desc pdf.Object, _ bool) (Space, error) {
	d := newDecoder(c, desc)

	var res Space
	var err error
	switch d.name {
	case FamilyDeviceGray:
		res = spaceDeviceGray{}

	case FamilyDeviceRGB:
		res = spaceDeviceRGB{}

	case FamilyDeviceCMYK:
		res = spaceDeviceCMYK{}

	case FamilyPattern:
		if len(d.args) == 0 {
			res = spacePatternColored{}
		} else {
			base, err := c.Decode(d.args[0], ExtractSpace)
			if err != nil {
				d.SetError(pdf.Wrap(err, "base color space"))
			} else if IsPattern(base) {
				// PDF 2.0 §8.7.3.3: the underlying color space cannot be
				// another Pattern color space.
				d.MarkAsInvalid()
			} else {
				// No lookup in the resource dictionary is needed: for an
				// uncolored pattern the base colour space travels inside
				// the colour-space array itself; the /Pattern resource
				// subdictionary holds only the pattern dictionaries.
				res = SpacePatternUncolored{
					Base: base,
				}
			}
		}

	case FamilyCalGray:
		whitePoint := repairWhitePoint(d.getArrayN("WhitePoint", 3))
		blackPoint := repairBlackPoint(d.getArrayN("BlackPoint", 3)) // optional
		gamma := repairGamma(d.getOptionalNumber("Gamma", 1.0))

		res, err = CalGray(whitePoint, blackPoint, gamma)
		if err != nil {
			d.SetError(&pdf.MalformedFileError{Err: err})
		}

	case FamilyCalRGB:
		whitePoint := repairWhitePoint(d.getArrayN("WhitePoint", 3))
		blackPoint := repairBlackPoint(d.getArrayN("BlackPoint", 3))
		gamma := repairGammaArray(d.getArrayN("Gamma", 3))
		matrix := repairMatrix(d.getArrayN("Matrix", 9))

		res, err = CalRGB(whitePoint, blackPoint, gamma, matrix)
		if err != nil {
			d.SetError(&pdf.MalformedFileError{Err: err})
		}

	case FamilyLab:
		whitePoint := repairWhitePoint(d.getArrayN("WhitePoint", 3))
		blackPoint := repairBlackPoint(d.getArrayN("BlackPoint", 3))
		Range := repairLabRanges(d.getArrayN("Range", 4))

		res, err = Lab(whitePoint, blackPoint, Range)
		if err != nil {
			d.SetError(&pdf.MalformedFileError{Err: err})
		}

	case FamilyICCBased:
		arr, _ := d.obj.(pdf.Array)
		if len(arr) < 2 {
			d.MarkAsInvalid()
			break
		}
		// The profile stream is decoded through c.Decode, which puts its
		// reference on the cycle-detection path.  This stops an /Alternate
		// which refers back to the same stream.
		s, err := c.Decode(arr[1], extractICCSpace)
		if err != nil {
			d.SetError(err)
			break
		}
		res = s.Space

	case FamilyIndexed:
		if len(d.args) < 3 {
			d.MarkAsInvalid()
			break
		}
		base, err := c.Decode(d.args[0], ExtractSpace)
		if err != nil {
			d.SetError(pdf.Wrap(err, "base color space"))
			break
		}
		if IsPattern(base) || base.Family() == FamilyIndexed {
			d.MarkAsInvalid()
			break
		}
		hiVal, err := c.Integer(d.args[1])
		if err != nil {
			d.SetError(pdf.Wrap(err, "high value"))
			break
		} else if hiVal < 0 || hiVal > 255 {
			d.MarkAsInvalid()
			break
		}

		var lookup pdf.String
		lookupData, err := c.Resolve(d.args[2])
		if err != nil {
			d.SetError(pdf.Wrap(err, "lookup table"))
			break
		}
		switch obj := lookupData.(type) {
		case pdf.String:
			lookup = obj
		case *pdf.Stream:
			data, err := c.ReadAll(obj, limits.MaxIndexedLookupBytes)
			if err != nil {
				d.SetError(pdf.Wrap(err, "lookup table"))
				break
			}
			lookup = data
		default:
			d.MarkAsInvalid()
		}
		res = &SpaceIndexed{
			NumCol: int(hiVal) + 1,
			Base:   base,
			lookup: lookup,
		}

	case FamilySeparation:
		if len(d.args) < 3 {
			d.MarkAsInvalid()
			break
		}

		colorant, err := c.Name(d.args[0])
		if err != nil {
			d.SetError(pdf.Wrap(err, "colorant name"))
			break
		}

		alternate, err := c.Decode(d.args[1], ExtractSpace)
		if err != nil {
			d.SetError(pdf.Wrap(err, "alternate color space"))
			break
		}

		trfm, err := c.Decode(d.args[2], function.Extract)
		if err != nil {
			d.SetError(pdf.Wrap(err, "tint transform"))
			break
		}

		res, err = Separation(colorant, alternate, trfm)
		if err != nil {
			d.SetError(&pdf.MalformedFileError{Err: err})
		}

	case FamilyDeviceN:
		if len(d.args) < 3 {
			d.MarkAsInvalid()
			break
		}

		// cap the colorant-array length before materialising the names,
		// so an attacker can't force ~maxArrayLen Name allocations
		colorantsArr, err := c.Array(d.args[0])
		if err != nil {
			d.SetError(pdf.Wrap(err, "colorant names"))
			break
		}
		if len(colorantsArr) > limits.MaxImageChannels {
			d.SetError(&pdf.MalformedFileError{
				Err: errors.New("DeviceN: too many colorants"),
			})
			break
		}
		colorants := make([]pdf.Name, len(colorantsArr))
		var nameErr error
		for i, obj := range colorantsArr {
			colorants[i], nameErr = c.Name(obj)
			if nameErr != nil {
				break
			}
		}
		if nameErr != nil {
			d.SetError(pdf.Wrap(nameErr, "colorant names"))
			break
		}

		alternate, err := c.Decode(d.args[1], ExtractSpace)
		if err != nil {
			d.SetError(pdf.Wrap(err, "alternate color space"))
			break
		}

		trfm, err := c.Decode(d.args[2], function.Extract)
		if err != nil {
			d.SetError(pdf.Wrap(err, "tint transform"))
			break
		}

		var attr pdf.Dict
		if len(d.args) >= 4 {
			attr, err = c.Dict(d.args[3])
			if err != nil {
				d.SetError(pdf.Wrap(err, "attributes"))
				break
			}
		}

		res, err = DeviceN(colorants, alternate, trfm,
			repairDeviceNAttributes(attr))
		if err != nil {
			d.SetError(&pdf.MalformedFileError{Err: err})
		}

	case "CalCMYK": // deprecated
		res = spaceDeviceCMYK{}

	default:
		d.MarkAsInvalid()
	}

	if d.err != nil {
		return nil, d.err
	}
	return res, nil
}

type decoder struct {
	c   pdf.Cursor
	obj pdf.Object

	name pdf.Name
	args []pdf.Object
	dict pdf.Dict
	err  error
}

func newDecoder(c pdf.Cursor, obj pdf.Object) *decoder {
	d := &decoder{
		c:    c,
		obj:  obj,
		dict: pdf.Dict{},
	}

	x, err := c.Resolve(obj)
	if err != nil {
		d.err = err
		return d
	}
	d.obj = x

	switch x := x.(type) {
	case pdf.Name:
		d.name = x
	case pdf.String:
		d.name = pdf.Name(x)
	case pdf.Array:
		if len(x) == 0 {
			d.MarkAsInvalid()
			break
		}
		name, err := c.Name(x[0])
		if err != nil {
			d.SetError(err)
			break
		}
		d.name = name
		x = x[1:]

		if len(x) == 0 {
			break
		}

		y, err := c.Resolve(x[0])
		if err != nil {
			d.SetError(err)
			break
		}
		switch y := y.(type) {
		case pdf.Dict:
			d.dict = y

		default:
			d.args = x
		}

	default:
		d.MarkAsInvalid()
	}

	return d
}

// iccSpace is the colour space described by an ICC profile stream.  The
// wrapper keeps the results of [extractICCSpace] apart from those of
// [ExtractSpace] in the cache of [pdf.Cursor.Decode].
type iccSpace struct {
	Space
}

// extractICCSpace decodes the stream argument of an ICCBased colour space.
// A profile which is not valid or cannot be read is replaced as described
// at [iccFallback].
func extractICCSpace(c pdf.Cursor, obj pdf.Object, _ bool) (iccSpace, error) {
	stm, ok := obj.(*pdf.Stream)
	if !ok {
		return iccSpace{}, &pdf.MalformedFileError{
			Err: fmt.Errorf("ICC profile is %T, want stream", obj),
		}
	}
	dict := stm.Dict
	data, err := pdf.Optional(c.ReadAll(stm, limits.MaxICCProfileBytes))
	if err != nil {
		return iccSpace{}, err
	}

	var meta *pdf.MetadataStream
	if ref, ok := dict["Metadata"]; ok {
		meta, err = c.DecodeOptional(ref, pdf.ExtractMetadataStream)
		if err != nil {
			return iccSpace{}, err
		}
	}

	space, err := ICCBased(data, meta)
	if err == nil {
		return iccSpace{space}, nil
	}

	fallback, fbErr := iccFallback(c, dict)
	if fbErr != nil {
		return iccSpace{}, fbErr
	}
	if fallback == nil {
		return iccSpace{}, &pdf.MalformedFileError{Err: err}
	}
	return iccSpace{fallback}, nil
}

// iccFallback returns the colour space to use for an ICCBased colour space
// whose profile is unusable, because the data is not a valid profile or
// cannot be read: the alternate space if there is a valid one
// with N components, and otherwise the device space for N components.
// The result is nil if N is not valid.
func iccFallback(c pdf.Cursor, dict pdf.Dict) (Space, error) {
	n, err := pdf.Optional(c.Integer(dict["N"]))
	if err != nil {
		return nil, err
	}
	if n != 1 && n != 3 && n != 4 {
		return nil, nil
	}

	alt, err := c.DecodeOptional(dict["Alternate"], ExtractSpace)
	if err != nil {
		return nil, err
	}
	if alt != nil && !IsPattern(alt) && alt.Channels() == int(n) {
		return alt, nil
	}

	switch n {
	case 1:
		return spaceDeviceGray{}, nil
	case 3:
		return spaceDeviceRGB{}, nil
	default:
		return spaceDeviceCMYK{}, nil
	}
}

func (d *decoder) SetError(err error) {
	if err == nil {
		panic("invalid error")
	}

	switch {
	case d.err == nil:
		if pdf.IsMalformed(err) {
			d.MarkAsInvalid()
		} else {
			d.err = err
		}
	case pdf.IsMalformed(d.err) && pdf.IsReadError(err):
		// read errors take priority over file format errors
		d.err = err
	default:
		// keep the original read error
	}
}

func (d *decoder) MarkAsInvalid() {
	var desc string
	switch d.obj.(type) {
	case *pdf.Stream:
		desc = "stream"
	default:
		desc = pdf.AsString(d.obj)
	}
	if len(desc) > 40 {
		desc = desc[:32] + "..." + desc[len(desc)-5:]
	}

	d.err = &pdf.MalformedFileError{
		Err: fmt.Errorf("invalid color space: %s", desc),
	}
}

// getOptionalNumber returns a number-valued entry, or defValue if the entry is
// missing or is not a number.  Malformed data is reported as absent, so that a
// colour space built from it is still returned to the caller; errors which do
// not stem from malformed data are still recorded.
func (d *decoder) getOptionalNumber(entry pdf.Name, defValue float64) float64 {
	if d.err != nil {
		return defValue
	}

	obj, ok := d.dict[entry]
	if !ok {
		return defValue
	}

	x, err := d.c.Number(obj)
	if err != nil {
		if pdf.IsReadError(err) {
			d.SetError(err)
		}
		return defValue
	}
	return x
}

// getArrayN returns the first n numbers of an array-valued entry, or nil if
// the entry is missing, is not an array, or holds fewer than n elements.
// An element which is not a number is reported as zero.
//
// Malformed data is never reported as an error here.  The caller repairs the
// result instead, so that a colour space with a malformed parameter is still
// returned rather than making the whole file unreadable.  Errors which do not
// stem from malformed data are still recorded.
func (d *decoder) getArrayN(entry pdf.Name, n int) []float64 {
	if d.err != nil {
		return nil
	}

	obj, ok := d.dict[entry]
	if !ok {
		return nil
	}

	arr, err := d.c.Array(obj)
	if err != nil {
		if pdf.IsReadError(err) {
			d.SetError(err)
		}
		return nil
	}

	if len(arr) < n {
		return nil
	}

	res := make([]float64, n)
	for i, elem := range arr[:n] {
		x, err := d.c.Number(elem)
		if err != nil {
			if pdf.IsReadError(err) {
				d.SetError(err)
				return nil
			}
			continue // leave the entry zero, for the caller to repair
		}
		res[i] = x
	}
	return res
}

// floatEpsilon is the tolerance for comparing floating point values.
const floatEpsilon = 1e-9

// SpacesEqual reports whether two color spaces represent the same color space.
func SpacesEqual(a, b Space) bool {
	if a == nil || b == nil {
		return a == b
	}

	// different families are never equal
	if a.Family() != b.Family() {
		return false
	}

	// type-specific comparison
	switch va := a.(type) {
	case spaceDeviceGray:
		_, ok := b.(spaceDeviceGray)
		return ok
	case spaceDeviceRGB:
		_, ok := b.(spaceDeviceRGB)
		return ok
	case spaceDeviceCMYK:
		_, ok := b.(spaceDeviceCMYK)
		return ok
	case spacePatternColored:
		_, ok := b.(spacePatternColored)
		return ok
	case spaceSRGB:
		_, ok := b.(spaceSRGB)
		return ok

	case *SpaceCalGray:
		if vb, ok := b.(*SpaceCalGray); ok {
			return floatSlicesEqual(va.WhitePoint[:], vb.WhitePoint[:], floatEpsilon) &&
				floatSlicesEqual(va.BlackPoint[:], vb.BlackPoint[:], floatEpsilon) &&
				math.Abs(va.Gamma-vb.Gamma) <= floatEpsilon
		}

	case *SpaceCalRGB:
		if vb, ok := b.(*SpaceCalRGB); ok {
			return floatSlicesEqual(va.WhitePoint[:], vb.WhitePoint[:], floatEpsilon) &&
				floatSlicesEqual(va.BlackPoint[:], vb.BlackPoint[:], floatEpsilon) &&
				floatSlicesEqual(va.Gamma[:], vb.Gamma[:], floatEpsilon) &&
				floatSlicesEqual(va.Matrix[:], vb.Matrix[:], floatEpsilon)
		}

	case *SpaceLab:
		if vb, ok := b.(*SpaceLab); ok {
			return floatSlicesEqual(va.WhitePoint[:], vb.WhitePoint[:], floatEpsilon) &&
				floatSlicesEqual(va.BlackPoint[:], vb.BlackPoint[:], floatEpsilon) &&
				floatSlicesEqual(va.Ranges[:], vb.Ranges[:], floatEpsilon)
		}

	case *SpaceICCBased:
		if vb, ok := b.(*SpaceICCBased); ok {
			return va.N == vb.N &&
				floatSlicesEqual(va.Ranges, vb.Ranges, floatEpsilon) &&
				va.Profile.Equal(vb.Profile) &&
				floatSlicesEqual(va.def, vb.def, floatEpsilon) &&
				metadataEqual(va.Metadata, vb.Metadata)
		}

	case *SpaceIndexed:
		if vb, ok := b.(*SpaceIndexed); ok {
			return va.NumCol == vb.NumCol &&
				SpacesEqual(va.Base, vb.Base) &&
				bytes.Equal([]byte(va.lookup), []byte(vb.lookup))
		}

	case *SpaceSeparation:
		if vb, ok := b.(*SpaceSeparation); ok {
			return va.Colorant == vb.Colorant &&
				SpacesEqual(va.Alternate, vb.Alternate) &&
				function.Equal(va.Transform, vb.Transform)
		}

	case *SpaceDeviceN:
		if vb, ok := b.(*SpaceDeviceN); ok {
			return slices.Equal(va.Colorants, vb.Colorants) &&
				SpacesEqual(va.Alternate, vb.Alternate) &&
				function.Equal(va.Transform, vb.Transform) &&
				pdf.NearlyEqual(va.Attributes, vb.Attributes, floatEpsilon)
		}

	case SpacePatternUncolored:
		if vb, ok := b.(SpacePatternUncolored); ok {
			return SpacesEqual(va.Base, vb.Base)
		}
	}

	return false
}

// floatSlicesEqual compares two float64 slices for equality with a given epsilon tolerance.
func floatSlicesEqual(a, b []float64, eps float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Abs(a[i]-b[i]) > eps {
			return false
		}
	}
	return true
}

// metadataEqual compares two metadata streams for equality.
func metadataEqual(a, b *pdf.MetadataStream) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(b)
}
