// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package sound

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"testing"
	"testing/iotest"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/file"
	"seehuhn.de/go/pdf/internal/debug/memfile"
	"seehuhn.de/go/pdf/opaque"
)

// inlineSourceWith returns an *InlineSource whose WriteData emits the
// given bytes.
func inlineSourceWith(sample []byte) *InlineSource {
	return &InlineSource{
		WriteData: func(out io.Writer) error {
			_, err := out.Write(sample)
			return err
		},
	}
}

// readSampleBytes returns the decoded sample bytes from a Source.
func readSampleBytes(t *testing.T, src Source) []byte {
	t.Helper()
	r, err := src.Reader()
	if err != nil {
		t.Fatalf("Reader: %v", err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	return data
}

func TestEmbedMinimal(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_3, nil)
	rm := pdf.NewResourceManager(w)

	s := &Sound{
		SampleRate:    22050,
		Channels:      1,
		BitsPerSample: 8,
		Data:          inlineSourceWith(bytes.Repeat([]byte{0x80}, 16)),
	}

	obj, err := rm.Embed(s)
	if err != nil {
		t.Fatalf("embed failed: %v", err)
	}
	if _, ok := obj.(pdf.Reference); !ok {
		t.Fatalf("embed returned %T, want pdf.Reference", obj)
	}

	if err := rm.Close(); err != nil {
		t.Fatalf("rm.Close: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("w.Close: %v", err)
	}
}

func TestExtractMinimal(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_3, nil)
	rm := pdf.NewResourceManager(w)

	original := &Sound{
		SampleRate:    22050,
		Channels:      1,
		BitsPerSample: 8,
		Data:          inlineSourceWith(bytes.Repeat([]byte{0x80}, 16)),
	}
	obj, err := rm.Embed(original)
	if err != nil {
		t.Fatalf("embed: %v", err)
	}
	if err := rm.Close(); err != nil {
		t.Fatalf("rm.Close: %v", err)
	}
	w.GetMeta().Trailer["Quir:E"] = obj
	if err := w.Close(); err != nil {
		t.Fatalf("w.Close: %v", err)
	}

	x := pdf.NewExtractor(w)
	got, err := Extract(pdf.CursorAt(x, nil), w.GetMeta().Trailer["Quir:E"], false)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}

	want := &Sound{
		SampleRate:    22050,
		Channels:      1,
		BitsPerSample: 8,
		Encoding:      EncodingRaw,
	}
	if diff := cmp.Diff(want, got, cmpopts.IgnoreFields(Sound{}, "Data")); diff != "" {
		t.Errorf("round trip failed (-want +got):\n%s", diff)
	}

	if want := bytes.Repeat([]byte{0x80}, 16); !bytes.Equal(readSampleBytes(t, got.Data), want) {
		t.Errorf("sample bytes mismatch")
	}
}

type roundTripCase struct {
	name    string
	version pdf.Version
	sample  []byte // nil for external-file cases
	sound   *Sound // Data left nil; populated by helper from sample
}

