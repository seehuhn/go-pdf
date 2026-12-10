// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf_test

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"errors"
	"io"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"golang.org/x/text/language"
	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/internal/debug/memfile"
	"seehuhn.de/go/pdf/pagetree"
)

// copyBytes copies the document behind src and returns the copy.
func copyBytes(t testing.TB, src pdf.Getter, opt *pdf.WriterOptions) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := pdf.Copy(&buf, src, opt); err != nil {
		t.Fatalf("copy failed: %v", err)
	}
	return buf.Bytes()
}

// patchHeader replaces the version label in the header of data.
func patchHeader(t testing.TB, data []byte, from, to string) []byte {
	t.Helper()
	res := bytes.Replace(data, []byte("%PDF-"+from), []byte("%PDF-"+to), 1)
	if bytes.Equal(res, data) {
		t.Fatal("header not found")
	}
	return res
}

// getterWrapper is a [pdf.Getter] which reports modified meta information
// and replaces some objects.
type getterWrapper struct {
	pdf.Getter
	meta    *pdf.MetaInfo
	replace map[pdf.Reference]pdf.Native
}

func (g getterWrapper) GetMeta() *pdf.MetaInfo { return g.meta }

func (g getterWrapper) Get(ref pdf.Reference, canObjStm bool) (pdf.Native, error) {
	if obj, ok := g.replace[ref]; ok {
		return obj, nil
	}
	return g.Getter.Get(ref, canObjStm)
}

func id16(b byte) []byte { return bytes.Repeat([]byte{b}, 16) }

func TestCopyRoundTrip(t *testing.T) {
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	w.GetMeta().Info.Title = pdf.Text("hello")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src := reopen(t, f.Data)

	out := reopen(t, copyBytes(t, src, nil))
	if out.GetMeta().Version != pdf.V1_7 {
		t.Errorf("version %v, want 1.7", out.GetMeta().Version)
	}
	if diff := cmp.Diff(src.GetMeta().Info, out.GetMeta().Info); diff != "" {
		t.Errorf("info differs (-want +got):\n%s", diff)
	}
	if out.GetMeta().Catalog.Pages == 0 {
		t.Error("catalog has no page tree")
	}
}

func TestCopyVersionKept(t *testing.T) {
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"1.8", "2.3"} {
		data := patchHeader(t, f.Data, "1.7", label)
		out := reopen(t, copyBytes(t, reopen(t, data), nil))
		if got := out.GetMeta().Version.String(); got != label {
			t.Errorf("version %s, want %s", got, label)
		}
	}
}

func TestCopyInvalidVersion(t *testing.T) {
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src := reopen(t, f.Data)
	meta := *src.GetMeta()
	meta.Version = pdf.Version(300)

	var buf bytes.Buffer
	err := pdf.Copy(&buf, getterWrapper{Getter: src, meta: &meta}, nil)
	if err == nil {
		t.Error("version 3.0 accepted")
	}
	if buf.Len() != 0 {
		t.Errorf("%d bytes written", buf.Len())
	}
}

func TestCopyInvalidOptions(t *testing.T) {
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src := reopen(t, f.Data)

	var buf bytes.Buffer
	err := pdf.Copy(&buf, src, &pdf.WriterOptions{ID: [][]byte{{1}, {2}, {3}}})
	if err == nil {
		t.Error("invalid options accepted")
	}
	if buf.Len() != 0 {
		t.Errorf("%d bytes written", buf.Len())
	}
}

