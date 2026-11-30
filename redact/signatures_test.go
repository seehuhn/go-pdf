// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package redact

import (
	"testing"

	"seehuhn.de/go/pdf"
)

func TestHasSignatures(t *testing.T) {
	signed := func(b *formPage) pdf.Dict {
		return b.widget(rect(10, 10, 60, 30), "sig", pdf.Dict{
			"FT": pdf.Name("Sig"), "T": pdf.String("sign"),
			"V": pdf.Dict{"Type": pdf.Name("Sig"), "Name": pdf.String("SIGNER")},
		})
	}
	unsigned := func(b *formPage) pdf.Dict {
		return b.widget(rect(10, 10, 60, 30), "sig", pdf.Dict{
			"FT": pdf.Name("Sig"), "T": pdf.String("sign"),
		})
	}

	cases := []struct {
		name  string
		build func(b *formPage) pdf.Array
		want  bool
	}{
		{"in fields", func(b *formPage) pdf.Array {
			b.form(b.put(signed(b)))
			return nil
		}, true},
		{"widget only", func(b *formPage) pdf.Array {
			return pdf.Array{b.put(signed(b))}
		}, true},
		{"widget only with form", func(b *formPage) pdf.Array {
			b.form()
			return pdf.Array{b.put(signed(b))}
		}, true},
		{"no value", func(b *formPage) pdf.Array {
			sig := b.put(unsigned(b))
			b.form(sig)
			return pdf.Array{sig}
		}, false},
		{"no form", func(b *formPage) pdf.Array {
			return pdf.Array{b.put(b.widget(rect(10, 10, 60, 30), "plain", nil))}
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := formPageDoc(t, c.build)
			got, err := HasSignatures(in)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}
