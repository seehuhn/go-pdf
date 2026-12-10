// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"seehuhn.de/go/pdf/internal/limits"
)

// writeObjStmDoc writes a document holding n small objects inside one
// compressed object stream, plus a page tree so the file is valid.
func writeObjStmDoc(t *testing.T, path string, n int) {
	t.Helper()
	w, err := Create(path, V1_7, nil)
	if err != nil {
		t.Fatal(err)
	}
	refs := make([]Reference, n)
	objs := make([]Object, n)
	for i := range refs {
		refs[i] = w.Alloc()
		objs[i] = Dict{"i": Integer(i)}
	}
	if err := w.WriteCompressed(refs, objs...); err != nil {
		t.Fatal(err)
	}
	pagesRef := w.Alloc()
	if err := w.Put(pagesRef, Dict{"Type": Name("Pages"), "Count": Integer(0)}); err != nil {
		t.Fatal(err)
	}
	w.GetMeta().Catalog.Pages = pagesRef
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestGetFromObjStmCached checks that all objects of an object stream
// resolve correctly, repeatedly, from the decoded-stream cache.
func TestGetFromObjStmCached(t *testing.T) {
	path := t.TempDir() + "/objstm.pdf"
	const n = 50
	writeObjStmDoc(t, path, n)

	r, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	for pass := range 2 {
		for i := range n {
			// object numbers start at 1; the page tree occupies the last one
			num := uint32(i + 1)
			obj, err := r.Get(NewReference(num, 0), true)
			if err != nil {
				t.Fatalf("pass %d: object %d: %v", pass, num, err)
			}
			dict, ok := obj.(Dict)
			if !ok {
				t.Fatalf("pass %d: object %d: got %T, want Dict", pass, num, obj)
			}
			if iv := dict["i"]; iv != Integer(num-1) {
				t.Errorf("pass %d: object %d carries wrong payload %v", pass, num, iv)
			}
		}
	}

	if len(r.objstms.entries) == 0 {
		t.Error("object stream was not cached")
	}
}

// TestGetFromObjStmConcurrent exercises concurrent resolution of objects
// from one cached object stream (run with -race).
func TestGetFromObjStmConcurrent(t *testing.T) {
	path := t.TempDir() + "/objstm.pdf"
	const n = 100
	writeObjStmDoc(t, path, n)

	r, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := range n {
				ref := NewReference(uint32(i+1), 0)
				if _, err := r.Get(ref, true); err != nil {
					t.Errorf("worker %d: object %d: %v", worker, i+1, err)
					return
				}
			}
		})
	}
	wg.Wait()
}

// TestObjStmOutOfOrderIndex resolves objects whose index entries are not in
// increasing offset order.  The cached implementation reads each object from
// its absolute offset, so declaration order does not matter.
func TestObjStmOutOfOrderIndex(t *testing.T) {
	b6 := "<< /K (six) >>"
	b7 := "<< /K (seven) >>"
	index := fmt.Sprintf("7 %d\n6 0\n", len(b6)+1)
	path := writeObjStmFile(t, index, b6+"\n"+b7)
	readObjStmKeys(t, path, []uint32{7, 6, 7, 6})
}

// TestObjStmLeadingComment checks that white space and comments between an
// index offset and the object it names are skipped.
func TestObjStmLeadingComment(t *testing.T) {
	b6 := "% 6 0 obj\n<< /K (six) >>"
	b7 := " \r\n%comment\r% 7 0 obj\n<< /K (seven) >>"
	index := fmt.Sprintf("6 0\n7 %d\n", len(b6)+1)
	path := writeObjStmFile(t, index, b6+"\n"+b7)
	readObjStmKeys(t, path, []uint32{6, 7})
}

// TestObjStmAdjacentObjects checks that each object in an object stream
// ends where the next one starts, so that objects need no white space
// between them.  The index is given out of order.
func TestObjStmAdjacentObjects(t *testing.T) {
	path := writeObjStmFile(t, "7 1 6 0 ", "12")
	r, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	for num, want := range map[uint32]Integer{6: 1, 7: 2} {
		obj, err := r.Get(NewReference(num, 0), true)
		if err != nil {
			t.Fatalf("object %d: %v", num, err)
		}
		if obj != want {
			t.Errorf("object %d: got %v, want %v", num, obj, want)
		}
	}
}

// writeObjStmFile writes a file whose objects 6 and 7 live in the object
// stream 4, with the given stream index and body, and returns its path.
func writeObjStmFile(t *testing.T, index, body string) string {
	t.Helper()
	return writeObjStmFileExtra(t, index, body, "", "")
}

