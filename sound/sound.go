// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package sound

import (
	"errors"
	"fmt"
	"io"
	"iter"
	"math"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/file"
	"seehuhn.de/go/pdf/internal/extfilter"
	"seehuhn.de/go/pdf/opaque"
)

// PDF 2.0 sections: 13.3

// Sound represents a PDF sound object: a stream containing audio sample data
// to be played by a sound annotation or sound action.
//
// For maximum portability across PDF processors, the PDF specification
// recommends:
//
//   - SampleRate: 8000, 11025, or 22050 samples per second
//   - Channels: 1 or 2
//   - BitsPerSample: 8 or 16
//   - Encoding: [EncodingRaw], [EncodingSigned], or [EncodingMuLaw]
//
// When Encoding is [EncodingMuLaw], SampleRate should be 8000, Channels 1,
// and BitsPerSample 8.  When Encoding is [EncodingRaw] or [EncodingSigned],
// SampleRate should be 11025 or 22050.  These values are recommendations
// only and are not enforced.
type Sound struct {
	// SampleRate is the sampling rate, in samples per second per channel.
	// Must be greater than zero.  For a sound file, see [Sound.IsFile], the
	// value zero is allowed too, and means that no sampling rate is given.
	SampleRate float64

	// Channels is the number of sound channels.  Must be set to a
	// positive value.  In the PDF representation a missing /C entry
	// stands for 1, but the Go field always carries an explicit count.
	Channels int

	// BitsPerSample is the number of bits per sample value per channel.
	// Must be set to a positive value.  In the PDF representation a
	// missing /B entry stands for 8, but the Go field always carries an
	// explicit count.
	BitsPerSample int

	// Encoding specifies the sample encoding format.  It must be one of
	// the named [Encoding] constants or the zero value (treated as
	// [EncodingRaw] on write).
	Encoding Encoding

	// CompressionFormat (optional) names a sound compression format
	// applied to the sample data.  This is independent of the stream
	// filter chain.  The PDF specification defines no standard values.
	CompressionFormat pdf.Name

	// CompressionParams (optional) holds parameters specific to the
	// sound compression format.  References inside the wrapped value
	// are translated when the Sound is embedded into a different file.
	CompressionParams *opaque.Object

	// Data is the source of the sound data.  Use [InlineSource] for
	// samples stored inside the PDF file or [ExternalFileSource] for
	// a sound file stored outside the PDF file.  The source returned by
	// [Extract] for a sound read from a PDF file keeps the stream encoding.
	Data Source
}

// Source supplies the data for a [Sound].  The two user-facing
// implementations are [InlineSource] and [ExternalFileSource].  Other
// implementations are returned by [Extract] for sounds read from
// a PDF file; they preserve the original stream encoding on re-write.
type Source interface {
	// Reader returns a reader that yields the decoded sample bytes.
	// If the data is a sound file rather than samples, see [Sound.IsFile],
	// an error is returned.  Use [Sound.OpenFile] to read a sound file.
	// The caller closes the reader.
	Reader() (io.ReadCloser, error)

	// WriteStream opens the sound data stream on ref, writes its body,
	// and adds any source-specific entries to dict (such as the F
	// entry for an external file specification) before opening the
	// stream.
	//
	// User code does not normally call WriteStream directly; it is
	// invoked by [(*Sound).Embed].
	WriteStream(e *pdf.EmbedHelper, ref pdf.Reference, dict pdf.Dict) error
}

// InlineSource holds sound sample data stored inside the PDF file.
type InlineSource struct {
	// WriteData writes the sample bytes (post-decode) to w.
	// It must not be nil.  It is called each time the sound is embedded or
	// its samples are read, and must write the same bytes each time.  It
	// must return once a write to w fails.
	WriteData func(w io.Writer) error

	// Filter is the stream filter chain applied to the sample bytes
	// before they are written to the PDF file.
	Filter []pdf.Filter
}

// Reader implements [Source].  The samples are produced as the reader is
// read: WriteData runs during calls to Read, never concurrently with the
// caller, and an error it returns is reported by Read.  Closing the reader
// before the end makes the pending write to w fail.
func (s *InlineSource) Reader() (io.ReadCloser, error) {
	if s.WriteData == nil {
		return nil, errors.New("sound: InlineSource.WriteData is nil")
	}
	r := &inlineReader{}
	r.next, r.stop = iter.Pull(func(yield func([]byte) bool) {
		r.writeErr = s.WriteData(yieldWriter(yield))
	})
	return r, nil
}

