// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf_test

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"seehuhn.de/go/pdf"
)

// invalidWriterArgs lists versions and options which NewWriter rejects.
func invalidWriterArgs(t *testing.T) map[string]struct {
	v   pdf.Version
	opt *pdf.WriterOptions
} {
	padded := newMetadata(t, "x")
	padded.Data.PadToLength = 4096
	plaintext := newMetadata(t, "x")
	plaintext.Plaintext = true
	tooLong := newMetadata(t, "x")
	tooLong.Plaintext = true
	tooLong.Data.PadToLength = 10

	return map[string]struct {
		v   pdf.Version
		opt *pdf.WriterOptions
	}{
		"version":                   {pdf.Version(110), nil},
		"encryption in 1.0":         {pdf.V1_0, &pdf.WriterOptions{UserPassword: "a"}},
		"password not PDFDoc":       {pdf.V1_7, &pdf.WriterOptions{UserPassword: "密码"}},
		"owner password not PDFDoc": {pdf.V1_7, &pdf.WriterOptions{OwnerPassword: "密码"}},
		"password not SASLprep":     {pdf.V2_0, &pdf.WriterOptions{UserPassword: "a\u0007b"}},
		"method without password":   {pdf.V1_7, &pdf.WriterOptions{EncryptStreams: pdf.CryptAES}},
		"methods in 1.5":            {pdf.V1_5, &pdf.WriterOptions{UserPassword: "a", EncryptStreams: pdf.CryptAES}},
		"all methods identity": {pdf.V1_7, &pdf.WriterOptions{
			UserPassword:         "a",
			EncryptStreams:       pdf.CryptIdentity,
			EncryptStrings:       pdf.CryptIdentity,
			EncryptEmbeddedFiles: pdf.CryptIdentity,
		}},
		"RC4 in 2.0":                  {pdf.V2_0, &pdf.WriterOptions{UserPassword: "a", EncryptStreams: pdf.CryptRC4}},
		"metadata in 1.3":             {pdf.V1_3, &pdf.WriterOptions{DocumentMetadata: newMetadata(t, "x")}},
		"padding without plaintext":   {pdf.V1_7, &pdf.WriterOptions{DocumentMetadata: padded}},
		"plaintext metadata with 1.5": {pdf.V1_5, &pdf.WriterOptions{UserPassword: "a", DocumentMetadata: plaintext}},
		"packet longer than padding":  {pdf.V1_7, &pdf.WriterOptions{DocumentMetadata: tooLong}},
		"ID in 1.0":                   {pdf.V1_0, &pdf.WriterOptions{ID: [][]byte{id16(1)}}},
		"ID with three parts":         {pdf.V1_7, &pdf.WriterOptions{ID: [][]byte{id16(1), id16(2), id16(3)}}},
		"short ID in 2.0":             {pdf.V2_0, &pdf.WriterOptions{ID: [][]byte{[]byte("short")}}},
	}
}

func TestNewWriterInvalidWritesNothing(t *testing.T) {
	for name, c := range invalidWriterArgs(t) {
		t.Run(name, func(t *testing.T) {
			// a buffered writer is used as it is, so that bytes written
			// before the error would show up after the flush
			var buf bytes.Buffer
			bw := bufio.NewWriter(&buf)
			if _, err := pdf.NewWriter(bw, c.v, c.opt); err == nil {
				t.Fatal("invalid arguments accepted")
			}
			bw.Flush()
			if buf.Len() != 0 {
				t.Errorf("%d bytes written", buf.Len())
			}
		})
	}
}

func TestCreateInvalidKeepsFile(t *testing.T) {
	dir := t.TempDir()
	for name, c := range invalidWriterArgs(t) {
		t.Run(name, func(t *testing.T) {
			existing := filepath.Join(dir, "existing.pdf")
			if err := os.WriteFile(existing, []byte("keep"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := pdf.Create(existing, c.v, c.opt); err == nil {
				t.Fatal("invalid arguments accepted")
			}
			data, err := os.ReadFile(existing)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != "keep" {
				t.Errorf("existing file changed to %q", data)
			}

			missing := filepath.Join(dir, "missing.pdf")
			if _, err := pdf.Create(missing, c.v, c.opt); err == nil {
				t.Fatal("invalid arguments accepted")
			}
			if _, err := os.Stat(missing); !os.IsNotExist(err) {
				t.Errorf("file created: %v", err)
			}
		})
	}
}

// Passwords which the security handler of the version accepts are valid.
func TestNewWriterValidPasswords(t *testing.T) {
	cases := []struct {
		v   pdf.Version
		opt pdf.WriterOptions
	}{
		{pdf.V1_7, pdf.WriterOptions{UserPassword: "café"}},
		{pdf.V1_7, pdf.WriterOptions{OwnerPassword: "owner"}},
		{pdf.V2_0, pdf.WriterOptions{UserPassword: "密码"}},
		{pdf.V2_0, pdf.WriterOptions{OwnerPassword: "owner"}},
	}
	for _, c := range cases {
		if _, err := pdf.NewWriter(&bytes.Buffer{}, c.v, &c.opt); err != nil {
			t.Errorf("%v %+v: %v", c.v, c.opt, err)
		}
	}
}
