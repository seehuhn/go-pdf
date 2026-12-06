// Copyright 2021 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"seehuhn.de/go/membudget"
	"seehuhn.de/go/pdf/internal/limits"
)

// All filter types currently implemented by this library.
var (
	_ Filter      = FilterASCII85{}
	_ Filter      = FilterASCIIHex{}
	_ Filter      = FilterRunLength{}
	_ Filter      = FilterFlate{}
	_ Filter      = FilterLZW{}
	_ Filter      = FilterCompress{}
	_ Filter      = FilterCCITTFax{}
	_ Filter      = FilterDCT{}
	_ Filter      = (*FilterJBIG2)(nil)
	_ Filter      = FilterJPX{}
	_ Filter      = FilterCryptIdentity{}
	_ Filter      = FilterCryptStandard{}
	_ Filter      = FilterCryptNamed{}
	_ CryptFilter = FilterCryptIdentity{}
	_ CryptFilter = FilterCryptStandard{}
	_ CryptFilter = FilterCryptNamed{}
)

func TestFilterChaining(t *testing.T) {
	F1 := FilterASCII85{}
	F2 := FilterASCIIHex{}
	F3 := FilterLZW{Predictor: FlatePredictorPNGOptimum}
	F4 := FilterCompress{}

	testData := "Hello, World!\n"

	testCases := [][]Filter{
		{F1, F2, F3},
		{F3, F2, F1},
		{F1, F3, F2},

		{F1, F2, F4},
		{F4, F2, F1},
		{F1, F4, F2},
	}
	for i, filters := range testCases {
		t.Run(fmt.Sprintf("case %d", i), func(t *testing.T) {
			buf := &bytes.Buffer{}
			w, err := NewWriter(buf, V2_0, nil)
			if err != nil {
				t.Fatal(err)
			}
			w.GetMeta().Catalog.Pages = w.Alloc() // pretend we have pages

			ref := w.Alloc()

			out, err := w.OpenStream(ref, nil, filters...)
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.WriteString(out, testData)
			if err != nil {
				t.Fatal(err)
			}
			err = out.Close()
			if err != nil {
				t.Fatal(err)
			}

			err = w.Close()
			if err != nil {
				t.Fatal(err)
			}

			r, err := NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
			if err != nil {
				t.Fatal(err)
			}
			stmObj, err := NewCursor(r).Stream(ref)
			if err != nil {
				t.Fatal(err)
			}
			in, err := DecodeStream(r, nil, stmObj)
			if err != nil {
				t.Fatal(err)
			}

			res, err := io.ReadAll(in)
			if err != nil {
				t.Fatal(err)
			}
			if string(res) != testData {
				t.Errorf("wrong result: %q vs %q", res, testData)
			}
		})
	}
}

// TestFlateLZWEncodeDecode exercises the Flate and LZW encoders against
// their decoders for a representative cross-product of parameter values.
func TestFlateLZWEncodeDecode(t *testing.T) {
	predictors := []FlatePredictor{
		FlatePredictorNone,
		FlatePredictorTIFF,
		FlatePredictorPNGUp,
	}
	inputs := []string{"", "12345", "1234567890"}

	encodeDecode := func(t *testing.T, f Filter, in string) {
		t.Helper()
		buf := &bytes.Buffer{}
		w, err := f.Encode(V2_0, withDummyClose{buf})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(in)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		r, err := f.Decode(V2_0, buf, membudget.New(1<<30))
		if err != nil {
			t.Fatal(err)
		}
		out, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != in {
			t.Errorf("round-trip mismatch: got %q, want %q", out, in)
		}
	}

	for _, isLZW := range []bool{false, true} {
		for _, predictor := range predictors {
			for _, in := range inputs {
				name := fmt.Sprintf("LZW=%v/Pred=%d/Len=%d", isLZW, predictor, len(in))
				t.Run(name, func(t *testing.T) {
					var f Filter
					if isLZW {
						f = FilterLZW{Predictor: predictor, OffByOne: true}
					} else {
						f = FilterFlate{Predictor: predictor}
					}
					encodeDecode(t, f, in)
				})
			}
		}
	}
}