var roundTripCases = []roundTripCase{
	{
		name:    "minimal V1.7",
		version: pdf.V1_7,
		sample:  bytes.Repeat([]byte{0x80}, 16),
		sound: &Sound{
			SampleRate:    22050,
			Channels:      1,
			BitsPerSample: 8,
		},
	},
	{
		name:    "minimal V2.0",
		version: pdf.V2_0,
		sample:  bytes.Repeat([]byte{0x80}, 16),
		sound: &Sound{
			SampleRate:    22050,
			Channels:      1,
			BitsPerSample: 8,
		},
	},
	{
		name:    "explicit defaults",
		version: pdf.V1_7,
		sample:  bytes.Repeat([]byte{0x00}, 16),
		sound: &Sound{
			SampleRate:    22050,
			Channels:      1,
			BitsPerSample: 8,
			Encoding:      EncodingRaw,
		},
	},
	{
		name:    "stereo signed 16-bit 44.1kHz",
		version: pdf.V1_7,
		sample:  bytes.Repeat([]byte{0x01, 0x02, 0x03, 0x04}, 8),
		sound: &Sound{
			SampleRate:    44100,
			Channels:      2,
			BitsPerSample: 16,
			Encoding:      EncodingSigned,
		},
	},
	{
		name:    "muLaw mono 8000Hz",
		version: pdf.V1_7,
		sample:  bytes.Repeat([]byte{0x7f}, 32),
		sound: &Sound{
			SampleRate:    8000,
			Channels:      1,
			BitsPerSample: 8,
			Encoding:      EncodingMuLaw,
		},
	},
	{
		name:    "ALaw stereo",
		version: pdf.V2_0,
		sample:  bytes.Repeat([]byte{0xaa, 0x55}, 16),
		sound: &Sound{
			SampleRate:    8000,
			Channels:      2,
			BitsPerSample: 8,
			Encoding:      EncodingALaw,
		},
	},
	{
		name:    "with sound compression",
		version: pdf.V1_7,
		sample:  []byte("opaque-encoded-bytes"),
		sound: &Sound{
			SampleRate:        22050,
			Channels:          1,
			BitsPerSample:     8,
			CompressionFormat: "ExampleCodec",
			CompressionParams: opaque.Direct(pdf.Dict{"Quality": pdf.Integer(5)}),
		},
	},
	{
		name:    "FlateDecode-compressed inline samples",
		version: pdf.V1_7,
		sample:  bytes.Repeat([]byte{0x80, 0x81, 0x82, 0x83}, 64),
		sound: &Sound{
			SampleRate:    22050,
			Channels:      1,
			BitsPerSample: 8,
			Data: &InlineSource{
				Filter: []pdf.Filter{pdf.FilterFlate{}},
			},
		},
	},
	{
		name:    "external file (no inline samples)",
		version: pdf.V1_7,
		sample:  nil,
		sound: &Sound{
			SampleRate:    22050,
			Channels:      1,
			BitsPerSample: 8,
			Data: &ExternalFileSource{
				File: &file.Specification{
					FileName:       "samples.au",
					AFRelationship: file.RelationshipUnspecified,
				},
			},
		},
	},
	{
		name:    "external file without sample rate",
		version: pdf.V1_7,
		sample:  nil,
		sound: &Sound{
			Channels:      1,
			BitsPerSample: 8,
			Data: &ExternalFileSource{
				File: &file.Specification{
					FileName:       "samples.au",
					AFRelationship: file.RelationshipUnspecified,
				},
			},
		},
	},
	{
		name:    "compressed external file",
		version: pdf.V1_7,
		sample:  nil,
		sound: &Sound{
			SampleRate:    22050,
			Channels:      1,
			BitsPerSample: 8,
			Data: &ExternalFileSource{
				File: &file.Specification{
					FileName:       "samples.au.z",
					AFRelationship: file.RelationshipUnspecified,
				},
				Filter: []pdf.Filter{
					pdf.FilterASCIIHex{},
					pdf.FilterFlate{Predictor: pdf.FlatePredictorNone},
				},
			},
		},
	},
	{
		// a filter chain read from a file may repeat a filter
		name:    "external file with repeated filter",
		version: pdf.V1_7,
		sample:  nil,
		sound: &Sound{
			SampleRate:    22050,
			Channels:      1,
			BitsPerSample: 8,
			Data: &ExternalFileSource{
				File: &file.Specification{
					FileName:       "samples.au.hex",
					AFRelationship: file.RelationshipUnspecified,
				},
				Filter: []pdf.Filter{pdf.FilterASCIIHex{}, pdf.FilterASCIIHex{}},
			},
		},
	},
}

