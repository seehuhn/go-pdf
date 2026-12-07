// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package sound

import (
	"encoding/binary"
	"io"
	"testing"
	"testing/iotest"
)

// makeSound returns a Sound whose inline data is the given bytes.
func makeSound(rate float64, channels, bits int, enc Encoding, data []byte) *Sound {
	return &Sound{
		SampleRate:    rate,
		Channels:      channels,
		BitsPerSample: bits,
		Encoding:      enc,
		Data: &InlineSource{
			WriteData: func(w io.Writer) error {
				_, err := w.Write(data)
				return err
			},
		},
	}
}

func parseHeader(t *testing.T, b []byte) (channels uint16, rate uint32, bits uint16, dataSize uint32) {
	t.Helper()
	if len(b) < 44 {
		t.Fatalf("WAV output too short: %d bytes", len(b))
	}
	if string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		t.Fatalf("missing RIFF/WAVE marker")
	}
	if string(b[12:16]) != "fmt " {
		t.Fatalf("missing fmt  chunk")
	}
	if string(b[36:40]) != "data" {
		t.Fatalf("missing data chunk")
	}
	if got := binary.LittleEndian.Uint16(b[20:22]); got != 1 {
		t.Fatalf("audio format = %d, want 1 (PCM)", got)
	}
	channels = binary.LittleEndian.Uint16(b[22:24])
	rate = binary.LittleEndian.Uint32(b[24:28])
	bits = binary.LittleEndian.Uint16(b[34:36])
	dataSize = binary.LittleEndian.Uint32(b[40:44])
	return
}