// filterRoundTrip writes a stream using the given filter, reads back the
// corresponding /Filter and /DecodeParms entries via GetFilters, and
// returns the decoded Filter for comparison with the original.
func filterRoundTrip(t *testing.T, version Version, f Filter) Filter {
	t.Helper()

	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, version, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.GetMeta().Catalog.Pages = w.Alloc() // pretend we have pages

	ref := w.Alloc()
	stm, err := w.OpenStream(ref, nil, f)
	if err != nil {
		if IsWrongVersion(err) {
			t.Skip("filter not supported in this PDF version")
		}
		t.Fatal(err)
	}
	if _, err := stm.Write([]byte("payload")); err != nil {
		t.Fatal(err)
	}
	if err := stm.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	r, err := NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := NewCursor(r).Stream(ref)
	if err != nil {
		t.Fatal(err)
	}
	filters, err := GetFilters(r, nil, stream.Dict)
	if err != nil {
		t.Fatal(err)
	}
	if len(filters) != 1 {
		t.Fatalf("expected 1 filter, got %d", len(filters))
	}
	return filters[0]
}

// TestFilterFlateRoundTrip verifies write→read round-trips for canonical
// FilterFlate values (no zero-as-shorthand abbreviations).
func TestFilterFlateRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		f    FilterFlate
	}{
		{"no-predictor", FilterFlate{Predictor: FlatePredictorNone}},
		{"png-up-rgb", FilterFlate{
			Predictor:        FlatePredictorPNGUp,
			Colors:           3,
			BitsPerComponent: 8,
			Columns:          640,
		}},
		{"png-up-rgb-bpc16", FilterFlate{
			Predictor:        FlatePredictorPNGUp,
			Colors:           3,
			BitsPerComponent: 16,
			Columns:          640,
		}},
		{"tiff", FilterFlate{
			Predictor:        FlatePredictorTIFF,
			Colors:           1,
			BitsPerComponent: 8,
			Columns:          100,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, v := range []Version{V1_7, V2_0} {
				got := filterRoundTrip(t, v, tc.f)
				if diff := cmp.Diff(tc.f, got); diff != "" {
					t.Errorf("round trip failed (-want +got):\n%s", diff)
				}
			}
		})
	}
}

// TestFilterLZWRoundTrip verifies write→read round-trips for canonical
// FilterLZW values.
func TestFilterLZWRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		f    FilterLZW
	}{
		{"default-OffByOne", FilterLZW{
			Predictor: FlatePredictorNone,
			OffByOne:  true,
		}},
		{"corrected", FilterLZW{Predictor: FlatePredictorNone}},
		{"png-up-OffByOne", FilterLZW{
			Predictor:        FlatePredictorPNGUp,
			Colors:           3,
			BitsPerComponent: 8,
			Columns:          640,
			OffByOne:         true,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := filterRoundTrip(t, V1_7, tc.f)
			if diff := cmp.Diff(tc.f, got); diff != "" {
				t.Errorf("round trip failed (-want +got):\n%s", diff)
			}
		})
	}
}

// TestFilterCCITTFaxRoundTrip verifies write→read round-trips for canonical
// FilterCCITTFax values.
func TestFilterCCITTFaxRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		f    FilterCCITTFax
	}{
		{"minimal", FilterCCITTFax{Columns: 1728}},
		{"group4", FilterCCITTFax{K: -1, Columns: 1024, Rows: 768}},
		{"all-flags", FilterCCITTFax{
			K:                      -1,
			EndOfLine:              true,
			EncodedByteAlign:       true,
			Columns:                512,
			Rows:                   512,
			IgnoreEndOfBlock:       true,
			BlackIs1:               true,
			DamagedRowsBeforeError: 5,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := filterRoundTrip(t, V1_7, tc.f)
			if diff := cmp.Diff(tc.f, got); diff != "" {
				t.Errorf("round trip failed (-want +got):\n%s", diff)
			}
		})
	}
}