func roundTripTest(t *testing.T, tc roundTripCase) {
	t.Helper()

	original := *tc.sound
	if original.Data == nil {
		original.Data = inlineSourceWith(tc.sample)
	} else if inline, ok := original.Data.(*InlineSource); ok && inline.WriteData == nil {
		sample := tc.sample
		inline.WriteData = func(out io.Writer) error {
			_, err := out.Write(sample)
			return err
		}
	}

	w, _ := memfile.NewPDFWriter(t, tc.version, nil)
	rm := pdf.NewResourceManager(w)
	obj, err := rm.Embed(&original)
	if err != nil {
		if pdf.IsWrongVersion(err) {
			t.Skip("version not supported")
		}
		t.Fatalf("embed: %v", err)
	}
	if err := rm.Close(); err != nil {
		t.Fatalf("rm.Close: %v", err)
	}
	w.GetMeta().Trailer["Quir:E"] = obj
	if err := w.Close(); err != nil {
		t.Fatalf("w.Close: %v", err)
	}

	x := pdf.NewExtractor(w)
	got, err := Extract(pdf.CursorAt(x, nil), w.GetMeta().Trailer["Quir:E"], false)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}

	want := *tc.sound
	if want.Channels == 0 {
		want.Channels = 1
	}
	if want.BitsPerSample == 0 {
		want.BitsPerSample = 8
	}
	if want.Encoding == "" {
		want.Encoding = EncodingRaw
	}
	if diff := cmp.Diff(&want, got, cmpopts.IgnoreFields(Sound{}, "Data")); diff != "" {
		t.Errorf("round trip failed (-want +got):\n%s", diff)
	}

	if tc.sample != nil {
		if !bytes.Equal(readSampleBytes(t, got.Data), tc.sample) {
			t.Errorf("sample bytes mismatch")
		}
	} else {
		if !got.IsFile() {
			t.Fatalf("expected a sound file, got %T", got.Data)
		}
		wantExt := tc.sound.Data.(*ExternalFileSource)
		spec, filters := fileSourceInfo(t, got.Data)
		if diff := cmp.Diff(wantExt, &ExternalFileSource{File: spec, Filter: filters}); diff != "" {
			t.Errorf("external file mismatch (-want +got):\n%s", diff)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	for _, tc := range roundTripCases {
		t.Run(tc.name, func(t *testing.T) {
			roundTripTest(t, tc)
		})
	}
}

// TestCompressionParamsCrossFile verifies that a /CP dict containing an
// indirect reference to another object in the source file survives a
// cross-file embed: references are translated, the destination has no
// dangling pointers, and the round-tripped Sound compares equal.
func TestCompressionParamsCrossFile(t *testing.T) {
	// Build source: an inner dict referenced from the /CP dict of a Sound.
	src, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	innerRef := src.Alloc()
	if err := src.Put(innerRef, pdf.Dict{"Quality": pdf.Integer(7)}); err != nil {
		t.Fatalf("Put inner: %v", err)
	}
	cp := pdf.Dict{
		"Profile": innerRef,
		"Tag":     pdf.Name("ExampleProfile"),
	}

	srcRM := pdf.NewResourceManager(src)
	original := &Sound{
		SampleRate:        22050,
		Channels:          1,
		BitsPerSample:     8,
		CompressionFormat: "ExampleCodec",
		CompressionParams: opaque.Direct(cp),
		Data:              inlineSourceWith([]byte("opaque-encoded-bytes")),
	}
	srcSoundRef, err := srcRM.Embed(original)
	if err != nil {
		t.Fatalf("src Embed: %v", err)
	}
	if err := srcRM.Close(); err != nil {
		t.Fatalf("srcRM.Close: %v", err)
	}
	src.GetMeta().Trailer["Quir:E"] = srcSoundRef
	if err := src.Close(); err != nil {
		t.Fatalf("src.Close: %v", err)
	}

	// Read the Sound from the source.
	srcX := pdf.NewExtractor(src)
	srcSnd, err := Extract(pdf.CursorAt(srcX, nil), src.GetMeta().Trailer["Quir:E"], false)
	if err != nil {
		t.Fatalf("src Extract: %v", err)
	}
	if srcSnd.CompressionParams == nil {
		t.Fatal("source CompressionParams is nil after Extract")
	}

	// Re-embed into a different file.
	dst, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	dstRM := pdf.NewResourceManager(dst)
	dstSoundRef, err := dstRM.Embed(srcSnd)
	if err != nil {
		t.Fatalf("dst Embed: %v", err)
	}
	if err := dstRM.Close(); err != nil {
		t.Fatalf("dstRM.Close: %v", err)
	}
	dst.GetMeta().Trailer["Quir:E"] = dstSoundRef
	if err := dst.Close(); err != nil {
		t.Fatalf("dst.Close: %v", err)
	}

	// Verify the destination's /CP entry: the inner reference must resolve,
	// within the destination, to the expected payload.  Comparing it with
	// the source's reference would say nothing, since two files number
	// their objects independently.
	dstX := pdf.NewExtractor(dst)
	dstStream, err := pdf.CursorAt(dstX, nil).Stream(dst.GetMeta().Trailer["Quir:E"])
	if err != nil {
		t.Fatalf("dst GetStream: %v", err)
	}
	dstCP, err := pdf.CursorAt(dstX, nil).Dict(dstStream.Dict["CP"])
	if err != nil {
		t.Fatalf("dst /CP GetDict: %v", err)
	}
	dstProfileRef, ok := dstCP["Profile"].(pdf.Reference)
	if !ok {
		t.Fatalf("dst /CP/Profile is %T, want pdf.Reference", dstCP["Profile"])
	}
	dstProfile, err := pdf.CursorAt(dstX, nil).Dict(dstProfileRef)
	if err != nil {
		t.Fatalf("dst Profile GetDict: %v", err)
	}
	if dstProfile["Quality"] != pdf.Integer(7) {
		t.Errorf("dst Profile.Quality = %v, want 7", dstProfile["Quality"])
	}

	// Round-trip equality of the wrapped CompressionParams.
	dstSnd, err := Extract(pdf.CursorAt(dstX, nil), dst.GetMeta().Trailer["Quir:E"], false)
	if err != nil {
		t.Fatalf("dst Extract: %v", err)
	}
	if !srcSnd.CompressionParams.Equal(dstSnd.CompressionParams) {
		t.Error("CompressionParams.Equal across files = false")
	}
}

func TestEmbedValidation(t *testing.T) {
	cases := []struct {
		name  string
		sound *Sound
	}{
		{
			name: "missing SampleRate",
			sound: &Sound{
				Channels:      1,
				BitsPerSample: 8,
				Data:          inlineSourceWith(nil),
			},
		},
		{
			name: "negative SampleRate",
			sound: &Sound{
				SampleRate:    -1,
				Channels:      1,
				BitsPerSample: 8,
				Data:          inlineSourceWith(nil),
			},
		},
		{
			name: "implausible SampleRate",
			sound: &Sound{
				SampleRate:    2 << 20, // > maxSampleRate
				Channels:      1,
				BitsPerSample: 8,
				Data:          inlineSourceWith(nil),
			},
		},
		{
			name: "explicit zero Channels",
			sound: &Sound{
				SampleRate:    22050,
				Channels:      0,
				BitsPerSample: 8,
				Data:          inlineSourceWith(nil),
			},
		},
		{
			name: "channels above limit",
			sound: &Sound{
				SampleRate:    22050,
				Channels:      maxChannels + 1,
				BitsPerSample: 8,
				Data:          inlineSourceWith(nil),
			},
		},
		{
			name: "explicit zero BitsPerSample",
			sound: &Sound{
				SampleRate:    22050,
				Channels:      1,
				BitsPerSample: 0,
				Data:          inlineSourceWith(nil),
			},
		},
		{
			name: "bits above limit",
			sound: &Sound{
				SampleRate:    22050,
				Channels:      1,
				BitsPerSample: maxBitsPerSample + 1,
				Data:          inlineSourceWith(nil),
			},
		},
		{
			name: "missing Data",
			sound: &Sound{
				SampleRate:    22050,
				Channels:      1,
				BitsPerSample: 8,
			},
		},
		{
			name: "InlineSource missing WriteData",
			sound: &Sound{
				SampleRate:    22050,
				Channels:      1,
				BitsPerSample: 8,
				Data:          &InlineSource{},
			},
		},
		{
			name: "ExternalFileSource missing File",
			sound: &Sound{
				SampleRate:    22050,
				Channels:      1,
				BitsPerSample: 8,
				Data:          &ExternalFileSource{},
			},
		},
		{
			name: "unknown Encoding",
			sound: &Sound{
				SampleRate:    22050,
				Channels:      1,
				BitsPerSample: 8,
				Encoding:      "MP3",
				Data:          inlineSourceWith(nil),
			},
		},
		{
			name: "muLaw with non-8-bit",
			sound: &Sound{
				SampleRate:    22050,
				Channels:      1,
				BitsPerSample: 16,
				Encoding:      EncodingMuLaw,
				Data:          inlineSourceWith(nil),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)
			rm := pdf.NewResourceManager(w)
			if _, err := rm.Embed(tc.sound); err == nil {
				t.Errorf("expected error, got nil")
			}
			rm.Close()
			w.Close()
		})
	}
}

