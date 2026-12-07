// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package sound

import (
	"errors"
	"io"
	"maps"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/file"
)

// OpenFile returns a reader for the sound as a self-describing sound file.
// The caller closes the reader.
//
// If the sound data is a sound file, see [Sound.IsFile], the reader yields the
// decoded file unchanged.  This requires a sound read from a PDF file: a
// sound whose Data is an [ExternalFileSource] cannot be opened.
//
// Otherwise the reader yields a RIFF/WAVE file with 16-bit signed
// little-endian PCM samples, converted from any of the four PDF sample
// encodings.  The sample rate and channel count are preserved, and stereo
// samples are interleaved.  An incomplete frame (one sample for each
// channel) at the end of the samples is dropped.  Only 8- and 16-bit Raw and
// Signed samples are supported, and sounds with a CompressionFormat are not.
//
// OpenFile checks the metadata.  For a WAV file, errors in the sample data
// are reported by Read, and the first Read decodes all samples once to find
// their length.  If the sound file is not available, for example because the
// external file cannot be opened, the error wraps [pdf.ErrExternalUnavailable].
func (s *Sound) OpenFile() (io.ReadCloser, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	switch d := s.Data.(type) {
	case fileHolder:
		return d.openFile()
	case *ExternalFileSource:
		return nil, errors.New("sound: OpenFile: cannot open ExternalFileSource")
	}
	if err := s.checkWAV(); err != nil {
		return nil, err
	}
	return &wavReader{s: s}, nil
}

// IsFile reports whether the sound data is a self-describing sound file
// (a stream with an /F entry), as opposed to samples described by the other
// fields of s.  For a sound file, SampleRate, Channels, BitsPerSample and
// Encoding do not describe the data.
func (s *Sound) IsFile() bool {
	switch s.Data.(type) {
	case fileHolder, *ExternalFileSource:
		return true
	}
	return false
}

// fileHolder is implemented by the sources which hold a sound file.
type fileHolder interface {
	openFile() (io.ReadCloser, error)
}

// fileSource is the [Source] implementation returned by [Extract] for sounds
// with an /F entry.  The decoded stream data is a self-describing sound file.
type fileSource struct {
	x      *pdf.Extractor
	stream *pdf.Stream // read by openFile

	// spec and filters are the /F entry and the /FFilter chain as read.  If
	// spec is nil, these entries cannot be read and are written as they
	// stand.
	spec    *file.Specification
	filters []pdf.Filter
}

// Reader implements [Source].  The data is a sound file rather than sample
// bytes, so Reader always returns an error.
func (s *fileSource) Reader() (io.ReadCloser, error) {
	return nil, errors.New("sound: cannot read sample data from a sound file")
}

// openFile opens the decoded sound file.
func (s *fileSource) openFile() (io.ReadCloser, error) {
	return pdf.CursorAt(s.x, nil).StreamReader(s.stream)
}

// WriteStream implements [Source].  The file specification and the filters
// are written, and the stream has no data of its own.  The data is never
// stored in the stream: the sound file which the stream refers to would
// then be read as samples.
func (s *fileSource) WriteStream(e *pdf.EmbedHelper, ref pdf.Reference, dict pdf.Dict) error {
	if s.spec != nil {
		return pdf.PutExternalStream(e, ref, dict, s.spec, s.filters...)
	}

	raw := pdf.Dict{}
	for _, key := range externalKeys {
		if val, ok := s.stream.Dict[key]; ok {
			raw[key] = val
		}
	}
	copied, err := e.CopierFrom(s.x).Copy(raw)
	if err != nil {
		return err
	}
	out := copied.(pdf.Dict)
	maps.Copy(out, dict)
	return e.Out().Put(ref, pdf.NewStream(out, nil))
}

// externalKeys are the entries of a stream dictionary which describe data
// stored outside the PDF file.
var externalKeys = []pdf.Name{"F", "FFilter", "FDecodeParms"}