func TestFilterDCTRoundTrip(t *testing.T) {
	// DCT cannot encode through OpenStream, so we test Info/MakeFilter
	// directly rather than going through a real stream.
	cases := []FilterDCT{
		{ColorTransform: DCTColorTransformAuto},
		{ColorTransform: DCTColorTransformNone},
		{ColorTransform: DCTColorTransformYCbCr},
	}
	for _, want := range cases {
		name, params, err := want.Info(V2_0)
		if err != nil {
			t.Fatal(err)
		}
		got, err := MakeFilter(name, params)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("DCT round trip (%v) failed (-want +got):\n%s",
				want.ColorTransform, diff)
		}
	}
}

func TestFilterJBIG2RoundTrip(t *testing.T) {
	// JBIG2 cannot encode through OpenStream and depends on an external
	// Globals stream; verify Info/MakeFilter symmetry only.
	cases := []*FilterJBIG2{
		{},                                    // no globals
		{Globals: []byte("not-roundtripped")}, // Globals is resolved separately
		{GlobalsRef: NewReference(42, 0)},     // a reference re-emits via Info
		{Globals: []byte("x"), GlobalsRef: NewReference(7, 0)},
	}
	for _, want := range cases {
		name, params, err := want.Info(V2_0)
		if err != nil {
			t.Fatal(err)
		}
		f, err := MakeFilter(name, params)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := f.(*FilterJBIG2)
		if !ok {
			t.Fatalf("MakeFilter returned %T, want *FilterJBIG2", f)
		}
		// Globals only round-trips through resolveJBIG2Globals (needs a Getter);
		// the wire form carries only GlobalsRef.
		opts := []cmp.Option{cmpopts.IgnoreFields(FilterJBIG2{}, "Globals")}
		if diff := cmp.Diff(want, got, opts...); diff != "" {
			t.Errorf("JBIG2 round trip failed (-want +got):\n%s", diff)
		}
	}
}

func TestFilterJPXRoundTrip(t *testing.T) {
	want := FilterJPX{}
	name, params, err := want.Info(V2_0)
	if err != nil {
		t.Fatal(err)
	}
	got, err := MakeFilter(name, params)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("JPX round trip failed (-want +got):\n%s", diff)
	}
}

func TestFilterCryptIdentityRoundTrip(t *testing.T) {
	want := FilterCryptIdentity{}
	name, params, err := want.Info(V2_0)
	if err != nil {
		t.Fatal(err)
	}
	if name != "Crypt" {
		t.Errorf("name = %q, want Crypt", name)
	}
	if params != nil {
		t.Errorf("params = %v, want nil (Identity is the default)", params)
	}
	got, err := MakeFilter(name, params)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Identity round trip failed (-want +got):\n%s", diff)
	}
}

func TestFilterCryptIdentityFromExplicitName(t *testing.T) {
	// /Name /Identity in DecodeParms must also dispatch to FilterCryptIdentity.
	got, err := MakeFilter("Crypt", Dict{"Name": Name("Identity")})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.(FilterCryptIdentity); !ok {
		t.Errorf("MakeFilter(Crypt, {Name: Identity}) = %T, want FilterCryptIdentity", got)
	}
}

func TestFilterCryptStandardRoundTrip(t *testing.T) {
	want := FilterCryptStandard{}
	name, params, err := want.Info(V2_0)
	if err != nil {
		t.Fatal(err)
	}
	if name != "Crypt" {
		t.Errorf("name = %q, want Crypt", name)
	}
	if params["Name"] != Name("StdCF") {
		t.Errorf("params[Name] = %v, want StdCF", params["Name"])
	}
	got, err := MakeFilter(name, params)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Standard round trip failed (-want +got):\n%s", diff)
	}
}

func TestFilterCryptNamedRoundTrip(t *testing.T) {
	want := FilterCryptNamed{Name: "MyCF"}
	name, params, err := want.Info(V2_0)
	if err != nil {
		t.Fatal(err)
	}
	if name != "Crypt" {
		t.Errorf("name = %q, want Crypt", name)
	}
	if params["Name"] != Name("MyCF") {
		t.Errorf("params[Name] = %v, want MyCF", params["Name"])
	}
	got, err := MakeFilter(name, params)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Named round trip failed (-want +got):\n%s", diff)
	}
}