func TestCopyVersionRaised(t *testing.T) {
	w, f := memfile.NewPDFWriter(t, pdf.V1_5, nil)
	w.GetMeta().Catalog.OCProperties = pdf.Dict{"OCGs": pdf.Array{}}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src := reopen(t, patchHeader(t, f.Data, "1.5", "1.3"))
	if src.GetMeta().Version != pdf.V1_3 || src.GetMeta().Catalog.OCProperties == nil {
		t.Fatalf("bad input: %v, %v", src.GetMeta().Version, src.GetMeta().Catalog.OCProperties)
	}

	out := reopen(t, copyBytes(t, src, nil))
	if out.GetMeta().Version != pdf.V1_5 {
		t.Errorf("version %v, want 1.5", out.GetMeta().Version)
	}
	if out.GetMeta().Catalog.OCProperties == nil {
		t.Error("OCProperties lost")
	}
}

func TestCopyID(t *testing.T) {
	srcID := [][]byte{id16(1), id16(2)}
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, &pdf.WriterOptions{ID: srcID})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src := reopen(t, f.Data)

	t.Run("kept", func(t *testing.T) {
		out := reopen(t, copyBytes(t, src, nil))
		if diff := cmp.Diff(srcID, out.GetMeta().ID); diff != "" {
			t.Errorf("id differs (-want +got):\n%s", diff)
		}
	})

	t.Run("replaced", func(t *testing.T) {
		out := reopen(t, copyBytes(t, src, &pdf.WriterOptions{ID: [][]byte{id16(9)}}))
		want := [][]byte{id16(9), id16(9)}
		if diff := cmp.Diff(want, out.GetMeta().ID); diff != "" {
			t.Errorf("id differs (-want +got):\n%s", diff)
		}
	})

	t.Run("source options not changed", func(t *testing.T) {
		opt := &pdf.WriterOptions{HumanReadable: true}
		copyBytes(t, src, opt)
		if opt.ID != nil || opt.DocumentMetadata != nil {
			t.Error("options modified")
		}
	})

	t.Run("generated for 2.0", func(t *testing.T) {
		// no identifier, and a short one which PDF 2.0 does not allow
		for _, id := range [][][]byte{nil, {{1, 2}, {3, 4}}} {
			meta := *src.GetMeta()
			meta.Version = pdf.V2_0
			meta.ID = id
			out := reopen(t, copyBytes(t, getterWrapper{Getter: src, meta: &meta}, nil))
			got := out.GetMeta().ID
			if len(got) != 2 || len(got[0]) < 16 || len(got[1]) < 16 {
				t.Errorf("id %x for source id %x", got, id)
			}
		}
	})
}

func TestCopyMetadata(t *testing.T) {
	m1 := newMetadata(t, "first")
	m2 := newMetadata(t, "second")
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, &pdf.WriterOptions{DocumentMetadata: m1})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src := reopen(t, f.Data)

	out := reopen(t, copyBytes(t, src, nil))
	if !out.GetMeta().Catalog.Metadata.Equal(m1) {
		t.Error("metadata stream not kept")
	}

	out = reopen(t, copyBytes(t, src, &pdf.WriterOptions{DocumentMetadata: m2}))
	if !out.GetMeta().Catalog.Metadata.Equal(m2) {
		t.Error("metadata stream not replaced")
	}
}

