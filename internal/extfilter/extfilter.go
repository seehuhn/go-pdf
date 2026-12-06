// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

// Package extfilter reads the filters of stream data stored in an external
// file, for packages which keep these filters separately from the stream.
//
// The root package applies the same rules in its unexported
// externalFilters function, which cannot use this package without an
// import cycle.  Changes to the rules must be made in both places.
package extfilter

import "seehuhn.de/go/pdf"

// PDF 2.0 sections: 7.3.8.2

// ExternalFilters returns the filters which the data of the external file
// named by the /F entry of a stream dictionary is encoded with, as given by
// the /FFilter and /FDecodeParms entries.  External data is never decrypted,
// so a leading Crypt filter is omitted.  The result is nil if there are no
// filters.
//
// Unlike [pdf.GetFilters], this ignores any embedded file stream in the
// file specification.
func ExternalFilters(c pdf.Cursor, dict pdf.Dict) ([]pdf.Filter, error) {
	// a dictionary without /F describes in-file data, so that the
	// /Filter rules apply to the external entries
	filters, err := c.Filters(pdf.Dict{
		"Filter":      dict["FFilter"],
		"DecodeParms": dict["FDecodeParms"],
	})
	if err != nil {
		return nil, err
	}
	if len(filters) > 0 {
		if _, ok := filters[0].(pdf.CryptFilter); ok {
			filters = filters[1:]
		}
	}
	if len(filters) == 0 {
		return nil, nil
	}
	return filters, nil
}