// TestMakeFilterCryptWrongNameType verifies that MakeFilter returns a
// MalformedFileError when the /Crypt filter's /Name entry is present
// with a non-Name PDF type — there is no safe default fix-up.
func TestMakeFilterCryptWrongNameType(t *testing.T) {
	cases := []Object{
		String("StdCF"),
		Integer(0),
		Boolean(true),
		Array{Name("StdCF")},
	}
	for _, val := range cases {
		_, err := MakeFilter("Crypt", Dict{"Name": val})
		if err == nil {
			t.Errorf("expected error for /Name = %T, got nil", val)
			continue
		}
		if !IsMalformed(err) {
			t.Errorf("expected MalformedFileError for /Name = %T, got %T: %v", val, err, err)
		}
	}
}

// TestFilterCryptNamedInvalidName verifies that Info rejects names which
// have a more canonical representation as one of the other variants.
func TestFilterCryptNamedInvalidName(t *testing.T) {
	for _, name := range []Name{"", "Identity", "StdCF"} {
		f := FilterCryptNamed{Name: name}
		if _, _, err := f.Info(V2_0); err == nil {
			t.Errorf("FilterCryptNamed{Name:%q}.Info: expected error, got nil", name)
		}
	}
}

// TestFilterCryptVersionGate ensures Crypt filters require PDF 1.5+.
func TestFilterCryptVersionGate(t *testing.T) {
	for _, f := range []CryptFilter{
		FilterCryptIdentity{},
		FilterCryptStandard{},
		FilterCryptNamed{Name: "MyCF"},
	} {
		if _, _, err := f.Info(V1_4); !IsWrongVersion(err) {
			t.Errorf("%T.Info(V1_4): want VersionError, got %v", f, err)
		}
		if _, _, err := f.Info(V1_5); err != nil {
			t.Errorf("%T.Info(V1_5): unexpected error %v", f, err)
		}
	}
}

// TestCryptFilterPositionValidationOnRead verifies that GetFilters rejects
// streams whose /Filter array places /Crypt at a non-first position.
func TestCryptFilterPositionValidationOnRead(t *testing.T) {
	dict := Dict{
		"Filter": Array{Name("FlateDecode"), Name("Crypt")},
	}
	_, err := GetFilters(nil, nil, dict)
	if err == nil {
		t.Fatal("expected error for /Crypt at position 1, got nil")
	}
	if !IsMalformed(err) {
		t.Errorf("expected MalformedFileError, got %T: %v", err, err)
	}
}

// TestCryptFilterPositionValidationOnWrite verifies that OpenStream rejects
// a CryptFilter at any position other than 0 in the user-supplied filters.
func TestCryptFilterPositionValidationOnWrite(t *testing.T) {
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V2_0, nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := w.Alloc()
	_, err = w.OpenStream(ref, nil, FilterFlate{}, FilterCryptIdentity{})
	if err == nil {
		t.Fatal("expected error for CryptFilter at position 1, got nil")
	}
}

// TestFilterCryptStandardMethodsFail verifies that Encode/Decode of
// FilterCryptStandard fail, since encryption needs the document keys.
func TestFilterCryptStandardMethodsFail(t *testing.T) {
	f := FilterCryptStandard{}
	if _, err := f.Encode(V2_0, nil); err == nil {
		t.Error("FilterCryptStandard.Encode: expected error, got nil")
	}
	if _, err := f.Decode(V2_0, bytes.NewReader(nil), membudget.New(1<<20)); err == nil {
		t.Error("FilterCryptStandard.Decode: expected error, got nil")
	}
}

// TestFilterCryptNamedMethodsFail verifies that Encode/Decode of
// FilterCryptNamed fail, since encryption needs the document keys.
func TestFilterCryptNamedMethodsFail(t *testing.T) {
	f := FilterCryptNamed{Name: "MyCF"}
	if _, err := f.Encode(V2_0, nil); err == nil {
		t.Error("FilterCryptNamed.Encode: expected error, got nil")
	}
	if _, err := f.Decode(V2_0, bytes.NewReader(nil), membudget.New(1<<20)); err == nil {
		t.Error("FilterCryptNamed.Decode: expected error, got nil")
	}
}

