// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package extfilter

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/internal/debug/mock"
)

func TestExternalFilters(t *testing.T) {
	tests := []struct {
		name string
		dict pdf.Dict
		want []pdf.Name
	}{
		{"none", pdf.Dict{"F": pdf.String("x.bin")}, nil},
		{"in-file filter only", pdf.Dict{
			"F":      pdf.String("x.bin"),
			"Filter": pdf.Name("ASCIIHexDecode"),
		}, nil},
		{"single", pdf.Dict{
			"F":       pdf.String("x.bin"),
			"Filter":  pdf.Name("ASCIIHexDecode"),
			"FFilter": pdf.Name("FlateDecode"),
		}, []pdf.Name{"FlateDecode"}},
		{"array", pdf.Dict{
			"F":       pdf.String("x.bin"),
			"FFilter": pdf.Array{pdf.Name("ASCIIHexDecode"), pdf.Name("FlateDecode")},
		}, []pdf.Name{"ASCIIHexDecode", "FlateDecode"}},
		{"crypt omitted", pdf.Dict{
			"F":       pdf.String("x.bin"),
			"FFilter": pdf.Array{pdf.Name("Crypt"), pdf.Name("FlateDecode")},
		}, []pdf.Name{"FlateDecode"}},
		{"crypt only", pdf.Dict{
			"F":       pdf.String("x.bin"),
			"FFilter": pdf.Name("Crypt"),
		}, nil},
		{"embedded file ignored", pdf.Dict{
			"F": pdf.Dict{
				"F":  pdf.String("x.bin"),
				"EF": pdf.Dict{"F": pdf.NewReference(1, 0)},
			},
			"FFilter": pdf.Name("LZWDecode"),
		}, []pdf.Name{"LZWDecode"}},
	}
	c := pdf.CursorAt(pdf.NewExtractor(mock.Getter), nil)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			filters, err := ExternalFilters(c, test.dict)
			if err != nil {
				t.Fatal(err)
			}
			var got []pdf.Name
			for _, f := range filters {
				name, _, err := f.Info(pdf.V2_0)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, name)
			}
			if diff := cmp.Diff(test.want, got); diff != "" {
				t.Errorf("wrong filters (-want +got):\n%s", diff)
			}
			if test.want == nil && filters != nil {
				t.Errorf("got %#v, want nil", filters)
			}
		})
	}
}

func TestExternalFiltersMalformed(t *testing.T) {
	c := pdf.CursorAt(pdf.NewExtractor(mock.Getter), nil)
	dict := pdf.Dict{
		"F":       pdf.String("x.bin"),
		"FFilter": pdf.Integer(1),
	}
	if _, err := ExternalFilters(c, dict); !pdf.IsMalformed(err) {
		t.Errorf("got %v, want a malformed-file error", err)
	}
}
