// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package sound

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// checkWAV reports whether a WAV file can be produced from the metadata of s.
// Errors from malformed sample bytes or stream I/O are still possible.
func (s *Sound) checkWAV() error {
	if s.CompressionFormat != "" {
		return fmt.Errorf("sound: OpenFile: unsupported CompressionFormat %q", string(s.CompressionFormat))
	}
	encoding := s.Encoding
	if encoding == "" {
		encoding = EncodingRaw
	}
	if encoding == EncodingRaw || encoding == EncodingSigned {
		if s.BitsPerSample != 8 && s.BitsPerSample != 16 {
			return fmt.Errorf("sound: OpenFile: unsupported BitsPerSample=%d for %s", s.BitsPerSample, encoding)
		}
	}
	return nil
}

const (
	// wavChunk is the number of input bytes converted at a time.  It is a
	// multiple of every supported sample size.
	wavChunk = 4096

	// maxWAVData is the largest data chunk of a WAV file: the RIFF chunk
	// size, 36 plus the data size, is a 32-bit field.
	maxWAVData = 0xFFFFFFFF - 36
)

// wavReader yields the WAV file for a sound with sample data.  The WAV header
// gives the length of the data, so the first Read decodes the samples once to
// count them.  The samples are then decoded a second time and converted one
// chunk at a time.
type wavReader struct {
	s        *Sound
	encoding Encoding
	bits     int

	started bool
	in      io.ReadCloser // the samples, for the second pass
	left    int64         // input bytes still to convert
	inBuf   []byte
	outBuf  []byte
	out     []byte // output not yet returned by Read
	err     error
}

// Read implements [io.Reader].
func (w *wavReader) Read(p []byte) (int, error) {
	if !w.started {
		w.started = true
		w.err = w.start()
	}
	for len(w.out) == 0 {
		if w.err != nil {
			return 0, w.err
		}
		w.err = w.fill()
	}
	n := copy(p, w.out)
	w.out = w.out[n:]
	return n, nil
}

// Close implements [io.Closer].
func (w *wavReader) Close() error {
	if w.in == nil {
		return nil
	}
	return w.in.Close()
}

// start counts the input bytes, opens the input for the second pass and
// places the WAV header in the output.
func (w *wavReader) start() error {
	s := w.s
	w.encoding = s.Encoding
	if w.encoding == "" {
		w.encoding = EncodingRaw
	}
	w.bits = s.BitsPerSample
	bytesPerSample := int64(w.bits / 8)
	frameSize := bytesPerSample * int64(s.Channels)

	// Each sample becomes two output bytes.  Counting stops one frame past
	// the limit, so that the work is bounded by the WAV size limit.
	maxFrames := maxWAVData / (2 * int64(s.Channels))
	limit := maxFrames * frameSize
	n, err := countBytes(s.Data, limit+frameSize)
	if err != nil {
		return err
	}
	// an incomplete frame at the end is dropped
	n -= n % frameSize
	if n == 0 {
		return errors.New("sound: OpenFile: no complete sample frame")
	}
	if n > limit {
		return errors.New("sound: OpenFile: audio data exceeds 32-bit WAV size limit")
	}

	w.in, err = s.Data.Reader()
	if err != nil {
		return err
	}
	w.left = n
	w.inBuf = make([]byte, wavChunk)
	w.outBuf = make([]byte, 0, 2*wavChunk)
	w.out = wavHeader(uint16(s.Channels), uint32(s.SampleRate), uint32(n/bytesPerSample*2))
	return nil
}

// fill converts the next chunk of input.  It returns [io.EOF] once all
// input is converted.
func (w *wavReader) fill() error {
	if w.left == 0 {
		return io.EOF
	}
	chunk := w.inBuf[:min(int64(len(w.inBuf)), w.left)]
	if _, err := io.ReadFull(w.in, chunk); err != nil {
		// the second pass yields less data than the first
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	w.left -= int64(len(chunk))
	w.out = appendSamples(w.outBuf[:0], chunk, w.encoding, w.bits)
	return nil
}

// countBytes returns the number of bytes src yields, up to limit.
func countBytes(src Source, limit int64) (int64, error) {
	rc, err := src.Reader()
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	return io.Copy(io.Discard, io.LimitReader(rc, limit))
}

// wavHeader returns the 44-byte header of a WAV file with 16-bit PCM samples.
func wavHeader(channels uint16, sampleRate, dataSize uint32) []byte {
	const fmtChunkSize = 16
	const bitsPerSample = 16
	blockAlign := channels * (bitsPerSample / 8)
	byteRate := sampleRate * uint32(blockAlign)

	hdr := make([]byte, 44)
	copy(hdr[0:4], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:8], 36+dataSize)
	copy(hdr[8:12], "WAVE")
	copy(hdr[12:16], "fmt ")
	binary.LittleEndian.PutUint32(hdr[16:20], fmtChunkSize)
	binary.LittleEndian.PutUint16(hdr[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(hdr[22:24], channels)
	binary.LittleEndian.PutUint32(hdr[24:28], sampleRate)
	binary.LittleEndian.PutUint32(hdr[28:32], byteRate)
	binary.LittleEndian.PutUint16(hdr[32:34], blockAlign)
	binary.LittleEndian.PutUint16(hdr[34:36], bitsPerSample)
	copy(hdr[36:40], "data")
	binary.LittleEndian.PutUint32(hdr[40:44], dataSize)
	return hdr
}

// appendSamples decodes the PDF samples in, which hold a whole number of
// samples, and appends them to out as 16-bit signed little-endian samples.
func appendSamples(out, in []byte, encoding Encoding, bits int) []byte {
	put := func(s int16) {
		out = binary.LittleEndian.AppendUint16(out, uint16(s))
	}

	switch encoding {
	case EncodingRaw:
		if bits == 8 {
			for _, b := range in {
				put(int16(int(b)-128) << 8)
			}
		} else { // 16, big-endian
			for i := 0; i+1 < len(in); i += 2 {
				u := uint16(in[i])<<8 | uint16(in[i+1])
				put(int16(int32(u) - 32768))
			}
		}
	case EncodingSigned:
		if bits == 8 {
			for _, b := range in {
				put(int16(int8(b)) << 8)
			}
		} else { // 16, big-endian
			for i := 0; i+1 < len(in); i += 2 {
				put(int16(uint16(in[i])<<8 | uint16(in[i+1])))
			}
		}
	case EncodingMuLaw:
		for _, b := range in {
			put(muLawDecode(b))
		}
	case EncodingALaw:
		for _, b := range in {
			put(aLawDecode(b))
		}
	}
	return out
}

// muLawDecode returns the 16-bit signed PCM sample for a single G.711
// µ-law byte (Sun reference algorithm).
func muLawDecode(b byte) int16 {
	b = ^b
	t := (int16(b&0x0F) << 3) + 0x84
	t <<= (uint(b) & 0x70) >> 4
	if b&0x80 != 0 {
		return 0x84 - t
	}
	return t - 0x84
}

// aLawDecode returns the 16-bit signed PCM sample for a single G.711
// A-law byte (CCITT reference algorithm).
func aLawDecode(b byte) int16 {
	b ^= 0x55
	t := int16(b&0x0F) << 4
	seg := (b >> 4) & 0x07
	switch seg {
	case 0:
		t += 8
	case 1:
		t += 0x108
	default:
		t += 0x108
		t <<= (seg - 1)
	}
	if b&0x80 != 0 {
		return t
	}
	return -t
}