// TestFilterFlateVersionGate ensures Info/Encode reject FlateDecode for
// PDF versions older than 1.2.
func TestFilterFlateVersionGate(t *testing.T) {
	f := FilterFlate{}
	if _, _, err := f.Info(V1_1); !IsWrongVersion(err) {
		t.Errorf("expected VersionError for PDF 1.1, got %v", err)
	}
	if _, _, err := f.Info(V1_2); err != nil {
		t.Errorf("unexpected error for PDF 1.2: %v", err)
	}
}

// TestFilterFlateBPC16Gate ensures BitsPerComponent=16 requires PDF 1.5+.
func TestFilterFlateBPC16Gate(t *testing.T) {
	f := FilterFlate{Predictor: FlatePredictorPNGUp, BitsPerComponent: 16, Columns: 1}
	if _, _, err := f.Info(V1_4); !IsWrongVersion(err) {
		t.Errorf("expected VersionError for BPC=16 in PDF 1.4, got %v", err)
	}
	if _, _, err := f.Info(V1_5); err != nil {
		t.Errorf("unexpected error for BPC=16 in PDF 1.5: %v", err)
	}
}

// TestFilterFlateRequiresPredictor verifies that Colors, BitsPerComponent,
// and Columns each error out when set without a predictor.  The same
// validation applies to FilterLZW and FilterCompress because they share
// validateFlateLZW.
func TestFilterFlateRequiresPredictor(t *testing.T) {
	cases := []struct {
		name string
		f    FilterFlate
	}{
		{"Colors", FilterFlate{Colors: 3}},
		{"BitsPerComponent", FilterFlate{BitsPerComponent: 8}},
		{"Columns", FilterFlate{Columns: 100}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := tc.f.Info(V2_0); err == nil {
				t.Errorf("expected error when %s is set without a predictor", tc.name)
			}
		})
	}
}

// TestFilterLZWRequiresPredictor mirrors TestFilterFlateRequiresPredictor
// for FilterLZW, which shares validateFlateLZW.
func TestFilterLZWRequiresPredictor(t *testing.T) {
	cases := []struct {
		name string
		f    FilterLZW
	}{
		{"Colors", FilterLZW{Colors: 3}},
		{"BitsPerComponent", FilterLZW{BitsPerComponent: 8}},
		{"Columns", FilterLZW{Columns: 100}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := tc.f.Info(V2_0); err == nil {
				t.Errorf("expected error when %s is set without a predictor", tc.name)
			}
		})
	}
}

// TestFilterCCITTFaxOutputBounded checks that a highly amplifying CCITTFax
// stream (large Columns, no Rows limit) cannot produce output disproportionate
// to its input.  A conforming image of this width holds at most
// limits.MaxImagePixels pixels at 1 bit/pixel, so decoding stops at that bound
// instead of expanding a tiny input into gigabytes for a consumer that drains
// the raw stream.
func TestFilterCCITTFaxOutputBounded(t *testing.T) {
	// a tiny input that, unbounded, would decode without limit
	input := bytes.Repeat([]byte{0xff}, 2048)
	f := FilterCCITTFax{K: -1, Columns: 1 << 20, Rows: 0}

	budget := membudget.New(limits.StreamBudget(int64(len(input))))
	r, err := f.Decode(V2_0, bytes.NewReader(input), budget)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	defer r.Close()

	// the most a valid image of this width can decode to
	wantMax := int64((1<<20)/8) * (limits.MaxImagePixels / (1 << 20))

	// drain with a generous ceiling so that, if the bound regresses, the test
	// fails fast rather than running for minutes
	canary := 2 * wantMax
	n, err := io.Copy(io.Discard, io.LimitReader(r, canary))
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if n > wantMax {
		t.Errorf("decoded output %d bytes, want bounded by %d", n, wantMax)
	}
}