func TestCopyEncryption(t *testing.T) {
	enc := &pdf.WriterOptions{UserPassword: "user", OwnerPassword: "owner"}
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, enc)
	w.GetMeta().Info.Title = pdf.Text("secret")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src, err := pdf.NewReader(bytes.NewReader(f.Data), int64(len(f.Data)),
		&pdf.ReaderOptions{Password: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if src.GetMeta().Encryption == nil {
		t.Fatal("source not encrypted")
	}

	// the copy is not encrypted if the options do not ask for this
	out := reopen(t, copyBytes(t, src, nil))
	if out.GetMeta().Encryption != nil {
		t.Error("copy is encrypted")
	}
	if out.GetMeta().Info.Title != pdf.Text("secret") {
		t.Errorf("title %q", out.GetMeta().Info.Title)
	}

	data := copyBytes(t, src, &pdf.WriterOptions{UserPassword: "new", OwnerPassword: "new2"})
	out, err = pdf.NewReader(bytes.NewReader(data), int64(len(data)),
		&pdf.ReaderOptions{Password: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if out.GetMeta().Encryption == nil {
		t.Error("copy is not encrypted")
	}
	if out.GetMeta().Info.Title != pdf.Text("secret") {
		t.Errorf("title %q", out.GetMeta().Info.Title)
	}
}

func TestCopyKeepsEncodedStream(t *testing.T) {
	plain := bytes.Repeat([]byte("hello world "), 50)
	var enc bytes.Buffer
	zw := zlib.NewWriter(&enc)
	zw.Write(plain)
	zw.Close()

	w, f := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	ref := w.Alloc()
	stm := pdf.NewStream(pdf.Dict{"Filter": pdf.Name("FlateDecode")}, enc.Bytes())
	if err := w.Put(ref, stm); err != nil {
		t.Fatal(err)
	}
	w.GetMeta().Catalog.Custom = pdf.Dict{"X_data": ref}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	rawOf := func(r *pdf.Reader) []byte {
		t.Helper()
		obj, err := r.Get(r.GetMeta().Catalog.Custom["X_data"].(pdf.Reference), true)
		if err != nil {
			t.Fatal(err)
		}
		s, ok := obj.(*pdf.Stream)
		if !ok {
			t.Fatalf("got %T, want a stream", obj)
		}
		rc, err := pdf.RawStreamReader(r, s)
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		data, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	src := reopen(t, f.Data)
	out := reopen(t, copyBytes(t, src, nil))
	if got := rawOf(out); !bytes.Equal(got, enc.Bytes()) || !bytes.Equal(rawOf(src), enc.Bytes()) {
		t.Error("stored stream data changed")
	}
}

func TestCopyUnreachableDropped(t *testing.T) {
	opt := &pdf.WriterOptions{HumanReadable: true}
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, opt)
	reach := w.Alloc()
	if err := w.Put(reach, pdf.String("REACHABLE-MARKER")); err != nil {
		t.Fatal(err)
	}
	if err := w.Put(w.Alloc(), pdf.String("ORPHAN-MARKER")); err != nil {
		t.Fatal(err)
	}
	w.GetMeta().Catalog.Custom = pdf.Dict{"X_reach": reach}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(f.Data, []byte("ORPHAN-MARKER")) {
		t.Fatal("marker missing from the source")
	}

	data := copyBytes(t, reopen(t, f.Data), opt)
	if !bytes.Contains(data, []byte("REACHABLE-MARKER")) {
		t.Error("reachable object missing")
	}
	if bytes.Contains(data, []byte("ORPHAN-MARKER")) {
		t.Error("unreachable object copied")
	}
}

func TestCopyPrivateEntries(t *testing.T) {
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	w.GetMeta().Catalog.Custom = pdf.Dict{
		"XXcat":   pdf.Integer(7),
		"My_name": pdf.Name("x"),
	}
	w.GetMeta().Trailer["XXtrail"] = pdf.Integer(5)
	w.GetMeta().Trailer["Tr_ail"] = pdf.String("y")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src := reopen(t, f.Data)
	if src.GetMeta().Trailer["XXtrail"] == nil {
		t.Fatal("bad input: trailer entry missing")
	}

	out := reopen(t, copyBytes(t, src, nil))
	if diff := cmp.Diff(src.GetMeta().Catalog.Custom, out.GetMeta().Catalog.Custom); diff != "" {
		t.Errorf("catalog entries differ (-want +got):\n%s", diff)
	}
	for _, key := range []pdf.Name{"XXtrail", "Tr_ail"} {
		if diff := cmp.Diff(src.GetMeta().Trailer[key], out.GetMeta().Trailer[key]); diff != "" {
			t.Errorf("trailer entry %s differs (-want +got):\n%s", key, diff)
		}
	}
}

func TestCopyGetterWrapper(t *testing.T) {
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	ref := w.Alloc()
	if err := w.Put(ref, pdf.String("original")); err != nil {
		t.Fatal(err)
	}
	w.GetMeta().Info.Title = pdf.Text("original title")
	w.GetMeta().Catalog.Custom = pdf.Dict{"X_val": ref}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src := reopen(t, f.Data)

	meta := *src.GetMeta()
	meta.Version = pdf.Version(108)
	meta.ID = [][]byte{id16(5), id16(6)}
	cat := *meta.Catalog
	cat.PageMode = "UseOutlines"
	meta.Catalog = &cat
	info := *meta.Info
	info.Title = pdf.Text("changed title")
	meta.Info = &info
	wrapped := getterWrapper{
		Getter:  src,
		meta:    &meta,
		replace: map[pdf.Reference]pdf.Native{ref: pdf.String("replaced")},
	}

	out := reopen(t, copyBytes(t, wrapped, nil))
	if out.GetMeta().Version != pdf.Version(108) {
		t.Errorf("version %v, want 1.8", out.GetMeta().Version)
	}
	if diff := cmp.Diff(meta.ID, out.GetMeta().ID); diff != "" {
		t.Errorf("id differs (-want +got):\n%s", diff)
	}
	if out.GetMeta().Catalog.PageMode != "UseOutlines" {
		t.Errorf("page mode %q, want the reported one", out.GetMeta().Catalog.PageMode)
	}
	if out.GetMeta().Info.Title != pdf.Text("changed title") {
		t.Errorf("title %q, want the reported one", out.GetMeta().Info.Title)
	}
	got, err := out.Get(out.GetMeta().Catalog.Custom["X_val"].(pdf.Reference), true)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(pdf.Native(pdf.String("replaced")), got); diff != "" {
		t.Errorf("object %v, want the replacement", got)
	}
}

func TestCopyPrivateTrailerReference(t *testing.T) {
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	ref := w.Alloc()
	if err := w.Put(ref, pdf.Dict{"Marker": pdf.String("referenced")}); err != nil {
		t.Fatal(err)
	}
	w.GetMeta().Trailer["XXref"] = ref
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src := reopen(t, f.Data)
	if _, ok := src.GetMeta().Trailer["XXref"].(pdf.Reference); !ok {
		t.Fatal("bad input: entry is not a reference")
	}

	out := reopen(t, copyBytes(t, src, nil))
	outRef, ok := out.GetMeta().Trailer["XXref"].(pdf.Reference)
	if !ok {
		t.Fatalf("entry is %T, want a reference", out.GetMeta().Trailer["XXref"])
	}
	got, err := out.Get(outRef, true)
	if err != nil {
		t.Fatal(err)
	}
	want := pdf.Native(pdf.Dict{"Marker": pdf.String("referenced")})
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("referenced object differs (-want +got):\n%s", diff)
	}
}

// Copy leaves the meta information of the source as it was.
func TestCopySourceUnchanged(t *testing.T) {
	m := newMetadata(t, "unchanged")
	m.Plaintext = true
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, &pdf.WriterOptions{
		DocumentMetadata: m,
		ID:               [][]byte{id16(1), id16(2)},
	})
	w.GetMeta().Info.Title = pdf.Text("title")
	w.GetMeta().Catalog.Custom = pdf.Dict{"X_a": pdf.Integer(1)}
	w.GetMeta().Trailer["XXb"] = pdf.Integer(2)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src, before := reopen(t, f.Data), reopen(t, f.Data)

	copyBytes(t, src, &pdf.WriterOptions{UserPassword: "user"})
	copyBytes(t, src, nil)

	diff := cmp.Diff(before.GetMeta(), src.GetMeta(), cmpopts.EquateComparable(language.Tag{}),
		cmp.Comparer(func(a, b *pdf.MetadataStream) bool {
			return a.Equal(b) && a.Plaintext == b.Plaintext && a.Data.PadToLength == b.Data.PadToLength
		}))
	if diff != "" {
		t.Errorf("source meta information changed (-before +after):\n%s", diff)
	}
}

func TestCopyVersion1_0(t *testing.T) {
	w, f := memfile.NewPDFWriter(t, pdf.V1_0, nil)
	w.GetMeta().Info.Title = pdf.Text("old")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src := reopen(t, f.Data)
	if src.GetMeta().Version != pdf.V1_0 {
		t.Fatalf("bad input: version %v", src.GetMeta().Version)
	}

	out := reopen(t, copyBytes(t, src, nil))
	if out.GetMeta().Version != pdf.V1_0 {
		t.Errorf("version %v, want 1.0", out.GetMeta().Version)
	}
	if out.GetMeta().ID != nil {
		t.Errorf("file identifier %x, want none", out.GetMeta().ID)
	}
	if out.GetMeta().Info.Title != pdf.Text("old") {
		t.Errorf("title %q", out.GetMeta().Info.Title)
	}
}

func copySeeds(f *testing.F) {
	// documents which open without a password, but are encrypted
	for _, v := range []pdf.Version{pdf.V1_4, pdf.V1_7, pdf.V2_0} {
		w, file := memfile.NewPDFWriter(f, v, &pdf.WriterOptions{OwnerPassword: "owner"})
		w.GetMeta().Info.Title = pdf.Text("encrypted")
		if err := w.Close(); err != nil {
			f.Fatal(err)
		}
		f.Add(bytes.Clone(file.Data))
	}

	for i := range 6 {
		for _, v := range []pdf.Version{pdf.V1_0, pdf.V1_1, pdf.V1_4, pdf.V1_5, pdf.V1_7, pdf.V2_0} {
			opt := &pdf.WriterOptions{HumanReadable: i%2 == 0}
			if i == 4 && v > pdf.V1_1 {
				opt.ID = [][]byte{id16(1), id16(2)}
			}
			w, file := memfile.NewPDFWriter(f, v, opt)
			switch i {
			case 1:
				w.GetMeta().Info.Title = pdf.Text("test")
			case 2:
				ref := w.Alloc()
				if err := w.Put(ref, pdf.String("x")); err != nil {
					f.Fatal(err)
				}
				w.GetMeta().Catalog.Custom = pdf.Dict{"X_a": ref}
				w.GetMeta().Trailer["XXb"] = ref
			case 3:
				stm := pdf.NewStream(pdf.Dict{}, []byte("data"))
				if err := w.Put(w.Alloc(), stm); err != nil {
					f.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				f.Fatal(err)
			}
			f.Add(bytes.Clone(file.Data))
		}
	}
}

func FuzzCopy(f *testing.F) {
	copySeeds(f)

	f.Fuzz(func(t *testing.T, in []byte) {
		r1, err := pdf.NewReader(bytes.NewReader(in), int64(len(in)), nil)
		if err != nil {
			return
		}

		var buf1 bytes.Buffer
		if err := pdf.Copy(&buf1, r1, nil); err != nil {
			v := r1.GetMeta().Version
			if _, verr := v.ToString(); verr != nil {
				return
			}
			// names read from a PDF 1.0 or 1.1 file can need the escapes
			// which PDF 1.2 introduced
			var ve *pdf.VersionError
			if v < pdf.V1_2 && errors.As(err, &ve) && ve.Earliest == pdf.V1_2 {
				return
			}
			t.Fatalf("copy failed: %v", err)
		}

		r2, err := pdf.NewReader(bytes.NewReader(buf1.Bytes()), int64(buf1.Len()), nil)
		if err != nil {
			t.Fatalf("reading the copy failed: %v", err)
		}

		var buf2 bytes.Buffer
		if err := pdf.Copy(&buf2, r2, nil); err != nil {
			t.Fatalf("second copy failed: %v", err)
		}
		r3, err := pdf.NewReader(bytes.NewReader(buf2.Bytes()), int64(buf2.Len()), nil)
		if err != nil {
			t.Fatalf("reading the second copy failed: %v", err)
		}

		if diff := cmp.Diff(r2.GetMeta(), r3.GetMeta(), cmpopts.EquateComparable(language.Tag{})); diff != "" {
			t.Errorf("copies differ (-first +second):\n%s", diff)
		}
		n2, err2 := pagetree.NumPages(r2)
		n3, err3 := pagetree.NumPages(r3)
		if n2 != n3 || (err2 == nil) != (err3 == nil) {
			t.Errorf("page counts differ: %d (%v), %d (%v)", n2, err2, n3, err3)
		}
	})
}

// plaintextMetadataSource returns a document of version v whose metadata
// stream is stored unencrypted and carries the given marker.
func plaintextMetadataSource(t *testing.T, v pdf.Version, marker string) (*pdf.Reader, *pdf.MetadataStream) {
	t.Helper()
	m := newMetadata(t, marker)
	m.Plaintext = true
	w, f := memfile.NewPDFWriter(t, v, &pdf.WriterOptions{DocumentMetadata: m})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(f.Data, []byte(marker)) {
		t.Fatal("bad input: marker not stored in the clear")
	}
	src := reopen(t, f.Data)
	if !src.GetMeta().Catalog.Metadata.Plaintext {
		t.Fatal("bad input: metadata stream not plaintext")
	}
	return src, m
}

func TestCopyEncryptedMetadata(t *testing.T) {
	const marker = "SECRET-XMP-MARKER"
	for _, v := range []pdf.Version{pdf.V1_4, pdf.V1_7, pdf.V2_0} {
		t.Run(v.String(), func(t *testing.T) {
			src, m := plaintextMetadataSource(t, v, marker)
			opt := &pdf.WriterOptions{UserPassword: "user", OwnerPassword: "owner"}

			data := copyBytes(t, src, opt)
			if bytes.Contains(data, []byte(marker)) {
				t.Error("metadata stored in the clear")
			}
			out, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)),
				&pdf.ReaderOptions{Password: "user"})
			if err != nil {
				t.Fatal(err)
			}
			if !out.GetMeta().Catalog.Metadata.Equal(m) {
				t.Error("metadata content changed")
			}
			if !src.GetMeta().Catalog.Metadata.Plaintext {
				t.Error("source metadata modified")
			}
		})
	}
}

