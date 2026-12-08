// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/text/language"
	"seehuhn.de/go/xmp"
)

// TestUpdateEmbeddedFileUsesEFF checks that an incremental update of a file
// whose /EFF differs from /StmF encrypts new embedded file streams with /EFF.
func TestUpdateEmbeddedFileUsesEFF(t *testing.T) {
	const payload = "attachment added by the update"
	for _, eff := range []Name{"Identity", "MyCF"} {
		t.Run(string(eff), func(t *testing.T) {
			f := buildEFFTestFile(t, eff)
			out := &bytes.Buffer{}
			w, err := NewUpdaterTo(bytes.NewReader(f.data), int64(len(f.data)), out, nil)
			if err != nil {
				t.Fatal(err)
			}

			writeStream := func(ref Reference, open func(Reference) (io.WriteCloser, error)) {
				t.Helper()
				s, err := open(ref)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Write([]byte(payload)); err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
			var embedded []Reference
			ref := w.Alloc()
			writeStream(ref, func(ref Reference) (io.WriteCloser, error) {
				return w.OpenEmbeddedFileStream(ref, nil)
			})
			embedded = append(embedded, ref)
			ref = w.Alloc()
			writeStream(ref, func(ref Reference) (io.WriteCloser, error) {
				return w.OpenStream(ref, Dict{"Type": Name("EmbeddedFile")})
			})
			embedded = append(embedded, ref)
			ref = w.Alloc()
			if err := w.Put(ref, NewStream(nil, []byte(payload)).AsEmbeddedFile()); err != nil {
				t.Fatal(err)
			}
			embedded = append(embedded, ref)
			plainRef := w.Alloc()
			writeStream(plainRef, func(ref Reference) (io.WriteCloser, error) {
				return w.OpenStream(ref, nil)
			})
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}

			r, err := NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, ref := range embedded {
				stm, err := NewCursor(r).Stream(ref)
				if err != nil {
					t.Fatal(err)
				}

				// RC4 and Identity are deterministic, so the stored bytes
				// can be predicted
				want := &bytes.Buffer{}
				ew, err := f.enc.encryptStream(f.enc.efF, ref, withDummyClose{want})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := ew.Write([]byte(payload)); err != nil {
					t.Fatal(err)
				}
				if err := ew.Close(); err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(stm.NewReader())
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(raw, want.Bytes()) {
					t.Errorf("object %d not encrypted with /EFF", ref.Number())
				}

				if got := decodeAll(t, r, stm.AsEmbeddedFile()); got != payload {
					t.Errorf("object %d: got %q, want %q", ref.Number(), got, payload)
				}
			}
			stm, err := NewCursor(r).Stream(plainRef)
			if err != nil {
				t.Fatal(err)
			}
			if got := decodeAll(t, r, stm); got != payload {
				t.Errorf("got %q, want %q", got, payload)
			}
		})
	}
}

// TestUpdateEmbeddedFileOwnCrypt checks that a new embedded file stream
// with its own leading /Crypt filter uses that filter rather than /EFF.
func TestUpdateEmbeddedFileOwnCrypt(t *testing.T) {
	const payload = "attachment added by the update"
	for _, eff := range []Name{"Identity", "MyCF"} {
		t.Run(string(eff), func(t *testing.T) {
			f := buildEFFTestFile(t, eff)
			out := &bytes.Buffer{}
			w, err := NewUpdaterTo(bytes.NewReader(f.data), int64(len(f.data)), out, nil)
			if err != nil {
				t.Fatal(err)
			}
			filters := map[Reference]Filter{
				w.Alloc(): FilterCryptStandard{},
				w.Alloc(): FilterCryptIdentity{},
			}
			for ref, filter := range filters {
				s, err := w.OpenEmbeddedFileStream(ref, nil, filter)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Write([]byte(payload)); err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}

			r, err := NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()), nil)
			if err != nil {
				t.Fatal(err)
			}
			for ref, filter := range filters {
				stm, err := NewCursor(r).Stream(ref)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(stm.NewReader())
				if err != nil {
					t.Fatal(err)
				}
				_, isIdentity := filter.(FilterCryptIdentity)
				if isIdentity != bytes.Equal(raw, []byte(payload)) {
					t.Errorf("object %d: wrong stored form for %T", ref.Number(), filter)
				}
				if got := decodeAll(t, r, stm.AsEmbeddedFile()); got != payload {
					t.Errorf("object %d: got %q, want %q", ref.Number(), got, payload)
				}
			}
		})
	}
}