// TestFilterCCITTFaxRowsVsEndOfBlock checks that Rows bounds the decoded
// output only when end-of-block detection is disabled.
func TestFilterCCITTFaxRowsVsEndOfBlock(t *testing.T) {
	const rowBytes = 2
	image := []byte{0xF0, 0xFF, 0x0F, 0xF0, 0xAA, 0x55, 0xFF, 0x00, 0x00, 0x01}
	for _, k := range []int{-1, 0, 2} {
		for _, ignoreEOB := range []bool{false, true} {
			// the writer enforces Rows, so encode without the bound
			f := FilterCCITTFax{K: k, Columns: 16, EndOfLine: true, IgnoreEndOfBlock: ignoreEOB}
			var encoded bytes.Buffer
			w, err := f.Encode(V2_0, withDummyClose{&encoded})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(image); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			f.Rows = 3

			budget := membudget.New(limits.StreamBudget(int64(encoded.Len())))
			r, err := f.Decode(V2_0, bytes.NewReader(encoded.Bytes()), budget)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(r)
			r.Close()
			if err != nil {
				t.Fatalf("K=%d ignoreEOB=%t: %v", k, ignoreEOB, err)
			}
			want := image
			if ignoreEOB {
				want = image[:3*rowBytes]
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("K=%d ignoreEOB=%t (-want +got):\n%s", k, ignoreEOB, diff)
			}
		}
	}
}

// TestFilterCCITTFaxNotTruncated checks that the output bound does not truncate
// a legitimate CCITTFax stream whose decoded size is proportional to its input.
func TestFilterCCITTFaxNotTruncated(t *testing.T) {
	f := FilterCCITTFax{K: -1, Columns: 64, Rows: 64}

	var encoded bytes.Buffer
	w, err := f.Encode(V2_0, withDummyClose{&encoded})
	if err != nil {
		t.Fatalf("encode setup: %v", err)
	}
	const wantBytes = (64 / 8) * 64 // 64x64 all-white bitmap
	if _, err := w.Write(bytes.Repeat([]byte{0xff}, wantBytes)); err != nil {
		t.Fatalf("encode write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("encode close: %v", err)
	}

	budget := membudget.New(limits.StreamBudget(int64(encoded.Len())))
	r, err := f.Decode(V2_0, bytes.NewReader(encoded.Bytes()), budget)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	defer r.Close()

	n, err := io.Copy(io.Discard, r)
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if n != wantBytes {
		t.Errorf("decoded output %d bytes, want %d", n, wantBytes)
	}
}

func TestDecodeZeroBudget(t *testing.T) {
	filters := []Filter{
		FilterASCII85{},
		FilterASCIIHex{},
		FilterRunLength{},
		FilterFlate{},
		FilterLZW{},
	}
	for _, f := range filters {
		name, _, _ := f.Info(V2_0)
		t.Run(string(name), func(t *testing.T) {
			_, err := f.Decode(V2_0, bytes.NewReader([]byte("x")), membudget.New(0))
			if !IsMalformed(err) {
				t.Errorf("expected malformed error, got %v", err)
			}
		})
	}
}

// TestPooledByteReader verifies that a source with ReadByte is used as
// it is, and that any other source is wrapped in a buffered reader.
func TestPooledByteReader(t *testing.T) {
	data := []byte("hello")

	src := bytes.NewReader(data)
	br, release := pooledByteReader(src)
	if br != io.Reader(src) {
		t.Errorf("ByteReader source was wrapped in %T", br)
	}
	release()

	var plain io.Reader = struct{ io.Reader }{bytes.NewReader(data)}
	br, release = pooledByteReader(plain)
	if _, ok := br.(*bufio.Reader); !ok {
		t.Fatalf("plain source yielded %T, want *bufio.Reader", br)
	}
	got, err := io.ReadAll(br)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("got %q, want %q", got, data)
	}
	release()
}