// openWAV returns the contents of the WAV file for s.
func openWAV(s *Sound) ([]byte, error) {
	rc, err := s.OpenFile()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func TestOpenFileHeader(t *testing.T) {
	s := makeSound(22050, 2, 16, EncodingSigned, []byte{0, 0, 0, 0})
	buf, err := openWAV(s)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	channels, rate, bits, dataSize := parseHeader(t, buf)
	if channels != 2 || rate != 22050 || bits != 16 {
		t.Errorf("header = (channels=%d, rate=%d, bits=%d), want (2, 22050, 16)", channels, rate, bits)
	}
	// 4 input bytes / 2 (16-bit input) = 2 samples; 2 samples * 2 (16-bit output) = 4
	if dataSize != 4 {
		t.Errorf("data size = %d, want 4", dataSize)
	}
	if int(dataSize)+44 != len(buf) {
		t.Errorf("file size = %d, want %d", len(buf), dataSize+44)
	}
}

func TestOpenFileSampleDecodingRaw8(t *testing.T) {
	// 8-bit unsigned with values 0, 128, 255 → s16 -32768, 0, 32512
	in := []byte{0, 128, 255}
	want := []int16{-32768, 0, 32512}
	checkSamples(t, makeSound(8000, 1, 8, EncodingRaw, in), want)
}

func TestOpenFileSampleDecodingRaw16(t *testing.T) {
	// big-endian unsigned 16-bit: 0x0000, 0x8000, 0xFFFF
	in := []byte{0x00, 0x00, 0x80, 0x00, 0xFF, 0xFF}
	want := []int16{-32768, 0, 32767}
	checkSamples(t, makeSound(8000, 1, 16, EncodingRaw, in), want)
}

func TestOpenFileSampleDecodingSigned8(t *testing.T) {
	in := []byte{0x80, 0x00, 0x7F} // -128, 0, 127
	want := []int16{-32768, 0, 32512}
	checkSamples(t, makeSound(8000, 1, 8, EncodingSigned, in), want)
}

func TestOpenFileSampleDecodingSigned16(t *testing.T) {
	in := []byte{0x80, 0x00, 0x00, 0x00, 0x7F, 0xFF}
	want := []int16{-32768, 0, 32767}
	checkSamples(t, makeSound(8000, 1, 16, EncodingSigned, in), want)
}

func TestOpenFileSampleDecodingMuLaw(t *testing.T) {
	// Hand-computed reference values from the Sun µ-law algorithm.
	// Each input exercises a different segment/mantissa/sign so that a
	// regression in muLawDecode would shift at least one expected value:
	//   0xFF: positive zero (seg 0, mant 0, +)              →     0
	//   0x7F: negative zero (seg 0, mant 0, −)              →     0
	//   0x70: smallest-magnitude negative in seg 0          →  −120
	//   0x00: largest-magnitude negative (seg 7, mant 15)   → −32124
	//   0x80: largest-magnitude positive (seg 7, mant 15)   → +32124
	//   0xAA: seg 5, mant 5, positive                       →  +5372
	in := []byte{0xFF, 0x7F, 0x70, 0x00, 0x80, 0xAA}
	want := []int16{0, 0, -120, -32124, 32124, 5372}
	checkSamples(t, makeSound(8000, 1, 8, EncodingMuLaw, in), want)
}

func TestOpenFileSampleDecodingALaw(t *testing.T) {
	// Hand-computed reference values from the CCITT G.711 A-law
	// algorithm.  A-law has no exact zero — its canonical zero codes
	// decode to ±8.
	//   0xD5: positive zero (seg 0, mant 0, +)              →     +8
	//   0x55: negative zero                                 →     −8
	//   0xAA: largest-magnitude positive (seg 7, mant 15)   → +32256
	//   0x2A: largest-magnitude negative                    → −32256
	//   0xE5: seg 3, mant 0, positive                       →  +1056
	in := []byte{0xD5, 0x55, 0xAA, 0x2A, 0xE5}
	want := []int16{8, -8, 32256, -32256, 1056}
	checkSamples(t, makeSound(8000, 1, 8, EncodingALaw, in), want)
}

func TestOpenFileRejectsCompression(t *testing.T) {
	s := makeSound(8000, 1, 8, EncodingRaw, []byte{0, 1, 2})
	s.CompressionFormat = "GZip"
	if _, err := openWAV(s); err == nil {
		t.Fatal("expected error for set CompressionFormat")
	}
}

// TestOpenFilePartialFrame checks that an incomplete frame at the end of the
// samples is dropped.
func TestOpenFilePartialFrame(t *testing.T) {
	// partial sample
	in := []byte{0x7F, 0xFF, 0x12}
	checkSamples(t, makeSound(8000, 1, 16, EncodingSigned, in), []int16{32767})

	// complete sample, but partial stereo frame
	in = []byte{0x80, 0x7F, 0x00}
	checkSamples(t, makeSound(8000, 2, 8, EncodingSigned, in), []int16{-32768, 32512})

	// partial sample and partial frame
	in = []byte{0x7F, 0xFF, 0x80, 0x00, 0x00, 0x00, 0x12}
	checkSamples(t, makeSound(8000, 2, 16, EncodingSigned, in), []int16{32767, -32768})
}

func TestOpenFileNoCompleteFrame(t *testing.T) {
	s := makeSound(8000, 2, 16, EncodingSigned, []byte{0, 1, 2})
	if _, err := openWAV(s); err == nil {
		t.Fatal("expected error without a complete frame")
	}
}

func TestOpenFileRejectsUnsupportedBits(t *testing.T) {
	s := makeSound(8000, 1, 12, EncodingSigned, []byte{0, 1, 2})
	if _, err := openWAV(s); err == nil {
		t.Fatal("expected error for 12-bit input")
	}
}

func TestOpenFileRejectsMuLaw16(t *testing.T) {
	s := makeSound(8000, 1, 16, EncodingMuLaw, []byte{0, 1, 2, 3})
	if _, err := openWAV(s); err == nil {
		t.Fatal("expected error for µ-law at 16 bits")
	}
}

// checkSamples writes the sound to a WAV blob and verifies the sample
// portion (after the 44-byte header) matches want as int16 little-endian.
func checkSamples(t *testing.T, s *Sound, want []int16) {
	t.Helper()
	buf, err := openWAV(s)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	body := buf[44:]
	if len(body) != len(want)*2 {
		t.Fatalf("body length = %d, want %d", len(body), len(want)*2)
	}
	for i, w := range want {
		got := int16(binary.LittleEndian.Uint16(body[2*i : 2*i+2]))
		if got != w {
			t.Errorf("sample %d = %d, want %d", i, got, w)
		}
	}
}

// TestOpenFileLong checks a sound whose samples span several conversion
// chunks, and that the reader follows the [io.Reader] contract.
func TestOpenFileLong(t *testing.T) {
	const n = 5000 // 16-bit samples
	in := make([]byte, 2*n)
	want := make([]int16, n)
	for i := range want {
		want[i] = int16(i*13 - 30000)
		binary.BigEndian.PutUint16(in[2*i:], uint16(want[i]))
	}
	s := makeSound(8000, 2, 16, EncodingSigned, in)
	checkSamples(t, s, want)

	content, err := openWAV(s)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := s.OpenFile()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if err := iotest.TestReader(rc, content); err != nil {
		t.Error(err)
	}
}

func TestOpenFileNoData(t *testing.T) {
	s := makeSound(8000, 1, 8, EncodingRaw, nil)
	if _, err := openWAV(s); err == nil {
		t.Fatal("expected error for empty sample data")
	}
}