// inlineReader turns the writes of InlineSource.WriteData into reads.
type inlineReader struct {
	next     func() ([]byte, bool)
	stop     func()
	writeErr error  // the result of WriteData
	buf      []byte // the part of the current write not yet read
	err      error  // the error for all further reads
}

// Read implements [io.Reader].
func (r *inlineReader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		chunk, ok := r.next()
		if !ok {
			r.err = r.writeErr
			if r.err == nil {
				r.err = io.EOF
			}
			continue
		}
		r.buf = chunk
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

// Close implements [io.Closer].
func (r *inlineReader) Close() error {
	r.stop()
	r.buf = nil
	if r.err == nil {
		r.err = errReaderClosed
	}
	return nil
}

// errReaderClosed is the error of a read or of a pending write after the
// reader was closed.
var errReaderClosed = errors.New("sound: reader closed")

// yieldWriter passes each write to an iter.Pull consumer.  The slice stays
// valid while the consumer reads it, since Write returns only when the
// consumer asks for the next one.
type yieldWriter func([]byte) bool

// Write implements [io.Writer].
func (y yieldWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if !y(p) {
		return 0, errReaderClosed
	}
	return len(p), nil
}

// WriteStream implements [Source].
func (s *InlineSource) WriteStream(e *pdf.EmbedHelper, ref pdf.Reference, dict pdf.Dict) error {
	if s.WriteData == nil {
		return errors.New("sound: InlineSource.WriteData is nil")
	}
	stm, err := e.Out().OpenStream(ref, dict, s.Filter...)
	if err != nil {
		return err
	}
	if err := s.WriteData(stm); err != nil {
		stm.Close()
		return err
	}
	return stm.Close()
}

// ExternalFileSource is used to write a sound whose data is a sound file
// stored outside the stream.  The file format must be self-describing (e.g.
// AIFF, RIFF/.wav, or .au); the PDF processor does not interpret
// format-specific parameters from the [Sound] dictionary in this case.
//
// A sound read from a PDF file does not use this type.  To read the sound
// file, use [Sound.OpenFile].
type ExternalFileSource struct {
	// File describes the external sound file.  It must not be nil.
	File *file.Specification

	// Filter (optional) lists the filters which the contents of the
	// external file are encoded with, from outermost to innermost.  Decoding
	// the contents with these filters yields the sound file.  External data
	// is never encrypted, so Crypt filters cannot be used.
	//
	// This corresponds to the /FFilter and /FDecodeParms entries in the PDF
	// stream dictionary.
	Filter []pdf.Filter
}

// Reader implements [Source].  The external file holds a self-describing
// sound file rather than sample bytes, so Reader always returns an error.
func (s *ExternalFileSource) Reader() (io.ReadCloser, error) {
	return nil, errors.New("sound: cannot read sample data from ExternalFileSource")
}

// WriteStream implements [Source].
func (s *ExternalFileSource) WriteStream(e *pdf.EmbedHelper, ref pdf.Reference, dict pdf.Dict) error {
	if s.File == nil {
		return errors.New("sound: ExternalFileSource.File is nil")
	}
	return pdf.PutExternalStream(e, ref, dict, s.File, s.Filter...)
}

// streamSource is the [Source] implementation returned by [Extract] for
// sounds read from a PDF file.  It delegates to [opaque.Stream] for
// both decoded reads and verbatim cross-file re-emission, so internal
// references in /Filter and /DecodeParms are translated correctly
// when the sound moves between files.
type streamSource struct {
	inner *opaque.Stream
}

// Reader implements [Source] by decoding the source stream through its
// filter chain.
func (s *streamSource) Reader() (io.ReadCloser, error) {
	return s.inner.Reader()
}

// WriteStream implements [Source] by copying the raw, still-encoded
// stream bytes verbatim to the destination.
func (s *streamSource) WriteStream(e *pdf.EmbedHelper, ref pdf.Reference, dict pdf.Dict) error {
	return s.inner.WriteAt(e, ref, dict)
}

// Extract reads a sound object from the PDF file.  The isDirect parameter
// is accepted for signature uniformity but ignored, because sound objects
// are always indirect stream objects.
//
// Extract aborts with an error if a sound with sample data has a missing or
// invalid /R entry.  For a sound file (see [Sound.IsFile]), such an entry
// gives a SampleRate of zero.  Invalid values of the optional entries, such
// as zero or absurdly large Channels or BitsPerSample, are read as though
// the entry were absent.
// Unknown Encoding values are substituted with the default EncodingRaw.
// For [EncodingMuLaw] and [EncodingALaw], a BitsPerSample other than 8 is
// dropped.  The result always passes [Sound.Validate].
func Extract(c pdf.Cursor, obj pdf.Object, _ bool) (*Sound, error) {
	stream, err := c.Stream(obj)
	if err != nil {
		return nil, err
	} else if stream == nil {
		return nil, pdf.Error("missing sound stream")
	}
	if err := c.CheckDictType(stream.Dict, "Sound"); err != nil {
		return nil, err
	}

	res := &Sound{
		Channels:      1, // PDF default for missing /C
		BitsPerSample: 8, // PDF default for missing /B
		Encoding:      EncodingRaw,
	}

	// ExternalFile (F) — optional.  When present, the stream data is a
	// self-describing sound file stored outside the stream.  A reference to
	// a malformed or undefined object counts as null.
	fileEntry, err := pdf.Optional(c.Resolve(stream.Dict["F"]))
	if err != nil {
		return nil, err
	}
	isFile := fileEntry != nil

	// SampleRate (R) — required for sample data, where there is no value to
	// repair it to.  A sound file describes itself, so an invalid /R is
	// dropped there.
	r, err := pdf.Optional(c.Number(stream.Dict["R"]))
	if err != nil {
		return nil, err
	}
	if r > 0 && r <= maxSampleRate {
		res.SampleRate = r
	} else if !isFile {
		return nil, pdf.Errorf("invalid sound sample rate %g", r)
	}

	// Channels (C) — optional in PDF, default 1.  A value which is not a
	// number, or is outside the supported range, is dropped.
	if ch, err := c.Integer(stream.Dict["C"]); err == nil {
		if ch > 0 && ch <= maxChannels {
			res.Channels = int(ch)
		}
	} else if pdf.IsReadError(err) {
		return nil, err
	}

	// BitsPerSample (B) — optional in PDF, default 8.  Same handling
	// as /C.
	if b, err := c.Integer(stream.Dict["B"]); err == nil {
		if b > 0 && b <= maxBitsPerSample {
			res.BitsPerSample = int(b)
		}
	} else if pdf.IsReadError(err) {
		return nil, err
	}

	// Encoding (E) — optional, default Raw; unknown names ignored.
	if enc, err := pdf.Optional(c.Name(stream.Dict["E"])); err != nil {
		return nil, err
	} else if enc != "" {
		switch Encoding(enc) {
		case EncodingRaw, EncodingSigned, EncodingMuLaw, EncodingALaw:
			res.Encoding = Encoding(enc)
		}
	}
	// μ-law and A-law samples have 8 bits by definition, so any other /B
	// is dropped
	if res.Encoding == EncodingMuLaw || res.Encoding == EncodingALaw {
		res.BitsPerSample = 8
	}

	// CompressionFormat (CO) — optional, opaque.
	if co, err := pdf.Optional(c.Name(stream.Dict["CO"])); err != nil {
		return nil, err
	} else if co != "" {
		res.CompressionFormat = co
	}

	// CompressionParams (CP) — optional, opaque.  References inside CP
	// are translated to the destination on Embed.
	if cp := stream.Dict["CP"]; cp != nil {
		res.CompressionParams = opaque.Extract(c.Extractor(), cp)
	}

	// For a sound file the stream body is ignored.  An /F entry which is not
	// a usable file specification leaves the data unavailable; the body is
	// never used in its place.
	if isFile {
		src := &fileSource{x: c.Extractor(), stream: stream}
		spec, err := c.DecodeOptional(stream.Dict["F"], file.ExtractSpecification)
		if err != nil {
			return nil, err
		}
		filters, err := extfilter.ExternalFilters(c, stream.Dict)
		if err != nil && !pdf.IsMalformed(err) {
			return nil, err
		}
		if spec != nil && err == nil {
			src.spec = spec
			src.filters = filters
		}
		res.Data = src
	} else {
		inner, err := opaque.ExtractStream(c.Extractor(), stream)
		if err != nil {
			return nil, err
		}
		res.Data = &streamSource{inner: inner}
	}

	return res, nil
}

// Plausibility limits for sound metadata.  These are tighter than the
// WAV-format limits: any real sound annotation falls well inside them,
// so values outside indicate a malformed or hostile file.
const (
	// maxChannels accommodates immersive audio layouts (Dolby Atmos and
	// similar) up to 16 channels, well beyond the 7.1 ceiling of common
	// surround formats and the 1–2 channels recommended by the PDF
	// specification.  This is a sanity bound, not a spec limit.
	maxChannels      = 16
	maxBitsPerSample = 32      // covers all common PCM bit depths
	maxSampleRate    = 1 << 20 // 1 MHz, well above any consumer audio rate
)

// Validate reports whether s holds plausible metadata for a PDF sound
// object.  It checks that SampleRate is positive, finite and within
// realistic bounds (a sound file may also give zero), that Channels lies in
// 1–16, that BitsPerSample lies in 1–32, that Encoding is one of the named
// constants (or empty, treated as Raw on write), and that Data is non-nil.
// When Encoding is [EncodingMuLaw] or [EncodingALaw], BitsPerSample must be
// 8: those are 8-bit-by-definition G.711 codecs.
func (s *Sound) Validate() error {
	if !(s.SampleRate == 0 && s.IsFile()) {
		if s.SampleRate <= 0 || math.IsNaN(s.SampleRate) || math.IsInf(s.SampleRate, 0) {
			return errors.New("sound: SampleRate must be positive and finite")
		}
		if s.SampleRate > maxSampleRate {
			return fmt.Errorf("sound: implausible SampleRate %g", s.SampleRate)
		}
	}
	if s.Channels <= 0 || s.Channels > maxChannels {
		return fmt.Errorf("sound: invalid Channels %d", s.Channels)
	}
	if s.BitsPerSample <= 0 || s.BitsPerSample > maxBitsPerSample {
		return fmt.Errorf("sound: invalid BitsPerSample %d", s.BitsPerSample)
	}
	switch s.Encoding {
	case "", EncodingRaw, EncodingSigned:
		// valid; bit depth unconstrained at the object level
	case EncodingMuLaw, EncodingALaw:
		if s.BitsPerSample != 8 {
			return fmt.Errorf("sound: %s requires BitsPerSample=8 (got %d)", s.Encoding, s.BitsPerSample)
		}
	default:
		return fmt.Errorf("sound: invalid Encoding %q", string(s.Encoding))
	}
	if s.Data == nil {
		return errors.New("sound: Data is required")
	}
	return nil
}

// Embed writes the sound object to the PDF file as an indirect stream
// object and returns a reference to it.
func (s *Sound) Embed(e *pdf.EmbedHelper) (pdf.Native, error) {
	if err := pdf.CheckVersion(e.Out(), "sound object", pdf.V1_2); err != nil {
		return nil, err
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}

	dict := pdf.Dict{}
	if s.SampleRate != 0 {
		dict["R"] = pdf.Number(s.SampleRate)
	}
	if e.Out().GetOptions().HasAny(pdf.OptDictTypes) {
		dict["Type"] = pdf.Name("Sound")
	}
	if s.Channels != 1 {
		dict["C"] = pdf.Integer(s.Channels)
	}
	if s.BitsPerSample != 8 {
		dict["B"] = pdf.Integer(s.BitsPerSample)
	}
	if s.Encoding != "" && s.Encoding != EncodingRaw {
		dict["E"] = pdf.Name(s.Encoding)
	}
	if s.CompressionFormat != "" {
		dict["CO"] = s.CompressionFormat
	}
	if s.CompressionParams != nil {
		cp, err := e.Embed(s.CompressionParams)
		if err != nil {
			return nil, err
		}
		dict["CP"] = cp
	}

	ref := e.Alloc()
	if err := s.Data.WriteStream(e, ref, dict); err != nil {
		return nil, err
	}
	return ref, nil
}

// Encoding identifies the sample encoding of a sound object.
type Encoding pdf.Name

// Sample encoding formats defined by the PDF specification.
const (
	// EncodingRaw is unspecified or unsigned values in the range 0 to 2^B-1.
	EncodingRaw Encoding = "Raw"

	// EncodingSigned is two's-complement signed values.
	EncodingSigned Encoding = "Signed"

	// EncodingMuLaw is mu-law-encoded samples.
	EncodingMuLaw Encoding = "muLaw"

	// EncodingALaw is A-law-encoded samples.
	EncodingALaw Encoding = "ALaw"
)