// TestStreamSourcePreservesFilter verifies that a sound stream carrying
// a /Filter chain in its source PDF retains the same /Filter chain when
// re-embedded into a different PDF, without going through a
// decode-then-re-encode cycle.
func TestStreamSourcePreservesFilter(t *testing.T) {
	sample := bytes.Repeat([]byte{0x80, 0x81, 0x82, 0x83}, 64)

	src, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	rm := pdf.NewResourceManager(src)
	original := &Sound{
		SampleRate:    22050,
		Channels:      1,
		BitsPerSample: 8,
		Data: &InlineSource{
			WriteData: func(w io.Writer) error {
				_, err := w.Write(sample)
				return err
			},
			Filter: []pdf.Filter{pdf.FilterFlate{}},
		},
	}
	obj, err := rm.Embed(original)
	if err != nil {
		t.Fatalf("embed: %v", err)
	}
	if err := rm.Close(); err != nil {
		t.Fatalf("rm.Close: %v", err)
	}
	src.GetMeta().Trailer["Quir:E"] = obj
	if err := src.Close(); err != nil {
		t.Fatalf("src.Close: %v", err)
	}

	x := pdf.NewExtractor(src)
	got, err := Extract(pdf.CursorAt(x, nil), src.GetMeta().Trailer["Quir:E"], false)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}

	dst, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	rm2 := pdf.NewResourceManager(dst)
	obj2, err := rm2.Embed(got)
	if err != nil {
		t.Fatalf("re-embed: %v", err)
	}
	if err := rm2.Close(); err != nil {
		t.Fatalf("rm2.Close: %v", err)
	}
	if err := dst.Close(); err != nil {
		t.Fatalf("dst.Close: %v", err)
	}

	ref := obj2.(pdf.Reference)
	stream, err := pdf.NewCursor(dst).Stream(ref)
	if err != nil {
		t.Fatalf("get stream: %v", err)
	}
	filter, _ := pdf.NewCursor(dst).Name(stream.Dict["Filter"])
	if filter != "FlateDecode" {
		t.Errorf("re-embedded /Filter = %q, want FlateDecode", filter)
	}
}