// TestDecodeFlateLZWReleasesBuffer verifies that closing a Flate or LZW
// reader releases the pooled buffer exactly once.
func TestDecodeFlateLZWReleasesBuffer(t *testing.T) {
	for _, f := range []Filter{FilterFlate{}, FilterLZW{}} {
		name, _, _ := f.Info(V2_0)
		t.Run(string(name), func(t *testing.T) {
			var buf bytes.Buffer
			enc, err := f.Encode(V2_0, nopWriteCloser{&buf})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := enc.Write([]byte("some data")); err != nil {
				t.Fatal(err)
			}
			if err := enc.Close(); err != nil {
				t.Fatal(err)
			}

			var plain io.Reader = struct{ io.Reader }{bytes.NewReader(buf.Bytes())}
			r, err := f.Decode(V2_0, plain, membudget.New(1<<20))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadAll(r); err != nil {
				t.Fatal(err)
			}
			rc, ok := r.(*filterContentReader).ReadCloser.(*releaseOnClose)
			if !ok {
				t.Fatalf("decoder is %T, want *releaseOnClose", r.(*filterContentReader).ReadCloser)
			}
			calls := 0
			rc.release = func() { calls++ }
			if err := r.Close(); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Errorf("release called %d times, want 1", calls)
			}
		})
	}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// TestMakeFilterAbbreviations verifies that the abbreviated filter names
// for inline images are accepted in place of the full names.
func TestMakeFilterAbbreviations(t *testing.T) {
	parms := Dict{"Predictor": Integer(12), "Columns": Integer(4), "K": Integer(-1)}
	for abbrev, full := range filterAbbreviations {
		want, err := MakeFilter(full, parms)
		if err != nil {
			t.Fatalf("%s: %v", full, err)
		}
		got, err := MakeFilter(abbrev, parms)
		if err != nil {
			t.Fatalf("%s: %v", abbrev, err)
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("%s: wrong filter (-want +got):\n%s", abbrev, diff)
		}
	}
}

// TestStripLeadingCryptDP verifies that rewriting a filter chain whose
// parameters are given under the abbreviated key /DP leaves no stale /DP
// entry behind.
func TestStripLeadingCryptDP(t *testing.T) {
	parms := Dict{"Predictor": Integer(12)}
	dict := Dict{
		"Filter": Array{Name("Crypt"), Name("FlateDecode")},
		"DP":     Array{Dict{"Name": Name("StdCF")}, parms},
	}
	stripLeadingCrypt(dict)
	want := Dict{
		"Filter":      Name("FlateDecode"),
		"DecodeParms": parms,
	}
	if diff := cmp.Diff(want, dict); diff != "" {
		t.Errorf("wrong stream dict (-want +got):\n%s", diff)
	}
}

// closeCounter counts the calls to Close.
type closeCounter struct {
	bytes.Buffer
	closed int
}

func (c *closeCounter) Close() error {
	c.closed++
	return nil
}

// TestNewFilterWriter checks that the data written through NewFilterWriter
// is decoded by a stream with the same filter chain, and that the underlying
// writer is left open.
func TestNewFilterWriter(t *testing.T) {
	plain := bytes.Repeat([]byte("filter writer test data "), 20)
	chains := [][]Filter{
		nil,
		{FilterASCII85{}},
		{FilterASCIIHex{}, FilterFlate{Predictor: FlatePredictorPNGSub, Columns: 8}},
		{FilterRunLength{}, FilterLZW{}, FilterFlate{}},
	}
	for i, filters := range chains {
		out := &closeCounter{}
		w, err := NewFilterWriter(out, V1_7, filters...)
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if _, err := w.Write(plain); err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if out.closed != 0 {
			t.Errorf("%d: underlying writer closed", i)
		}

		var names Array
		var parms Array
		for _, f := range filters {
			name, p, err := f.Info(V1_7)
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, name)
			if len(p) > 0 {
				parms = append(parms, p)
			} else {
				parms = append(parms, nil)
			}
		}
		stm := NewStream(Dict{"Filter": names, "DecodeParms": parms}, out.Bytes())
		got, err := ReadAll(mockGetter, nil, stm, int64(len(plain)))
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if !bytes.Equal(got, plain) {
			t.Errorf("%d: decoded data differs from input", i)
		}
	}

	// a filter which cannot encode
	if _, err := NewFilterWriter(&bytes.Buffer{}, V2_0, FilterJPX{}); err == nil {
		t.Error("JPXDecode: expected an error")
	}
}