// TestUpdateDanglingEncrypt checks that a dangling /Encrypt entry is not
// carried into an update, where the object number it names may be reused.
func TestUpdateDanglingEncrypt(t *testing.T) {
	// the dangling number lies just above the two objects of the file, so
	// that the update would reach it after a few allocations
	data := buildDanglingEncryptFile(t, []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [] /Count 0 >>",
	}, "5 0 R")

	out := &bytes.Buffer{}
	w, err := NewUpdaterTo(bytes.NewReader(data), int64(len(data)), out, nil)
	if err != nil {
		t.Fatal(err)
	}
	var refs []Reference
	for range 4 {
		ref := w.Alloc()
		if err := w.Put(ref, Dict{"Filter": Name("Standard"), "V": Integer(1)}); err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}
	if slices.Contains(refs, NewReference(5, 0)) {
		t.Errorf("dangling object number 5 reused")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	r, err := NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.GetMeta().Encryption != nil {
		t.Error("updated file is encrypted")
	}
	if _, ok := r.GetMeta().Trailer["Encrypt"]; ok {
		t.Error("updated trailer has /Encrypt")
	}
}

// TestUpdatePutEncryptedStream checks that a stream read from an encrypted
// file can be written back to the same file in an update, and that one read
// from another encrypted file is refused.
func TestUpdatePutEncryptedStream(t *testing.T) {
	data, payload := buildNamedCFFile(t)

	out := &bytes.Buffer{}
	w, err := NewUpdaterTo(bytes.NewReader(data), int64(len(data)), out, nil)
	if err != nil {
		t.Fatal(err)
	}
	newRefs := map[uint32]Reference{}
	for num := range payload {
		stm, err := NewCursor(w).Stream(NewReference(num, 0))
		if err != nil {
			t.Fatal(err)
		}
		ref := w.Alloc()
		if err := w.Put(ref, stm); err != nil {
			t.Fatal(err)
		}
		newRefs[num] = ref
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	r, err := NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	for num, ref := range newRefs {
		stm, err := NewCursor(r).Stream(ref)
		if err != nil {
			t.Fatal(err)
		}
		if got := decodeAll(t, r, stm); got != payload[num] {
			t.Errorf("object %d: got %q, want %q", num, got, payload[num])
		}
	}

	src, err := NewReader(bytes.NewReader(data), int64(len(data)), nil)
	if err != nil {
		t.Fatal(err)
	}
	stm, err := NewCursor(src).Stream(NewReference(namedCFDefRef, 0))
	if err != nil {
		t.Fatal(err)
	}
	for _, opt := range []*WriterOptions{nil, {UserPassword: "x"}} {
		w, err := NewWriter(io.Discard, V1_7, opt)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Put(w.Alloc(), stm); err == nil {
			t.Error("foreign encrypted stream accepted")
		}
	}
}

// TestUpdatePlaintextMetadataPut checks that an update of a file with
// /EncryptMetadata false stores a replacement written at the original
// metadata reference as plaintext, as the reader expects.
func TestUpdatePlaintextMetadataPut(t *testing.T) {
	packet := xmp.NewPacket()
	dc := &xmp.DublinCore{}
	dc.Title.Set(language.Und, "original")
	if err := packet.Set(dc); err != nil {
		t.Fatal(err)
	}
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V2_0, &WriterOptions{
		UserPassword:     "user",
		DocumentMetadata: &MetadataStream{Data: packet, Plaintext: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := addPage(w); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	base := buf.Bytes()

	metaRef := func(r *Reader) Reference {
		t.Helper()
		cat, err := NewCursor(r).Dict(r.GetMeta().Trailer["Root"])
		if err != nil {
			t.Fatal(err)
		}
		ref, ok := cat["Metadata"].(Reference)
		if !ok {
			t.Fatalf("Metadata is %T, want Reference", cat["Metadata"])
		}
		return ref
	}
	opt := &UpdateOptions{Password: "user"}
	r, err := NewReader(bytes.NewReader(base), int64(len(base)), &ReaderOptions{Password: "user"})
	if err != nil {
		t.Fatal(err)
	}
	ref := metaRef(r)

	out := &bytes.Buffer{}
	u, err := NewUpdaterTo(bytes.NewReader(base), int64(len(base)), out, opt)
	if err != nil {
		t.Fatal(err)
	}
	const body = "<?xpacket begin='' id='W5M0MpCehiHzreSzNTczkc9d'?>replaced<?xpacket end='w'?>"
	stm := NewStream(Dict{"Type": Name("Metadata"), "Subtype": Name("XML")}, []byte(body))
	if err := u.Put(ref, stm); err != nil {
		t.Fatal(err)
	}
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}

	upd := out.Bytes()
	r2, err := NewReader(bytes.NewReader(upd), int64(len(upd)), &ReaderOptions{Password: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if got := metaRef(r2); got != ref {
		t.Fatalf("metadata moved to %v", got)
	}
	stm2, err := NewCursor(r2).Stream(ref)
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeAll(t, r2, stm2); got != body {
		t.Errorf("metadata read back wrong: got %q, want %q", got, body)
	}
}

// TestUpdatePutIndirectCrypt checks that a stream from an unencrypted file
// whose indirect filter chain starts with a named /Crypt filter can be
// written back in an update, with the entry dropped.
func TestUpdatePutIndirectCrypt(t *testing.T) {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [] /Count 0 >>",
		"<< /Length 3 /Filter 4 0 R /DecodeParms 5 0 R >>\nstream\nabc\nendstream",
		"[/Crypt]",
		"[<< /Name /StdCF >>]",
	}
	data := buildRawPDF(objs, 0)
	stmRef := NewReference(3, 0)

	out := &bytes.Buffer{}
	w, err := NewUpdaterTo(bytes.NewReader(data), int64(len(data)), out, nil)
	if err != nil {
		t.Fatal(err)
	}
	stm, err := NewCursor(w).Stream(stmRef)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Put(stmRef, stm); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	r, err := NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewCursor(r).Stream(stmRef)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []Name{"Filter", "DecodeParms"} {
		if val, ok := got.Dict[key]; ok {
			t.Errorf("unexpected /%s %v", key, val)
		}
	}
	if s := decodeAll(t, r, got); s != "abc" {
		t.Errorf("got %q, want %q", s, "abc")
	}
}

// TestUpdatePutExhaustedNumber checks that an object number whose free entry
// has generation number 65535 cannot be reused (PDF 7.5.4).
func TestUpdatePutExhaustedNumber(t *testing.T) {
	b := &bytes.Buffer{}
	b.WriteString("%PDF-1.7\n")
	o1 := b.Len()
	b.WriteString("1 0 obj\n<</Type/Catalog/Pages 2 0 R>>\nendobj\n")
	o2 := b.Len()
	b.WriteString("2 0 obj\n<</Type/Pages/Kids[]/Count 0>>\nendobj\n")
	xref := b.Len()
	fmt.Fprintf(b, "xref\n0 4\n0000000003 65535 f \n%010d 00000 n \n%010d 00000 n \n0000000000 65535 f \n",
		o1, o2)
	fmt.Fprintf(b, "trailer\n<</Size 4/Root 1 0 R>>\nstartxref\n%d\n%%%%EOF\n", xref)
	data := b.Bytes()

	w, err := NewUpdaterTo(bytes.NewReader(data), int64(len(data)), &bytes.Buffer{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, gen := range []uint16{0, maxGeneration} {
		if err := w.Put(NewReference(3, gen), Integer(1)); err == nil {
			t.Errorf("Put with generation %d succeeded", gen)
		}
	}
}

// damagedFile writes a file with a page and three objects, prefixes junk
// and spoils its startxref value, so that it opens only by scanning.  The
// objects go into an object stream if compressed is set.
func damagedFile(t *testing.T, v Version, opt *WriterOptions, compressed bool, junk string) ([]byte, []Reference) {
	t.Helper()

	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, v, opt)
	if err != nil {
		t.Fatal(err)
	}
	if err := addPage(w); err != nil {
		t.Fatal(err)
	}
	refs := []Reference{w.Alloc(), w.Alloc(), w.Alloc()}
	objs := []Object{Name("keep"), Name("old"), Name("drop")}
	if compressed {
		err = w.WriteCompressed(refs, objs...)
	} else {
		for i, ref := range refs {
			if err = w.Put(ref, objs[i]); err != nil {
				break
			}
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	data := append([]byte(junk), buf.Bytes()...)
	return withStartXRef(t, data, "-1"), refs
}

// readAllObjects reads every object in use in the cross-reference table of
// r, with the data of streams decoded.
func readAllObjects(t *testing.T, r *Reader) map[Reference]any {
	t.Helper()

	out := make(map[Reference]any)
	for n, entry := range r.xref {
		if entry.IsFree() {
			continue
		}
		ref := NewReference(n, entry.Generation)
		obj, err := r.Get(ref, true)
		if err != nil {
			t.Fatal(err)
		}
		if stm, ok := obj.(*Stream); ok {
			data, err := ReadAll(r, nil, stm, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			out[ref] = []any{stm.Dict, data}
			continue
		}
		out[ref] = obj
	}
	return out
}

// TestUpdateRebuiltXRef checks the update of a file whose cross-reference
// table is damaged: the update ends in a section which lists every object
// and has no /Prev, the result opens through it, and it reads the objects
// the scan found.  A later update stacks on the repaired file as usual.
func TestUpdateRebuiltXRef(t *testing.T) {
	type testCase struct {
		name        string
		version     Version
		header      string // replaces the header version, if set
		wopt        *WriterOptions
		compressed  bool
		junk        string
		password    string
		human       bool
		wantVersion Version
	}
	cases := []testCase{
		{name: "table", version: V1_4, wantVersion: V1_4},
		{name: "object streams", version: V1_7, compressed: true, wantVersion: V1_7},
		{name: "header junk", version: V1_7, compressed: true, junk: "JUNK\n", wantVersion: V1_7},
		{name: "encrypted", version: V1_7, password: "u", wantVersion: V1_7,
			wopt: &WriterOptions{UserPassword: "u", OwnerPassword: "o"}},
		{name: "encrypted object streams", version: V1_7, compressed: true, password: "u",
			wantVersion: V1_7, wopt: &WriterOptions{UserPassword: "u", OwnerPassword: "o"}},
		{name: "raised to 1.5", version: V1_7, header: "1.4", compressed: true,
			human: true, wantVersion: V1_5},
		{name: "raised from 1.3", version: V1_7, header: "1.3", compressed: true,
			wantVersion: V1_5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bad, refs := damagedFile(t, tc.version, tc.wopt, tc.compressed, tc.junk)
			if tc.header != "" {
				bad = bytes.Replace(bad, []byte("%PDF-"+tc.version.String()), []byte("%PDF-"+tc.header), 1)
			}
			size := int64(len(bad))

			ropt := &ReaderOptions{Password: tc.password}
			r0, err := NewReader(bytes.NewReader(bad), size, ropt)
			if err != nil {
				t.Fatal(err)
			}
			if r0.startXRef != 0 {
				t.Fatal("the test file opens through its cross-reference table")
			}
			want := readAllObjects(t, r0)

			out := &bytes.Buffer{}
			uopt := &UpdateOptions{Password: tc.password, HumanReadable: tc.human}
			w, err := NewUpdaterTo(bytes.NewReader(bad), size, out, uopt)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Put(refs[1], Name("new")); err != nil {
				t.Fatal(err)
			}
			if err := w.Free(refs[2]); err != nil {
				t.Fatal(err)
			}
			added := w.Alloc()
			if err := w.Put(added, Name("added")); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			repaired := out.Bytes()
			if !bytes.Equal(repaired[:size], bad) {
				t.Error("the original bytes changed")
			}

			// no fallback to scanning, and no older section
			r1, err := newReaderFromXRef(bytes.NewReader(repaired), int64(len(repaired)), ropt)
			if err != nil {
				t.Fatalf("the result does not open through its own section: %v", err)
			}
			if len(r1.xrefOffsets) != 1 {
				t.Errorf("%d cross-reference sections, want 1", len(r1.xrefOffsets))
			}
			if r1.meta.Version != tc.wantVersion {
				t.Errorf("version %s, want %s", r1.meta.Version, tc.wantVersion)
			}
			if tc.human && bytes.HasPrefix(repaired[r1.startXRef+r1.headerOffset:], []byte("xref")) {
				t.Error("objects in object streams listed by a cross-reference table")
			}

			got := readAllObjects(t, r1)
			// raising the version rewrites the catalog
			root := r0.meta.Trailer["Root"].(Reference)
			raised := tc.wantVersion > r0.meta.Version
			for ref, obj := range want {
				if ref == refs[1] || ref == refs[2] || (raised && ref == root) || r0.scannedXRefStreams[ref.Number()] {
					continue
				}
				if diff := cmp.Diff(obj, got[ref], cmp.AllowUnexported(Stream{})); diff != "" {
					t.Errorf("object %s changed (-want +got):\n%s", ref, diff)
				}
			}
			for ref, wantObj := range map[Reference]Native{refs[1]: Name("new"), refs[2]: nil, added: Name("added")} {
				if obj, _ := r1.Get(ref, true); obj != wantObj {
					t.Errorf("object %s is %v, want %v", ref, obj, wantObj)
				}
			}
			for n := range r0.scannedXRefStreams {
				if !r1.xref[n].IsFree() {
					t.Errorf("old cross-reference stream %d still listed", n)
				}
			}
			if r1.meta.Catalog.Pages != r0.meta.Catalog.Pages {
				t.Error("the catalog lost its page tree")
			}

			// an ordinary update on top of the repaired file
			out2 := &bytes.Buffer{}
			w, err = NewUpdaterTo(bytes.NewReader(repaired), int64(len(repaired)), out2, uopt)
			if err != nil {
				t.Fatal(err)
			}
			second := w.Alloc()
			if err := w.Put(second, Name("second")); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			r2, err := newReaderFromXRef(bytes.NewReader(out2.Bytes()), int64(out2.Len()), ropt)
			if err != nil {
				t.Fatal(err)
			}
			if len(r2.xrefOffsets) != 2 {
				t.Errorf("%d cross-reference sections after the second update, want 2", len(r2.xrefOffsets))
			}
			for ref, wantObj := range map[Reference]Native{refs[0]: Name("keep"), added: Name("added"), second: Name("second")} {
				if obj, _ := r2.Get(ref, true); obj != wantObj {
					t.Errorf("after the second update, object %s is %v, want %v", ref, obj, wantObj)
				}
			}
		})
	}
}

// TestUpdateRebuiltXRefReused checks the update of a damaged file in which a
// later object reuses the number of an old cross-reference stream: the
// later object stays in the file.
func TestUpdateRebuiltXRefReused(t *testing.T) {
	bad, _ := damagedFile(t, V1_7, nil, false, "")
	r, err := NewReader(bytes.NewReader(bad), int64(len(bad)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.scannedXRefStreams) != 1 {
		t.Fatalf("%d cross-reference streams found, want 1", len(r.scannedXRefStreams))
	}
	var n uint32
	for n = range r.scannedXRefStreams {
	}
	ref := NewReference(n, 0)
	bad = fmt.Appendf(bad, "\n%d 0 obj\n/reused\nendobj\n", n)

	r0, err := NewReader(bytes.NewReader(bad), int64(len(bad)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if r0.scannedXRefStreams[n] {
		t.Error("the reused number is still taken for a cross-reference stream")
	}

	out := &bytes.Buffer{}
	w, err := NewUpdaterTo(bytes.NewReader(bad), int64(len(bad)), out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r1, err := newReaderFromXRef(bytes.NewReader(out.Bytes()), int64(out.Len()), &ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if obj, err := r1.Get(ref, true); err != nil || obj != Name("reused") {
		t.Errorf("object %s reads as %v, %v", ref, obj, err)
	}
}
