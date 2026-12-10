// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/internal/debug/memfile"
)

// TestReadFutureVersion checks that a file whose header announces a
// version newer than MaxVersion is read, with the version preserved in
// the metadata.
func TestReadFutureVersion(t *testing.T) {
	w, buf := memfile.NewPDFWriter(t, pdf.V2_0, nil)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	data := bytes.Replace(buf.Data, []byte("%PDF-2.0"), []byte("%PDF-2.3"), 1)
	if bytes.Equal(data, buf.Data) {
		t.Fatal("header not found")
	}

	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.GetMeta().Version; got != pdf.Version(203) {
		t.Errorf("version: got %v, want 2.3", got)
	}
	if r.GetMeta().Version <= pdf.V2_0 {
		t.Error("future version does not sort after V2_0")
	}
}

// TestWriteFutureVersion checks that the writer accepts the version labels
// 1.n and 2.n, keeps the label in the file, and rejects other versions.
func TestWriteFutureVersion(t *testing.T) {
	for _, v := range []pdf.Version{108, 109, 201, 203, 209} {
		w, buf := memfile.NewPDFWriter(t, v, nil)
		if err := w.Close(); err != nil {
			t.Fatalf("%v: %v", v, err)
		}
		r, err := pdf.NewReader(bytes.NewReader(buf.Data), int64(len(buf.Data)), nil)
		if err != nil {
			t.Fatalf("%v: %v", v, err)
		}
		if got := r.GetMeta().Version; got != v {
			t.Errorf("version: got %v, want %v", got, v)
		}
	}

	for _, v := range []pdf.Version{0, 99, 110, 210, 300} {
		if _, err := pdf.NewWriter(io.Discard, v, nil); err == nil {
			t.Errorf("writer accepted version %d", int(v))
		}
	}
}

// TestWriteFutureVersionEncrypted checks that an encrypted file with a
// version label beyond MaxVersion opens with its password.
func TestWriteFutureVersionEncrypted(t *testing.T) {
	opt := &pdf.WriterOptions{UserPassword: "secret"}
	w, buf := memfile.NewPDFWriter(t, pdf.Version(201), opt)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	ropt := &pdf.ReaderOptions{Password: "secret"}
	r, err := pdf.NewReader(bytes.NewReader(buf.Data), int64(len(buf.Data)), ropt)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.GetMeta().Version; got != pdf.Version(201) {
		t.Errorf("version: got %v, want 2.1", got)
	}

	// the file is laid out as for PDF 2.0
	enc := r.GetMeta().Encryption
	if enc == nil || enc.Streams != pdf.CryptAES || enc.KeyLength != 256 {
		t.Errorf("encryption %v, want AES with a 256-bit key", enc)
	}
}

// A file with an unknown version label is laid out as for the newest known
// version below it.
func TestWriteFutureVersionLayout(t *testing.T) {
	xrefStream := func(v pdf.Version) bool {
		w, buf := memfile.NewPDFWriter(t, v, nil)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return bytes.Contains(buf.Data, []byte("/XRef"))
	}
	if !xrefStream(pdf.V1_7) {
		t.Fatal("bad input: PDF 1.7 has no cross-reference stream")
	}
	if !xrefStream(pdf.Version(108)) {
		t.Error("PDF 1.8 has no cross-reference stream")
	}
}

// An invalid version does not touch an existing file.
func TestCreateInvalidVersionKeepsFile(t *testing.T) {
	name := filepath.Join(t.TempDir(), "x.pdf")
	content := []byte("existing content")
	if err := os.WriteFile(name, content, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := pdf.Create(name, pdf.Version(300), nil); err == nil {
		t.Fatal("version 3.0 accepted")
	}
	got, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("file changed: %q", got)
	}
}
