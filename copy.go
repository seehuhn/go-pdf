// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"io"
	"maps"
)

// Copy writes a new PDF file to w which holds the document behind src.
//
// The file holds the document catalog and the document information
// dictionary, with the entries which [Catalog] and [Info] represent, the
// trailer entries with private (second-class or third-class) names, and every
// object reachable from these.  Other catalog, information dictionary and
// trailer entries are not copied, and neither are objects which cannot be
// reached.  Streams are copied as stored, without decoding or re-encoding
// their data.
//
// The file has the version which src reports, or the lowest later version
// which allows every entry of the catalog and of the information dictionary.
//
// The file identifier and the document metadata stream are taken from opt if
// these are set there, and otherwise from src.  The identifier of src is used
// if it has two parts, the file is not PDF 1.0 and, from PDF 2.0 on, each part
// is at least 16 bytes long; otherwise the writer generates one where the file
// needs it.
//
// Encryption is decided by opt alone: if opt is nil or sets no password, the
// copy is not encrypted, even if the source is.  If opt sets a password but
// no metadata stream, the metadata of src is encrypted with the rest of the
// file.
//
// If the version or the options are invalid, nothing is written to w.  After
// any other error, w may hold an incomplete file.
func Copy(w io.Writer, src Getter, opt *WriterOptions) error {
	meta := src.GetMeta()

	v := max(meta.Version, meta.Catalog.MinVersion())
	if meta.Info != nil {
		v = max(v, meta.Info.MinVersion())
	}

	var o WriterOptions
	if opt != nil {
		o = *opt
	}
	if o.DocumentMetadata == nil {
		o.DocumentMetadata = meta.Catalog.Metadata
		if o.UserPassword != "" || o.OwnerPassword != "" {
			o.DocumentMetadata = encryptableMetadata(o.DocumentMetadata)
		}
	}
	if o.ID == nil && idFitsVersion(meta.ID, v) {
		o.ID = meta.ID
	}

	out, err := NewWriter(w, v, &o)
	if err != nil {
		return err
	}
	cp := NewCopier(out, src)

	// the catalog dictionary refers to objects of the source; metadata and
	// version are handled by the writer
	cat := *meta.Catalog
	cat.Metadata = nil
	cat.Version = 0
	native, err := cat.Encode(out.rm)
	if err != nil {
		return err
	}
	catDict, err := cp.CopyDict(native.(Dict))
	if err != nil {
		return err
	}
	newCat, err := NewCursor(out).Decode(catDict, DecodeCatalog)
	if err != nil {
		return err
	}
	newCat.Metadata = out.meta.Catalog.Metadata
	out.meta.Catalog = newCat

	out.meta.Info = meta.Info

	private := Dict{}
	for key, val := range meta.Trailer {
		if key.isSecondClassName() || key.isThirdClassName() {
			private[key] = val
		}
	}
	if len(private) > 0 {
		private, err = cp.CopyDict(private)
		if err != nil {
			return err
		}
		maps.Copy(out.meta.Trailer, private)
	}

	return out.Close()
}

// encryptableMetadata returns a copy of m which the writer encrypts like the
// rest of the file.
func encryptableMetadata(m *MetadataStream) *MetadataStream {
	if m == nil {
		return nil
	}
	packet := *m.Data
	packet.PadToLength = 0
	return &MetadataStream{Data: &packet}
}

// idFitsVersion reports whether id can be used as the file identifier of a
// file with version v.
func idFitsVersion(id [][]byte, v Version) bool {
	if len(id) != 2 || v == V1_0 {
		return false
	}
	if v >= V2_0 {
		for _, part := range id {
			if len(part) < 16 {
				return false
			}
		}
	}
	return true
}
