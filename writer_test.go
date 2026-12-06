// Copyright 2021 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"bytes"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func TestWriter(t *testing.T) {
	out := &bytes.Buffer{}

	opt := &WriterOptions{
		ID:              [][]byte{},
		OwnerPassword:   "test",
		UserPermissions: PermCopy,
	}
	w, err := NewWriter(out, V1_7, opt)
	if err != nil {
		t.Fatal(err)
	}
	encryptDict, err := w.w.enc.AsDict(w.meta.Version)
	if err != nil {
		t.Fatal(err)
	}
	encInfo1 := AsString(encryptDict)

	author := Text("Jochen Voß")
	w.GetMeta().Info = &Info{
		Title:        Text("PDF Test Document"),
		Author:       author,
		Subject:      Text("Testing"),
		Keywords:     Text("PDF, testing, Go"),
		CreationDate: Date(time.Now()),
	}

	refs := []Reference{w.Alloc()}
	err = w.WriteCompressed(refs,
		Dict{
			"Type":     Name("Font"),
			"Subtype":  Name("Type1"),
			"BaseFont": Name("Helvetica"),
			"Encoding": Name("MacRomanEncoding"),
		})
	if err != nil {
		t.Fatal(err)
	}
	font := refs[0]

	contentRef := w.Alloc()
	stream, err := w.OpenStream(contentRef, Dict{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = stream.Write([]byte(`BT
/F1 24 Tf
30 30 Td
(Hello World) Tj
ET
`))
	if err != nil {
		t.Fatal(err)
	}
	err = stream.Close()
	if err != nil {
		t.Fatal(err)
	}

	resources := Dict{
		"Font": Dict{"F1": font},
	}

	pagesRef := w.Alloc()
	pages := Dict{
		"Type":  Name("Pages"),
		"Kids":  Array{},
		"Count": Integer(0),
	}

	page1 := w.Alloc()
	err = w.Put(page1, Dict{
		"Type":      Name("Page"),
		"MediaBox":  Array{Integer(0), Integer(0), Integer(200), Integer(100)},
		"Resources": resources,
		"Contents":  contentRef,
		"Parent":    pagesRef,
	})
	if err != nil {
		t.Fatal(err)
	}

	pages["Kids"] = append(pages["Kids"].(Array), page1)
	pages["Count"] = pages["Count"].(Integer) + 1
	err = w.Put(pagesRef, pages)
	if err != nil {
		t.Fatal(err)
	}

	w.GetMeta().Catalog.Pages = pagesRef

	err = w.Close()
	if err != nil {
		t.Fatal(err)
	}

	// os.WriteFile("debug.pdf", out.Bytes(), 0o644)

	outData := out.Bytes()
	outR := bytes.NewReader(outData)
	r, err := NewReader(outR, int64(len(outData)), nil)
	if err != nil {
		t.Fatal(err)
	}
	encryptDict, err = r.enc.AsDict(w.meta.Version)
	if err != nil {
		t.Fatal(err)
	}
	encInfo2 := AsString(encryptDict)

	if encInfo1 != encInfo2 {
		t.Error("encryption dictionaries differ")
	}

	if r.meta.Info == nil {
		t.Fatal("no document information dictionary")
	}
	if x := r.meta.Info.Author; x != author {
		t.Errorf("wrong author %q", x)
	}
}

type testCloseWriter struct {
	isClosed bool
}

func (w *testCloseWriter) Write(p []byte) (int, error) {
	return len(p), nil
}

func (w *testCloseWriter) Close() error {
	w.isClosed = true
	return nil
}

// TestClose tests that the writer does not close the underlying
// io.Writer, unless .closeDownstream is set.
func TestClose(t *testing.T) {
	for _, doClose := range []bool{true, false} {
		w := &testCloseWriter{}
		out, err := NewWriter(w, V1_7, nil)
		if err != nil {
			t.Fatal(err)
		}
		out.closeOrigW = doClose

		out.GetMeta().Catalog.Pages = out.Alloc() // pretend we have pages

		err = out.Close()
		if err != nil {
			t.Fatal(err)
		}

		if doClose != w.isClosed {
			t.Errorf("expected %v, got %v", doClose, w.isClosed)
		}
	}
}

func TestWriterGet(t *testing.T) {
	for _, name := range []string{"direct", "objStm"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, name+".pdf")
			w, err := Create(file, V2_0, nil)
			if err != nil {
				t.Fatal(err)
			}
			w.GetMeta().Catalog.Pages = w.Alloc() // pretend we have pages

			testObjects := []Object{
				nil,
				Array{Integer(1), Integer(2), Integer(3), NewReference(999, 1)},
				Boolean(true),
				Dict{
					"foo": Integer(1),
					"bar": Integer(2),
					"baz": Name("3"),
				},
				Integer(42),
				Name("test"),
				Real(3.14),
				String("test"),
			}
			refs := make([]Reference, len(testObjects))
			for i := range len(testObjects) {
				refs[i] = w.Alloc()
			}

			// write test objects
			if name == "direct" {
				for i, obj := range testObjects {
					err := w.Put(refs[i], obj)
					if err != nil {
						t.Fatal(err)
					}
				}
			} else {
				err = w.WriteCompressed(refs, testObjects...)
				if err != nil {
					t.Fatal(err)
				}
			}

			// Check whether the write position is still correct after reading the
			// first object. If the write position is not correct, the extra object
			// will overwrite some or all of the objects.
			_, err = w.Get(refs[0], true)
			if err != nil {
				t.Fatal(err)
			}
			extraRef := w.Alloc()
			extraObj := Name(strings.Repeat("x", 1000))
			err = w.Put(extraRef, extraObj)
			if err != nil {
				t.Fatal(err)
			}

			// read back the objects
			for i, ref := range refs {
				obj, err := w.Get(ref, true)
				if err != nil {
					t.Fatalf("error reading object %d: %v", i, err)
				}
				if !Equal(obj, testObjects[i]) {
					t.Errorf("expected %v, got %v", testObjects[i], obj)
				}
			}
			obj, err := NewCursor(w).Name(extraRef)
			if err != nil {
				t.Errorf("error reading extra object: %v", err)
			} else if obj != extraObj {
				t.Errorf("expected %v, got %v", extraObj, obj)
			}

			err = w.Close()
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWriter_ID(t *testing.T) {
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V2_0, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.GetMeta().Catalog.Pages = w.Alloc() // pretend we have pages
	w.GetMeta().ID = [][]byte{[]byte("0123456789abcdef"), []byte("0123456789ABCDEF")}
	err = w.Close()
	if err != nil {
		t.Fatal(err)
	}

	r, err := NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.meta.ID, w.meta.ID) {
		t.Errorf("expected %v, got %v", w.meta.ID, r.meta.ID)
	}
}

// TestWriterOptionsID checks how WriterOptions.ID becomes the /ID entry of
// a new file.
func TestWriterOptionsID(t *testing.T) {
	a := []byte("0123456789abcdef")
	b := []byte("0123456789ABCDEF")
	for _, test := range []struct {
		name string
		id   [][]byte
		want [][]byte
	}{
		{"one", [][]byte{a}, [][]byte{a, a}},
		{"two", [][]byte{a, b}, [][]byte{a, b}},
		{"three", [][]byte{a, b, a}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			buf := &bytes.Buffer{}
			w, err := NewWriter(buf, V1_7, &WriterOptions{ID: test.id})
			if test.want == nil {
				if err == nil {
					t.Error("invalid ID accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			w.GetMeta().Catalog.Pages = w.Alloc() // pretend we have pages
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			r, err := NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(test.want, r.GetMeta().ID); diff != "" {
				t.Errorf("ID mismatch (-want +got):\n%s", diff)
			}
		})
	}

	// a non-nil empty slice requests a random identifier
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V1_7, &WriterOptions{ID: [][]byte{}})
	if err != nil {
		t.Fatal(err)
	}
	id := w.GetMeta().ID
	if len(id) != 2 || len(id[0]) != 16 || !bytes.Equal(id[0], id[1]) {
		t.Errorf("got ID %x, want two equal 16-byte strings", id)
	}
}

// TestWriterGeneration checks that objects in a new file must have object
// numbers other than 0 and generation number 0 (PDF 7.3.10).
func TestWriterGeneration(t *testing.T) {
	w, err := NewWriter(&bytes.Buffer{}, V1_7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Put(NewReference(50, 3), Integer(1)); err == nil {
		t.Error("Put with generation 3 succeeded")
	}
	if _, err := w.OpenStream(NewReference(51, 3), nil); err == nil {
		t.Error("OpenStream with generation 3 succeeded")
	}
	if err := w.Put(Reference(0), Integer(1)); err == nil {
		t.Error("Put with object number 0 succeeded")
	}
	if err := w.Put(NewReference(52, 0), Integer(1)); err != nil {
		t.Error(err)
	}
}

// TestOpenStreamEncodeFailure checks that an OpenStream call which fails
// because a filter cannot encode leaves the writer unchanged: the reference
// can be used again, and the file reads back correctly.
func TestOpenStreamEncodeFailure(t *testing.T) {
	for _, encrypted := range []bool{false, true} {
		t.Run(fmt.Sprintf("encrypted=%t", encrypted), func(t *testing.T) {
			var opt *WriterOptions
			if encrypted {
				opt = &WriterOptions{OwnerPassword: "test"}
			}
			out := &bytes.Buffer{}
			w, err := NewWriter(out, V1_7, opt)
			if err != nil {
				t.Fatal(err)
			}

			ref := w.Alloc()
			if _, err := w.OpenStream(ref, nil, FilterJPX{}); err == nil {
				t.Fatal("JPXDecode: expected an error")
			}

			// an object written in between must not take the place of ref
			other := w.Alloc()
			if err := w.Put(other, Integer(42)); err != nil {
				t.Fatal(err)
			}

			data := []byte("stream data")
			stm, err := w.OpenStream(ref, nil, FilterFlate{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := stm.Write(data); err != nil {
				t.Fatal(err)
			}
			if err := stm.Close(); err != nil {
				t.Fatal(err)
			}

			pages := w.Alloc()
			w.GetMeta().Catalog.Pages = pages
			err = w.Put(pages, Dict{"Type": Name("Pages"), "Kids": Array{}, "Count": Integer(0)})
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}

			r, err := NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()), nil)
			if err != nil {
				t.Fatal(err)
			}
			obj, err := r.Get(other, true)
			if err != nil {
				t.Fatal(err)
			}
			if obj != Integer(42) {
				t.Errorf("got %v, want 42", obj)
			}
			obj, err = r.Get(ref, true)
			if err != nil {
				t.Fatal(err)
			}
			s, ok := obj.(*Stream)
			if !ok {
				t.Fatalf("got %T, want *Stream", obj)
			}
			got, err := ReadAll(r, nil, s, 1024)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, data) {
				t.Errorf("got %q, want %q", got, data)
			}
		})
	}
}