// writeObjStmFileExtra is like writeObjStmFile, but adds the dictionary
// entries objStmExtra to the object stream and xrefExtra to the
// cross-reference stream.
func writeObjStmFileExtra(t *testing.T, index, body, objStmExtra, xrefExtra string) string {
	t.Helper()
	first := len(index)
	stmData := index + body

	// objects: 1 catalog, 2 pages, 4 ObjStm; 6 and 7 live inside object 4
	offsets := map[int]int{}
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.7\n")
	emit := func(n int, body string) {
		offsets[n] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", n, body)
	}
	emit(1, "<< /Type /Catalog /Pages 2 0 R >>")
	emit(2, "<< /Type /Pages /Kids [] /Count 0 >>")
	streamDict := fmt.Sprintf("<< /Type /ObjStm /N 2 /First %d /Length %d %s >>\nstream\n",
		first, len(stmData), objStmExtra)
	emit(4, streamDict+stmData+"\nendstream")

	// xref stream: /W [1 4 2]; objects 6 and 7 are type-2 entries pointing
	// into object stream 4
	xrefPos := buf.Len()
	rows := []struct {
		typ    uint64
		f2, f3 uint64
	}{
		{0, 0, 0},
		{1, uint64(offsets[1]), 0},
		{1, uint64(offsets[2]), 0},
		{0, 0, 0},
		{1, uint64(offsets[4]), 0},
		{0, 0, 0},
		{2, 4, 0},
		{2, 4, 1},
	}
	var data bytes.Buffer
	for _, row := range rows {
		putBE(&data, row.typ, 1)
		putBE(&data, row.f2, 4)
		putBE(&data, row.f3, 2)
	}
	xrefDict := fmt.Sprintf("<< /Type /XRef /Size %d /W [1 4 2] /Root 1 0 R /Length %d %s >>\nstream\n",
		len(rows), data.Len(), xrefExtra)
	fmt.Fprintf(&buf, "5 0 obj\n%s", xrefDict)
	buf.Write(data.Bytes())
	buf.WriteString("\nendstream\nendobj\n")
	fmt.Fprintf(&buf, "startxref\n%d\n%%%%EOF\n", xrefPos)

	path := t.TempDir() + "/objstm.pdf"
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// readObjStmKeys opens path and checks the /K entries of objects 6 and 7,
// reading them in the given order.
func readObjStmKeys(t *testing.T, path string, order []uint32) {
	t.Helper()
	r, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	want := map[uint32]string{6: "six", 7: "seven"}
	for _, num := range order {
		obj, err := r.Get(NewReference(num, 0), true)
		if err != nil {
			t.Fatalf("object %d: %v", num, err)
		}
		dict, ok := obj.(Dict)
		if !ok {
			t.Fatalf("object %d: got %T, want Dict", num, obj)
		}
		if got := string(dict["K"].(String)); got != want[num] {
			t.Errorf("object %d: got %q, want %q", num, got, want[num])
		}
	}
}

// zlibBytes compresses data with zlib (FlateDecode).
func zlibBytes(data []byte) []byte {
	var buf bytes.Buffer
	z := zlib.NewWriter(&buf)
	z.Write(data)
	z.Close()
	return buf.Bytes()
}

// putBE writes v as a big-endian fixed-width integer.
func putBE(buf *bytes.Buffer, v uint64, width int) {
	for shift := 8 * (width - 1); shift >= 0; shift -= 8 {
		buf.WriteByte(byte(v >> shift))
	}
}

// TestObjstmCacheEviction checks the FIFO eviction and the refusal to retain
// oversized streams.
func TestObjstmCacheEviction(t *testing.T) {
	c := newObjstmCache()

	big := bytes.Repeat([]byte("a"), maxObjstmCacheBytes+1)
	c.put(NewReference(1, 0), big, nil)
	if len(c.entries) != 0 {
		t.Error("oversized stream was retained")
	}

	half := bytes.Repeat([]byte("a"), maxObjstmCacheBytes/2+1)
	c.put(NewReference(2, 0), half, nil)
	c.put(NewReference(3, 0), half, nil)
	if _, ok := c.entries[NewReference(2, 0)]; ok {
		t.Error("older entry was not evicted")
	}
	if _, ok := c.entries[NewReference(3, 0)]; !ok {
		t.Error("newer entry missing after eviction")
	}
	if c.used > maxObjstmCacheBytes {
		t.Errorf("cache holds %d bytes, bound is %d", c.used, maxObjstmCacheBytes)
	}
}

// TestGetFromObjStmTooLarge checks that an object stream decoding beyond
// limits.MaxObjStmBytes is rejected as malformed rather than slurped into
// memory.  The stream is ~66 KiB compressed but inflates past the 64 MiB cap.
func TestGetFromObjStmTooLarge(t *testing.T) {
	// the pre-compression payload must itself exceed the 64 MiB cap;
	// it compresses to a few hundred bytes
	body := bytes.Repeat([]byte("q"), limits.MaxObjStmBytes+4096)
	compressed := zlibBytes(body)

	offsets := map[int]int{}
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.7\n")
	emit := func(n int, body string) {
		offsets[n] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", n, body)
	}
	emit(1, "<< /Type /Catalog /Pages 2 0 R >>")
	emit(2, "<< /Type /Pages /Kids [] /Count 0 >>")
	streamDict := fmt.Sprintf("<< /Type /ObjStm /N 1 /First 4 /Filter /FlateDecode /Length %d >>\nstream\n",
		len(compressed))
	emit(4, streamDict+string(compressed)+"\nendstream")

	xrefPos := buf.Len()
	rows := []struct {
		typ    uint64
		f2, f3 uint64
	}{
		{0, 0, 0},
		{1, uint64(offsets[1]), 0},
		{1, uint64(offsets[2]), 0},
		{0, 0, 0},
		{1, uint64(offsets[4]), 0},
		{0, 0, 0},
		{2, 4, 0},
	}
	var data bytes.Buffer
	for _, row := range rows {
		putBE(&data, row.typ, 1)
		putBE(&data, row.f2, 4)
		putBE(&data, row.f3, 2)
	}
	xrefDict := fmt.Sprintf("<< /Type /XRef /Size %d /W [1 4 2] /Root 1 0 R /Length %d >>\nstream\n",
		len(rows), data.Len())
	fmt.Fprintf(&buf, "5 0 obj\n%s", xrefDict)
	buf.Write(data.Bytes())
	buf.WriteString("\nendstream\nendobj\n")
	fmt.Fprintf(&buf, "startxref\n%d\n%%%%EOF\n", xrefPos)

	path := t.TempDir() + "/toobig.pdf"
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	r, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	_, err = r.Get(NewReference(6, 0), true)
	if err == nil {
		t.Fatal("oversized object stream resolved without error")
	}
	if _, ok := errors.AsType[*MalformedFileError](err); !ok {
		t.Errorf("got %T, want *MalformedFileError", err)
	}
}

// BenchmarkGetFromObjStm measures the cost of resolving every object of a
// compressed object stream; it guards against reintroducing the per-lookup
// full re-decode.
func BenchmarkGetFromObjStm(b *testing.B) {
	dir := b.TempDir()
	path := dir + "/objstm.pdf"
	const n = 4000
	w, err := Create(path, V1_7, nil)
	if err != nil {
		b.Fatal(err)
	}
	refs := make([]Reference, n)
	objs := make([]Object, n)
	for i := range refs {
		refs[i] = w.Alloc()
		objs[i] = Dict{"i": Integer(i), "s": String(strings.Repeat("x", 2000))}
	}
	if err := w.WriteCompressed(refs, objs...); err != nil {
		b.Fatal(err)
	}
	pagesRef := w.Alloc()
	if err := w.Put(pagesRef, Dict{"Type": Name("Pages"), "Count": Integer(0)}); err != nil {
		b.Fatal(err)
	}
	w.GetMeta().Catalog.Pages = pagesRef
	if err := w.Close(); err != nil {
		b.Fatal(err)
	}

	r, err := Open(path, nil)
	if err != nil {
		b.Fatal(err)
	}
	defer r.Close()

	for b.Loop() {
		for num := uint32(1); num <= uint32(n); num++ {
			if _, err := r.Get(NewReference(num, 0), true); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// objStmReaders opens the file at path once with each of the two readers,
// the one following the cross-reference information and the one built from
// a sequential scan, and calls check for each.
func objStmReaders(t *testing.T, path string, opt *ReaderOptions, check func(t *testing.T, r *Reader)) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("xref", func(t *testing.T) {
		r, err := NewReader(bytes.NewReader(data), int64(len(data)), opt)
		if err != nil {
			t.Fatal(err)
		}
		check(t, r)
	})
	t.Run("sequential", func(t *testing.T) {
		fi, err := SequentialScan(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		r, err := fi.MakeReader(opt)
		if err != nil {
			t.Fatal(err)
		}
		check(t, r)
	})
}

// TestXRefStreamIgnoresExternalData checks that the data of a
// cross-reference stream is read from the PDF file, even if the stream
// dictionary has an /F entry.
func TestXRefStreamIgnoresExternalData(t *testing.T) {
	b6 := "<< /K (six) >>"
	b7 := "<< /K (seven) >>"
	index := fmt.Sprintf("6 0\n7 %d\n", len(b6)+1)
	path := writeObjStmFileExtra(t, index, b6+"\n"+b7, "", "/F (x.bin)")

	fsys := fstest.MapFS{"x.bin": {Data: []byte("not the stream data")}}
	for name, opt := range map[string]*ReaderOptions{
		"no loader":   nil,
		"with loader": {ExternalFiles: FSExternalFiles(fsys)},
	} {
		t.Run(name, func(t *testing.T) {
			objStmReaders(t, path, opt, checkObjStmKeys)
		})
	}
}

// TestObjStmExternalData checks that the data of an object stream with an
// /F entry is read from the external file.
func TestObjStmExternalData(t *testing.T) {
	b6 := "<< /K (six) >>"
	b7 := "<< /K (seven) >>"
	index := fmt.Sprintf("6 0\n7 %d\n", len(b6)+1)
	// The in-file data has an unusable index of the same length, so that
	// /First is correct for the external data.
	junkIndex := strings.Repeat("x", len(index))
	path := writeObjStmFileExtra(t, junkIndex, b6+"\n"+b7, "/F (objstm.bin)", "")

	t.Run("with loader", func(t *testing.T) {
		fsys := fstest.MapFS{"objstm.bin": {Data: []byte(index + b6 + "\n" + b7)}}
		opt := &ReaderOptions{ExternalFiles: FSExternalFiles(fsys)}
		objStmReaders(t, path, opt, checkObjStmKeys)
	})
	t.Run("no loader", func(t *testing.T) {
		objStmReaders(t, path, nil, func(t *testing.T, r *Reader) {
			for _, num := range []uint32{6, 7} {
				if obj, _ := r.Get(NewReference(num, 0), true); obj != nil {
					t.Errorf("object %d: got %v, want nil", num, obj)
				}
			}
		})
	})
}

// TestObjStmExternalSelfReference checks an object stream whose /F entry
// refers to an object inside the same object stream.  The entry cannot be
// read without the stream, so it counts as null: the objects are read from
// the data in the PDF file, and reading them does not recurse.
func TestObjStmExternalSelfReference(t *testing.T) {
	b6 := "(objstm.bin)"
	b7 := "<< /K (seven) >>"
	index := fmt.Sprintf("6 0\n7 %d\n", len(b6)+1)
	path := writeObjStmFileExtra(t, index, b6+"\n"+b7, "/F 6 0 R", "")

	fsys := fstest.MapFS{"objstm.bin": {Data: []byte("not the stream data")}}
	opt := &ReaderOptions{ExternalFiles: FSExternalFiles(fsys)}
	objStmReaders(t, path, opt, func(t *testing.T, r *Reader) {
		obj, err := r.Get(NewReference(6, 0), true)
		if err != nil {
			t.Fatalf("object 6: %v", err)
		}
		if s, _ := obj.(String); string(s) != "objstm.bin" {
			t.Errorf("object 6: got %v, want (objstm.bin)", obj)
		}
		obj, err = r.Get(NewReference(7, 0), true)
		if err != nil {
			t.Fatalf("object 7: %v", err)
		}
		dict, ok := obj.(Dict)
		if !ok {
			t.Fatalf("object 7: got %T, want Dict", obj)
		}
		if got, _ := dict["K"].(String); string(got) != "seven" {
			t.Errorf("object 7: got %q, want %q", got, "seven")
		}
	})
}

// checkObjStmKeys checks the /K entries of objects 6 and 7 of a file written
// by writeObjStmFileExtra with the bodies used in the tests above.
func checkObjStmKeys(t *testing.T, r *Reader) {
	t.Helper()
	for num, want := range map[uint32]string{6: "six", 7: "seven"} {
		obj, err := r.Get(NewReference(num, 0), true)
		if err != nil {
			t.Fatalf("object %d: %v", num, err)
		}
		dict, ok := obj.(Dict)
		if !ok {
			t.Fatalf("object %d: got %T, want Dict", num, obj)
		}
		if got, _ := dict["K"].(String); string(got) != want {
			t.Errorf("object %d: got %q, want %q", num, got, want)
		}
	}
}