// TestExtractUnknownEncoding verifies that an unknown /E value in the
// stream dictionary is silently substituted with the default EncodingRaw,
// preserving the read-write-read round-trip property.
func TestExtractUnknownEncoding(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)

	ref := w.Alloc()
	dict := pdf.Dict{
		"R": pdf.Number(22050),
		"E": pdf.Name("MP3"), // not a valid encoding
	}
	stm, err := w.OpenStream(ref, dict)
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	if _, err := stm.Write(bytes.Repeat([]byte{0x80}, 4)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := stm.Close(); err != nil {
		t.Fatalf("close stream: %v", err)
	}
	w.GetMeta().Trailer["Quir:E"] = ref
	if err := w.Close(); err != nil {
		t.Fatalf("w.Close: %v", err)
	}

	x := pdf.NewExtractor(w)
	got, err := Extract(pdf.CursorAt(x, nil), w.GetMeta().Trailer["Quir:E"], false)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if got.Encoding != EncodingRaw {
		t.Errorf("Encoding = %q, want %q", got.Encoding, EncodingRaw)
	}
}

// TestExtractInvalidChannelsAndBits verifies that a dangling reference, a
// value of the wrong type, or a number out of range, in /C or /B is read
// like an absent entry.
func TestExtractInvalidChannelsAndBits(t *testing.T) {
	read := func(extra pdf.Dict) *Sound {
		t.Helper()
		dict := pdf.Dict{"R": pdf.Number(22050)}
		maps.Copy(dict, extra)
		got, err := extractFromDict(t, dict)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	want := read(nil)
	for _, key := range []pdf.Name{"C", "B"} {
		for name, value := range map[string]pdf.Object{
			"dangling": pdf.NewReference(99, 0),
			"name":     pdf.Name("x"),
			"zero":     pdf.Integer(0),
			"huge":     pdf.Integer(1 << 40),
		} {
			got := read(pdf.Dict{key: value})
			if diff := cmp.Diff(want, got, cmpopts.IgnoreFields(Sound{}, "Data")); diff != "" {
				t.Errorf("/%s %s value read differently from absent entry (-absent +got):\n%s", key, name, diff)
			}
		}
	}
}

// TestExtractCompandedBits verifies that a /B other than 8 is dropped for
// the μ-law and A-law encodings, and that the repaired sound can be
// written and read back.
func TestExtractCompandedBits(t *testing.T) {
	for _, enc := range []Encoding{EncodingMuLaw, EncodingALaw} {
		got, err := extractFromDict(t, pdf.Dict{
			"R": pdf.Number(8000),
			"B": pdf.Integer(16),
			"E": pdf.Name(enc),
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.Encoding != enc || got.BitsPerSample != 8 {
			t.Errorf("%s: got Encoding %q with %d bits, want 8 bits", enc, got.Encoding, got.BitsPerSample)
		}

		w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)
		rm := pdf.NewResourceManager(w)
		ref, err := rm.Embed(got)
		if err != nil {
			t.Fatal(err)
		}
		if err := rm.Close(); err != nil {
			t.Fatal(err)
		}
		again, err := Extract(pdf.CursorAt(pdf.NewExtractor(w), nil), ref, false)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(got, again, cmpopts.IgnoreFields(Sound{}, "Data")); diff != "" {
			t.Errorf("%s: round trip failed (-want +got):\n%s", enc, diff)
		}
	}
}

// TestExtractInvalidSampleRate verifies that a missing or unusable /R
// makes the sound malformed.
func TestExtractInvalidSampleRate(t *testing.T) {
	for name, value := range map[string]pdf.Object{
		"missing":  nil,
		"dangling": pdf.NewReference(99, 0),
		"name":     pdf.Name("x"),
		"zero":     pdf.Integer(0),
		"negative": pdf.Number(-8000),
		"huge":     pdf.Integer(1 << 30),
	} {
		dict := pdf.Dict{}
		if value != nil {
			dict["R"] = value
		}
		_, err := extractFromDict(t, dict)
		if !pdf.IsMalformed(err) {
			t.Errorf("/R %s: got %v, want malformed error", name, err)
		}
	}
}

// TestExtractFileSoundSampleRate verifies that a sound file can be read
// with a missing or unusable /R, that a read-write-read cycle is stable,
// and that a valid /R is kept.
func TestExtractFileSoundSampleRate(t *testing.T) {
	builds := map[string]func(w *pdf.Writer) pdf.Dict{
		"external": externalSoundDict,
		"embedded": embeddedSoundDict,
	}
	values := map[string]pdf.Object{
		"missing":  nil,
		"dangling": pdf.NewReference(99, 0),
		"name":     pdf.Name("x"),
		"zero":     pdf.Integer(0),
		"negative": pdf.Number(-8000),
		"huge":     pdf.Integer(1 << 30),
		"valid":    pdf.Integer(11025),
	}
	for buildName, build := range builds {
		for valueName, value := range values {
			t.Run(buildName+" "+valueName, func(t *testing.T) {
				w, mem := memfile.NewPDFWriter(t, pdf.V1_7, nil)
				dict := build(w)
				if value != nil {
					dict["R"] = value
				}
				ref := w.Alloc()
				if err := w.Put(ref, pdf.NewStream(dict, nil)); err != nil {
					t.Fatal(err)
				}
				w.GetMeta().Trailer["Quir:E"] = ref
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				first := readFileSound(t, mem.Data, nil)
				if !first.IsFile() {
					t.Fatalf("got %T, want a sound file", first.Data)
				}
				if valueName == "valid" && first.SampleRate != 11025 {
					t.Errorf("got SampleRate %g, want 11025", first.SampleRate)
				}

				w2, mem2 := memfile.NewPDFWriter(t, pdf.V1_7, nil)
				rm := pdf.NewResourceManager(w2)
				obj, err := rm.Embed(first)
				if err != nil {
					t.Fatal(err)
				}
				if err := rm.Close(); err != nil {
					t.Fatal(err)
				}
				w2.GetMeta().Trailer["Quir:E"] = obj
				if err := w2.Close(); err != nil {
					t.Fatal(err)
				}
				second := readFileSound(t, mem2.Data, nil)
				if diff := cmp.Diff(first, second, cmpopts.IgnoreFields(Sound{}, "Data")); diff != "" {
					t.Errorf("round trip failed (-want +got):\n%s", diff)
				}
			})
		}
	}
}

// extractFromDict writes a sound stream with the given dictionary and four
// bytes of sample data, and reads it back with [Extract].
func extractFromDict(t *testing.T, dict pdf.Dict) (*Sound, error) {
	t.Helper()
	w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	ref := w.Alloc()
	stm, err := w.OpenStream(ref, dict)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stm.Write(bytes.Repeat([]byte{0x80}, 4)); err != nil {
		t.Fatal(err)
	}
	if err := stm.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return Extract(pdf.CursorAt(pdf.NewExtractor(w), nil), ref, false)
}

func TestEmbedVersionRequirement(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_1, nil)
	rm := pdf.NewResourceManager(w)
	defer w.Close()
	defer rm.Close()

	s := &Sound{
		SampleRate:    22050,
		Channels:      1,
		BitsPerSample: 8,
		Data:          inlineSourceWith(nil),
	}
	_, err := rm.Embed(s)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !pdf.IsWrongVersion(err) {
		t.Errorf("expected wrong-version error, got %v", err)
	}
}

func FuzzRoundTrip(f *testing.F) {
	opt := &pdf.WriterOptions{HumanReadable: true}

	for _, tc := range roundTripCases {
		w, buf := memfile.NewPDFWriter(f, tc.version, opt)
		rm := pdf.NewResourceManager(w)
		s := *tc.sound
		if s.Data == nil {
			s.Data = inlineSourceWith(tc.sample)
		} else if inline, ok := s.Data.(*InlineSource); ok && inline.WriteData == nil {
			sample := tc.sample
			inline.WriteData = func(out io.Writer) error {
				_, err := out.Write(sample)
				return err
			}
		}
		obj, err := rm.Embed(&s)
		if err != nil {
			continue
		}
		if err := rm.Close(); err != nil {
			continue
		}
		w.GetMeta().Trailer["Quir:E"] = obj
		if err := w.Close(); err != nil {
			continue
		}
		f.Add(buf.Data)
	}

	f.Fuzz(func(t *testing.T, fileData []byte) {
		r, err := pdf.NewReader(bytes.NewReader(fileData), int64(len(fileData)), nil)
		if err != nil {
			t.Skip("invalid PDF")
		}
		objPDF := r.GetMeta().Trailer["Quir:E"]
		if objPDF == nil {
			t.Skip("missing test object")
		}
		x := pdf.NewExtractor(r)
		first, err := Extract(pdf.CursorAt(x, nil), objPDF, false)
		if err != nil {
			t.Skip("malformed sound object")
		}

		// Capture inline samples up-front so the second embed does not
		// depend on the source PDF's stream remaining valid.
		var firstSamples []byte
		var external bool
		if first.IsFile() {
			external = true
		} else {
			rd, err := first.Data.Reader()
			if err != nil {
				t.Skip("first Reader failed")
			}
			firstSamples, err = io.ReadAll(rd)
			rd.Close()
			if err != nil {
				t.Skip("first ReadAll failed")
			}
			first.Data = inlineSourceWith(firstSamples)
		}

		// reading accepts versions the writer cannot reproduce
		version := pdf.GetVersion(r)
		if !version.IsWritable() {
			t.Skip("version cannot be written")
		}

		w, _ := memfile.NewPDFWriter(t, version, nil)
		rm := pdf.NewResourceManager(w)
		obj, err := rm.Embed(first)
		if err != nil {
			if pdf.IsWrongVersion(err) {
				t.Skip("version not supported")
			}
			t.Fatalf("re-embed: %v", err)
		}
		if err := rm.Close(); err != nil {
			t.Fatalf("rm.Close: %v", err)
		}
		w.GetMeta().Trailer["Quir:E"] = obj
		if err := w.Close(); err != nil {
			t.Fatalf("w.Close: %v", err)
		}

		x2 := pdf.NewExtractor(w)
		second, err := Extract(pdf.CursorAt(x2, nil), w.GetMeta().Trailer["Quir:E"], false)
		if err != nil {
			t.Fatalf("second extract: %v", err)
		}

		if diff := cmp.Diff(first, second, cmpopts.IgnoreFields(Sound{}, "Data")); diff != "" {
			t.Errorf("round trip not stable (-first +second):\n%s", diff)
		}

		if external {
			if !second.IsFile() {
				t.Fatalf("external source became %T", second.Data)
			}
			firstSpec, firstFilters := fileSourceInfo(t, first.Data)
			secondSpec, secondFilters := fileSourceInfo(t, second.Data)
			firstExt := &ExternalFileSource{File: firstSpec, Filter: firstFilters}
			secondExt := &ExternalFileSource{File: secondSpec, Filter: secondFilters}
			if diff := cmp.Diff(firstExt, secondExt); diff != "" {
				t.Errorf("external file diverges (-first +second):\n%s", diff)
			}
		} else {
			rd, err := second.Data.Reader()
			if err != nil {
				t.Fatalf("second Reader: %v", err)
			}
			secondSamples, err := io.ReadAll(rd)
			rd.Close()
			if err != nil {
				t.Fatalf("second ReadAll: %v", err)
			}
			if !bytes.Equal(firstSamples, secondSamples) {
				t.Errorf("sample bytes diverge between reads")
			}
		}
	})
}

// TestInlineSourceReader checks that the reader yields the bytes WriteData
// writes in pieces of varying size, following the [io.Reader] contract.
func TestInlineSourceReader(t *testing.T) {
	want := make([]byte, 1<<20)
	for i := range want {
		want[i] = byte(i * 7)
	}
	src := &InlineSource{
		WriteData: func(w io.Writer) error {
			rest := want
			for size := 0; len(rest) > 0; size = (size + 37) % 1000 {
				n := min(size, len(rest))
				if _, err := w.Write(rest[:n]); err != nil {
					return err
				}
				rest = rest[n:]
			}
			return nil
		},
	}

	rc, err := src.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if err := iotest.TestReader(rc, want); err != nil {
		t.Error(err)
	}
}

// TestInlineSourceReaderError checks that an error from WriteData is
// reported after the bytes written before it.
func TestInlineSourceReaderError(t *testing.T) {
	errWrite := errors.New("write failed")
	src := &InlineSource{
		WriteData: func(w io.Writer) error {
			if _, err := w.Write([]byte("abc")); err != nil {
				return err
			}
			return errWrite
		},
	}

	rc, err := src.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if !errors.Is(err, errWrite) {
		t.Errorf("got error %v, want %v", err, errWrite)
	}
	if string(got) != "abc" {
		t.Errorf("got %q, want %q", got, "abc")
	}
}

// TestInlineSourceReaderClose checks that closing the reader early makes the
// pending write fail, so that WriteData returns.
func TestInlineSourceReaderClose(t *testing.T) {
	var returned bool
	var writeErr error
	src := &InlineSource{
		WriteData: func(w io.Writer) error {
			defer func() { returned = true }()
			for {
				if _, err := w.Write([]byte("data")); err != nil {
					writeErr = err
					return err
				}
			}
		},
	}

	rc, err := src.Reader()
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 10)
	if _, err := io.ReadFull(rc, buf); err != nil {
		t.Fatal(err)
	}
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	if !returned {
		t.Error("WriteData still running after Close")
	}
	if writeErr == nil {
		t.Error("pending write succeeded after Close")
	}
}
