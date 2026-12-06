// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package opaque

import (
	"fmt"
	"io"
	"maps"
	"slices"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/internal/extfilter"
)

// streamMechanicsKeys are the dict keys which describe how the stream
// data is stored.  They are copied from the source stream;
// [pdf.Copier] replaces the abbreviation /DP by /DecodeParms.  Callers
// must not pass them in the extras argument of [Stream.WriteAt]; doing so
// would clobber the copied values and produce a malformed stream.
var streamMechanicsKeys = []pdf.Name{
	"Length", "Filter", "DecodeParms", "DP", "F", "FFilter", "FDecodeParms",
}

// Stream holds a PDF stream read from a file.
type Stream struct {
	src    *pdf.Extractor
	stream *pdf.Stream

	// dataFilters is the filter chain of the data which Reader decodes:
	// the in-file chain, the /FFilter chain or the chain of an embedded
	// file stream.  A copy carries this chain in every case.
	dataFilters []pdf.Filter

	// storedFilters holds the chains given by /Filter and /FFilter.  A
	// copy carries them where it keeps the /F entry.
	storedFilters []pdf.Filter
}

// ExtractStream wraps a stream read from the source extractor's PDF
// file.  The extractor must remain valid for as long as Stream is
// used.
//
// An error is returned if a filter chain of the stream is malformed, either
// the one for the data in the PDF file or the one for an external file,
// since the stream could then not be written out as a valid stream.
func ExtractStream(x *pdf.Extractor, stream *pdf.Stream) (*Stream, error) {
	// the filters of the data which Reader returns, and the /F entry
	dataFilters, err := pdf.GetFilters(x.R, nil, stream.Dict)
	if err != nil {
		return nil, err
	}

	// WriteAt copies the entries for the data in the PDF file and for an
	// external file, unless the output file inlines the data.
	d := stream.Dict
	inFile, err := pdf.GetFilters(x.R, nil, pdf.Dict{
		"Filter": d["Filter"], "DecodeParms": d["DecodeParms"], "DP": d["DP"],
	})
	if err != nil {
		return nil, err
	}
	external, err := extfilter.ExternalFilters(pdf.CursorAt(x, nil), d)
	if err != nil {
		return nil, err
	}
	return &Stream{
		src:           x,
		stream:        stream,
		dataFilters:   dataFilters,
		storedFilters: slices.Concat(inFile, external),
	}, nil
}

// Reader returns a reader that yields the stream's fully decoded
// bytes, applying the source's filter chain.  The caller must close
// the returned reader.
func (s *Stream) Reader() (io.ReadCloser, error) {
	return pdf.CursorAt(s.src, nil).StreamReader(s.stream)
}

// WriteAt writes the stream to the output of rm, under the reference ref.
// The stream data is copied without decode/re-encode, keeping the
// original filters.
//
// The written stream dictionary consists of the source entries Filter,
// DecodeParms, F, FFilter and FDecodeParms, with indirect references
// translated to the output file, together with the entries in extras.
// If the output file was created with [pdf.WriterOptions.InlineExternal],
// a stream with an /F entry is written with the data this entry leads to,
// and with the filters of that data in place of the five source entries.
// Where this data cannot be read, the five entries are copied as they stand.
// All other source entries are dropped, so extras must give every entry
// the stream should carry.  WriteAt returns an error if extras contains
// Length, Filter, DecodeParms, DP, F, FFilter or FDecodeParms, and a
// [pdf.VersionError] if a filter which the written stream uses, or which an
// embedded file stream it refers to uses, is not available in the PDF
// version of the output file.
func (s *Stream) WriteAt(rm *pdf.EmbedHelper, ref pdf.Reference, extras pdf.Dict) error {
	for _, key := range streamMechanicsKeys {
		if _, ok := extras[key]; ok {
			return fmt.Errorf("opaque.Stream.WriteAt: extras must not contain stream-mechanics key %q", key)
		}
	}

	// The data chain is checked before copying, so that an error leaves
	// the output file unchanged.
	v := pdf.GetVersion(rm.Out())
	if err := checkFilterVersions(s.dataFilters, v); err != nil {
		return err
	}

	// Copying only the stream-mechanics entries avoids copying objects
	// which are referenced by dropped entries.
	src := *s.stream
	src.Dict = pdf.Dict{}
	for _, key := range streamMechanicsKeys {
		if val, ok := s.stream.Dict[key]; ok {
			src.Dict[key] = val
		}
	}

	cp := rm.CopierFrom(s.src)
	copied, err := cp.Copy(&src)
	if err != nil {
		return err
	}
	out := copied.(*pdf.Stream)
	if out.Dict["F"] != nil {
		if err := checkFilterVersions(s.storedFilters, v); err != nil {
			return err
		}
	}
	maps.Copy(out.Dict, extras)
	return rm.Out().Put(ref, out)
}

// checkFilterVersions checks that the filters are available in PDF version
// v.  The data is copied without re-encoding, so the filters are not passed
// to OpenStream, which would check them.  Crypt filters are exempt: the
// copier keeps a crypt filter only if the output file uses crypt filters,
// which requires PDF 1.5 or later.
func checkFilterVersions(filters []pdf.Filter, v pdf.Version) error {
	for _, f := range filters {
		if _, ok := f.(pdf.CryptFilter); ok {
			continue
		}
		if _, _, err := f.Info(v); err != nil {
			return err
		}
	}
	return nil
}