func TestCopyPlaintextMetadataOption(t *testing.T) {
	const marker = "OPEN-XMP-MARKER"
	m := newMetadata(t, marker)
	m.Plaintext = true
	w, f := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src := reopen(t, f.Data)

	opt := &pdf.WriterOptions{
		UserPassword: "user", OwnerPassword: "owner",
		DocumentMetadata: m,
	}
	data := copyBytes(t, src, opt)
	if !bytes.Contains(data, []byte(marker)) {
		t.Error("plaintext metadata was encrypted")
	}
	out, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)),
		&pdf.ReaderOptions{Password: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if !out.GetMeta().Catalog.Metadata.Equal(m) {
		t.Error("metadata content changed")
	}
}

// Nothing is written when the options cannot be satisfied, also if the
// problem concerns the metadata stream.
func TestCopyInvalidMetadataWritesNothing(t *testing.T) {
	w, f := memfile.NewPDFWriter(t, pdf.V1_3, nil)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	src := reopen(t, f.Data)

	var buf bytes.Buffer
	bw := bufio.NewWriter(&buf)
	err := pdf.Copy(bw, src, &pdf.WriterOptions{DocumentMetadata: newMetadata(t, "x")})
	if err == nil {
		t.Fatal("metadata stream accepted for PDF 1.3")
	}
	bw.Flush()
	if buf.Len() != 0 {
		t.Errorf("%d bytes written", buf.Len())
	}
}
