// Copyright 2021 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func TestObjectStream(t *testing.T) {
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V1_7, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = addPage(w)
	if err != nil {
		t.Fatal(err)
	}

	refs := make([]Reference, 9)
	objs := make([]Object, len(refs))
	for i := range refs {
		refs[i] = w.Alloc()
		objs[i] = Name("obj" + strconv.Itoa(i))
	}

	err = w.Put(refs[1], objs[1])
	if err != nil {
		t.Fatal(err)
	}
	err = w.WriteCompressed([]Reference{refs[0], refs[3], refs[6]},
		objs[0], objs[3], objs[6])
	if err != nil {
		t.Fatal(err)
	}
	err = w.Put(refs[4], objs[4])
	if err != nil {
		t.Fatal(err)
	}
	err = w.WriteCompressed([]Reference{refs[2], refs[5], refs[8]},
		objs[2], objs[5], objs[8])
	if err != nil {
		t.Fatal(err)
	}
	err = w.Put(refs[7], objs[7])
	if err != nil {
		t.Fatal(err)
	}

	err = w.Close()
	if err != nil {
		t.Fatal(err)
	}

	r, err := NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}

	for i, ref := range refs {
		obj, err := Resolve(r, ref)
		if err != nil {
			t.Fatal(err)
		}
		if obj != objs[i] {
			t.Errorf("%d: got %s, want %s", i, obj, objs[i])
		}
	}
}

func TestReferenceChain(t *testing.T) {
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V1_7, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = addPage(w)
	if err != nil {
		t.Fatal(err)
	}

	a := w.Alloc()
	b := w.Alloc()
	err = w.Put(a, b)
	if err != nil {
		t.Fatal(err)
	}
	err = w.Put(b, Integer(42))
	if err != nil {
		t.Fatal(err)
	}
	err = w.Close()
	if err != nil {
		t.Fatal(err)
	}
	// err = os.WriteFile("test_ReferenceChain.pdf", buf.Bytes(), 0o666)
	// if err != nil {
	// 	t.Fatal(err)
	// }

	r, err := NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	x, err := Resolve(r, a)
	if err != nil {
		t.Fatal(err)
	}
	if x != Integer(42) {
		t.Errorf("got %v, want 42", x)
	}
}

func TestReferenceLoop(t *testing.T) {
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V1_7, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = addPage(w)
	if err != nil {
		t.Fatal(err)
	}

	a := w.Alloc()
	b := w.Alloc()
	err = w.Put(a, b)
	if err != nil {
		t.Fatal(err)
	}
	err = w.Put(b, a)
	if err != nil {
		t.Fatal(err)
	}
	err = w.Close()
	if err != nil {
		t.Fatal(err)
	}
	// err = os.WriteFile("test_ReferenceLoop.pdf", buf.Bytes(), 0o666)
	// if err != nil {
	// 	t.Fatal(err)
	// }

	r, err := NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Resolve(r, a)
	if err == nil {
		t.Error("reference loop not detected")
	}
}

// rawStream writes a stream object to w without going through
// [Writer.OpenStream], which rejects a /Length that is not a direct
// [Integer].  A conforming writer never produces such a file, so this is the
// only way to build one for the reader tests below.
//
// Object framing is left to [streamWriter], so that these files stay in step
// with the ones the library writes normally.  The wrapping which OpenStream
// would add is skipped: the stream is written neither encrypted nor filtered,
// so w must be an unencrypted writer and dict must describe unfiltered data.
func rawStream(t *testing.T, w *Writer, ref Reference, dict Dict, body []byte) {
	t.Helper()

	if w.isEncrypted() {
		t.Fatal("rawStream cannot write to an encrypted file")
	}
	err := w.setXRef(ref, &xRefEntry{Pos: w.w.pos, Generation: ref.Generation()})
	if err != nil {
		t.Fatal(err)
	}
	w.w.ref = ref

	sw := &streamWriter{parent: w, streamDict: dict, ref: ref}
	if _, err := sw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestIndirectStreamLength(t *testing.T) {
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V1_7, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = addPage(w)
	if err != nil {
		t.Fatal(err)
	}

	sLength := w.Alloc()
	sDict := Dict{
		"Length": sLength,
	}
	sRef := w.Alloc()
	rawStream(t, w, sRef, sDict, []byte("123456"))
	err = w.Put(sLength, Integer(6))
	if err != nil {
		t.Fatal(err)
	}
	err = w.Close()
	if err != nil {
		t.Fatal(err)
	}
	// err = os.WriteFile("test_IndirectStreamLength.pdf", buf.Bytes(), 0o666)
	// if err != nil {
	// 	t.Fatal(err)
	// }

	r, err := NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	sObj, err := NewCursor(r).Stream(sRef)
	if err != nil {
		t.Fatal(err)
	}
	// the indirect /Length has to be resolved for the stream to be read at
	// all; the entry itself does not survive into the Go representation
	if _, present := sObj.Dict["Length"]; present {
		t.Error("stream dictionary still carries a /Length entry")
	}
	if got := sObj.Length(); got != 6 {
		t.Errorf("wrong stream length: got %d, want 6", got)
	}
	sData, err := io.ReadAll(sObj.NewReader())
	if err != nil {
		t.Fatal(err)
	}
	if string(sData) != "123456" {
		t.Errorf("wrong stream data: got %q, want %q", sData, "123456")
	}
}

func TestStreamLengthInStream(t *testing.T) {
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V1_7, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = addPage(w)
	if err != nil {
		t.Fatal(err)
	}
	sLength := w.Alloc()
	sDict := Dict{
		"Length": sLength,
	}
	sRef := w.Alloc()
	rawStream(t, w, sRef, sDict, []byte("123456"))
	err = w.WriteCompressed([]Reference{sLength}, Integer(6))
	if err != nil {
		t.Fatal(err)
	}
	err = w.Close()
	if err != nil {
		t.Fatal(err)
	}
	// err = os.WriteFile("test_StreamLengthInStream.pdf", buf.Bytes(), 0o666)
	// if err != nil {
	// 	t.Fatal(err)
	// }

	r, err := NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	sObj, err := NewCursor(r).Stream(sRef)
	if err != nil {
		t.Fatal(err)
	}
	// the indirect /Length has to be resolved for the stream to be read at
	// all; the entry itself does not survive into the Go representation
	if _, present := sObj.Dict["Length"]; present {
		t.Error("stream dictionary still carries a /Length entry")
	}
	if got := sObj.Length(); got != 6 {
		t.Errorf("wrong stream length: got %d, want 6", got)
	}
	sData, err := io.ReadAll(sObj.NewReader())
	if err != nil {
		t.Fatal(err)
	}
	if string(sData) != "123456" {
		t.Errorf("wrong stream data: got %q, want %q", sData, "123456")
	}
}

func TestStreamLengthCycle(t *testing.T) {
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V1_7, nil)
	if err != nil {
		t.Fatal(err)
	}
	sLength := w.Alloc()
	sDict := Dict{
		"Length": sLength,
	}
	sRef := w.Alloc()
	rawStream(t, w, sRef, sDict, []byte("123456"))
	err = w.Put(sLength, sLength) // infinite reference cycle
	if err != nil {
		t.Fatal(err)
	}
	err = addPage(w, Name("Contents"), sRef)
	if err != nil {
		t.Fatal(err)
	}
	err = w.Close()
	if err != nil {
		t.Fatal(err)
	}
	// err = os.WriteFile("test_StreamLengthCycle.pdf", buf.Bytes(), 0o666)
	// if err != nil {
	// 	t.Fatal(err)
	// }

	r, err := NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	// the /Length is a broken reference cycle; the reader must not hang or
	// overflow, and recovers the stream extent by scanning for endstream
	sObj, err := NewCursor(r).Stream(sRef)
	if err != nil {
		t.Fatal(err)
	}
	sData, err := io.ReadAll(sObj.NewReader())
	if err != nil {
		t.Fatal(err)
	}
	if string(sData) != "123456" {
		t.Errorf("wrong stream data: got %q, want %q", sData, "123456")
	}
}

func TestStreamLengthCycle2(t *testing.T) {
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V1_7, nil)
	if err != nil {
		t.Fatal(err)
	}
	xRef := w.Alloc()
	err = addPage(w, Name("Rotate"), xRef)
	if err != nil {
		t.Fatal(err)
	}
	// Manually construct two object streams, so that the length of each
	// stream is contained in the other stream.
	L1 := w.Alloc()
	L2 := w.Alloc()
	sDict1 := Dict{
		"Length": L2,
		"Type":   Name("ObjStm"),
		"N":      Integer(2),
		"First":  Integer(8),
	}
	sRef1 := w.Alloc()
	rawStream(t, w, sRef1, sDict1, fmt.Appendf(nil, "%d 0\n%d 2\n6\n90",
		L1.Number(), xRef.Number()))
	sDict2 := Dict{
		"Length": L1,
		"Type":   Name("ObjStm"),
		"N":      Integer(1),
		"First":  Integer(4),
	}
	sRef2 := w.Alloc()
	rawStream(t, w, sRef2, sDict2, fmt.Appendf(nil, "%d 0\n12", L2.Number()))
	w.xref[L2.Number()] = &xRefEntry{
		InStream: sRef2,
		Pos:      0,
	}
	w.xref[L1.Number()] = &xRefEntry{
		InStream: sRef1,
		Pos:      0,
	}
	w.xref[xRef.Number()] = &xRefEntry{
		InStream: sRef1,
		Pos:      1,
	}

	err = w.Close()
	if err != nil {
		t.Fatal(err)
	}
	// err = os.WriteFile("test_StreamLengthCycle2.pdf", buf.Bytes(), 0o666)
	// if err != nil {
	// 	t.Fatal(err)
	// }

	r, err := NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = NewCursor(r).Stream(xRef)
	if err == nil {
		t.Error("reference loop not detected")
	}
}

// TestStreamLengthStreamCycle checks that a regular stream whose indirect
// /Length resolves, through a cycle, to a stream object is read without
// recursing without bound.  Resolving the length here would re-enter the stream
// reader, which the maxRefDepth guard does not catch; the unresolvable length
// is instead treated as broken and the extent recovered by scanning for
// endstream.
func TestStreamLengthStreamCycle(t *testing.T) {
	// build returns a PDF in which objects 1..len(targets) are all streams;
	// stream i declares "/Length (targets[i-1]) 0 R", so every /Length
	// reference points at another stream.
	build := func(targets []int) []byte {
		n := len(targets)
		catalog := n + 1
		pages := n + 2
		offsets := make([]int, n+3) // 1-based; index 0 unused
		var b bytes.Buffer
		b.WriteString("%PDF-1.7\n")
		for i := 1; i <= n; i++ {
			offsets[i] = b.Len()
			fmt.Fprintf(&b, "%d 0 obj\n<< /Length %d 0 R >>\nstream\nXX\nendstream\nendobj\n",
				i, targets[i-1])
		}
		offsets[catalog] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n<< /Type /Catalog /Pages %d 0 R >>\nendobj\n", catalog, pages)
		offsets[pages] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n<< /Type /Pages /Kids [] /Count 0 >>\nendobj\n", pages)
		xrefOff := b.Len()
		fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f\r\n", n+3)
		for i := 1; i <= n+2; i++ {
			fmt.Fprintf(&b, "%010d 00000 n\r\n", offsets[i])
		}
		fmt.Fprintf(&b, "trailer\n<< /Size %d /Root %d 0 R >>\nstartxref\n%d\n%%%%EOF\n",
			n+3, catalog, xrefOff)
		return b.Bytes()
	}

	cases := []struct {
		name    string
		targets []int
	}{
		{"self", []int{1}},        // 1 -> 1
		{"mutual", []int{2, 1}},   // 1 -> 2 -> 1
		{"chain", []int{2, 3, 1}}, // 1 -> 2 -> 3 -> 1
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := build(tc.targets)
			r, err := NewReader(bytes.NewReader(data), int64(len(data)), nil)
			if err != nil {
				t.Fatalf("NewReader: %v", err)
			}
			// reading the stream resolves its cyclic /Length; this must
			// recover gracefully rather than overflow the stack
			obj, err := r.Get(NewReference(1, 0), true)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			stm, ok := obj.(*Stream)
			if !ok {
				t.Fatalf("got %T, want *Stream", obj)
			}
			content, err := io.ReadAll(stm.NewReader())
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if string(content) != "XX" {
				t.Errorf("content = %q, want %q", content, "XX")
			}
		})
	}
}

func TestReaderGoFuzz(t *testing.T) {
	// found by go-fuzz - check that the reader doesn't panic
	cases := []string{
		"%PDF-1.0\n0 0obj<startxref8",
		"%PDF-1.0\n0 0obj(startxref8",
		"%PDF-1.0\n0 0obj<</Length -40>>stream\nstartxref8\n",
		"%PDF-1.0\n0 0obj<</ 0 0%startxref8",
	}
	for _, test := range cases {
		buf := strings.NewReader(test)
		_, _ = NewReader(buf, int64(len(test)), nil)
	}
}

// FuzzReader tests that NewReader does not panic on random inputs.
func FuzzReader(f *testing.F) {
	vv := []Version{V1_0, V1_1, V1_2, V1_3, V1_4, V1_5, V1_6, V1_7, V2_0}
	buf := &bytes.Buffer{}
	for i := range 5 {
		for _, v := range vv {
			buf.Reset()

			opts := &WriterOptions{HumanReadable: true}
			w, err := NewWriter(buf, v, opts)
			if err != nil {
				f.Fatal(err)
			}
			err = addPage(w)
			if err != nil {
				f.Fatal(err)
			}
			switch i {
			case 0:
				// pass
			case 1:
				w.meta.Info.Title = Text("test")
			case 2:
				w.meta.Info.ModDate = Date(time.Now())
			case 3:
				w.meta.Catalog.AA = Dict{
					"O": Integer(1),
				}
			case 4:
				err = w.Put(w.Alloc(), String("AAAAAAAAAAAAAAAAAA"))
				if err != nil {
					f.Fatal(err)
				}
			}
			err = w.Close()
			if err != nil {
				if IsWrongVersion(err) {
					continue
				}
				f.Fatal(err)
			}

			new := make([]byte, buf.Len())
			copy(new, buf.Bytes())
			f.Add(new)
		}
	}

	// encryption fixtures
	namedCF, _ := buildNamedCFFile(f)
	f.Add(namedCF)
	f.Add(buildAttachmentsOnlyFile(f).data)
	f.Add(buildDanglingEncryptFile(f, []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [] /Count 0 >>",
	}, "9 0 R"))
	f.Add(buildSigContentsFile(f, V1_7))
	f.Add(buildSigContentsFile(f, V2_0))

	f.Fuzz(func(t *testing.T, in []byte) {
		buf := bytes.NewReader(in)
		r, err := NewReader(buf, int64(len(in)), nil)
		if err != nil {
			return
		}
		for key, entry := range r.xref {
			if entry.IsFree() {
				continue
			}
			r.Get(NewReference(key, entry.Generation), true)
		}
	})
}

func addPage(w *Writer, args ...Object) error {
	pRef := w.Alloc()
	ppRef := w.Alloc()
	pageDict := Dict{
		"Type":      Name("Page"),
		"Parent":    ppRef,
		"Resources": Dict{},
		"MediaBox":  &Rectangle{URx: 100, URy: 100},
	}
	for i := 0; i < len(args); i += 2 {
		pageDict[args[i].(Name)] = args[i+1]
	}
	err := w.Put(pRef, pageDict)
	if err != nil {
		return err
	}
	err = w.Put(ppRef, Dict{
		"Type":  Name("Pages"),
		"Kids":  Array{pRef},
		"Count": Integer(1),
	})
	if err != nil {
		return err
	}
	w.GetMeta().Catalog.Pages = ppRef
	return nil
}

func TestReaderWithPreamble(t *testing.T) {
	// create a valid PDF in memory
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V1_7, nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := w.Alloc()
	err = w.Put(ref, Name("TestValue"))
	if err != nil {
		t.Fatal(err)
	}
	err = addPage(w)
	if err != nil {
		t.Fatal(err)
	}
	err = w.Close()
	if err != nil {
		t.Fatal(err)
	}

	// prepend 4 bytes of junk before the PDF data
	preamble := []byte{0xDE, 0xAD, 0xBE, 0xEF}
	data := append(preamble, buf.Bytes()...)

	r, err := NewReader(bytes.NewReader(data), int64(len(data)), nil)
	if err != nil {
		t.Fatal(err)
	}

	if r.meta.Version != V1_7 {
		t.Errorf("expected version %d, got %d", V1_7, r.meta.Version)
	}

	obj, err := r.Get(ref, true)
	if err != nil {
		t.Fatal(err)
	}
	if obj != Name("TestValue") {
		t.Errorf("expected TestValue, got %v", obj)
	}
}

// TestNewReaderNestedArrayBomb checks that opening a PDF whose catalog
// contains a deeply nested array is rejected as malformed. Reader-side
// counterpart to TestReadObjectNestedArrayBomb.
func TestNewReaderNestedArrayBomb(t *testing.T) {
	const depth = maxScannerNestDepth + 1
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	off1 := b.Len()
	b.WriteString("1 0 obj\n<</Type/Catalog/Pages 2 0 R/X[")
	b.WriteString(strings.Repeat("[", depth))
	b.WriteString(strings.Repeat("]", depth))
	b.WriteString("]>>\nendobj\n")
	off2 := b.Len()
	b.WriteString("2 0 obj\n<</Type/Pages/Kids[]/Count 0>>\nendobj\n")
	xrefOff := b.Len()
	fmt.Fprintf(&b, "xref\n0 3\n")
	b.WriteString("0000000000 65535 f\r\n")
	fmt.Fprintf(&b, "%010d 00000 n\r\n", off1)
	fmt.Fprintf(&b, "%010d 00000 n\r\n", off2)
	fmt.Fprintf(&b, "trailer\n<</Size 3/Root 1 0 R>>\nstartxref\n%d\n%%%%EOF\n", xrefOff)

	data := b.Bytes()
	_, err := NewReader(bytes.NewReader(data), int64(len(data)), nil)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !IsMalformed(err) {
		t.Errorf("expected *MalformedFileError, got %T: %v", err, err)
	}
}

// compile time test
var _ Getter = &Reader{}

// rawFileWithObject3 returns a PDF file whose xref table places object 3 at
// byte offset off3, or at the start of tail when off3 is negative.  The tail
// is appended after the end of the file proper, so that it may be cut short
// without damaging the xref table or trailer.
func rawFileWithObject3(tail string, off3 int) []byte {
	b := &bytes.Buffer{}
	b.WriteString("%PDF-1.7\n")
	o1 := b.Len()
	b.WriteString("1 0 obj\n<</Type/Catalog/Pages 2 0 R>>\nendobj\n")
	o2 := b.Len()
	b.WriteString("2 0 obj\n<</Type/Pages/Kids[]/Count 0>>\nendobj\n")
	xref := b.Len()
	tailStart := xref + 200
	if off3 < 0 {
		off3 = tailStart
	}
	fmt.Fprintf(b, "xref\n0 4\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n",
		o1, o2, off3)
	fmt.Fprintf(b, "trailer\n<</Size 4/Root 1 0 R>>\nstartxref\n%d\n%%%%EOF\n", xref)
	for b.Len() < tailStart {
		b.WriteByte(' ')
	}
	b.WriteString(tail)
	return b.Bytes()
}

// TestGetUnreadableObject checks that an object which cannot be read because
// the file ends early, or because its xref offset lies beyond the end of the
// file, gives a MalformedFileError.  A bare io.EOF would be taken for an I/O
// failure, and readers and the Copier could not treat the object as null.
func TestGetUnreadableObject(t *testing.T) {
	cases := map[string][]byte{
		"beyond EOF": rawFileWithObject3("", 1<<30),
		"at EOF":     rawFileWithObject3("", -1),
		"header":     rawFileWithObject3("3 0 ob", -1),
		"body":       rawFileWithObject3("3 0 obj\n<</A (x", -1),
		"no endobj":  rawFileWithObject3("3 0 obj\n<</A 1>>\n", -1),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			r, err := NewReader(bytes.NewReader(data), int64(len(data)), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.Get(NewReference(3, 0), true)
			if !IsMalformed(err) {
				t.Errorf("got error %v, want MalformedFileError", err)
			}
		})
	}
}

// TestGetMissingEndobj checks that an object whose "endobj" keyword is
// missing can be read, when it is followed by the next object.
func TestGetMissingEndobj(t *testing.T) {
	data := rawFileWithObject3("3 0 obj\n<</A 1>>\n4 0 obj\n<<>>\nendobj\n", -1)
	r, err := NewReader(bytes.NewReader(data), int64(len(data)), nil)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := r.Get(NewReference(3, 0), true)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(Dict{"A": Integer(1)}, obj); diff != "" {
		t.Errorf("wrong object (-want +got):\n%s", diff)
	}
}

// objGetter is a Getter which serves objects from a map.
type objGetter map[Reference]Native

func (g objGetter) GetMeta() *MetaInfo { return &MetaInfo{Version: V1_7} }

func (g objGetter) Get(ref Reference, _ bool) (Native, error) { return g[ref], nil }

// TestGetFromObjStmTruncated checks that a truncated object stream index, and
// a truncated object inside an object stream, give a MalformedFileError.
func TestGetFromObjStmTruncated(t *testing.T) {
	sRef := NewReference(10, 0)
	cases := []struct {
		name  string
		n     int
		first int
		data  string
	}{
		{"index", 2, 0, "1 0 2"},
		{"object", 1, 4, "1 0 (abc"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stm := NewStream(Dict{
				"Type":  Name("ObjStm"),
				"N":     Integer(c.n),
				"First": Integer(c.first),
			}, []byte(c.data))
			g := objGetter{sRef: stm}
			getInt := safeGetInteger(g, false)
			_, err := getFromObjStm(g, 1, sRef, getInt, newObjstmCache())
			if !IsMalformed(err) {
				t.Errorf("got error %v, want MalformedFileError", err)
			}
		})
	}
}

// buildSigContentsFile returns an encrypted file containing a signature
// dictionary, whose /Contents is stored without encryption.  The file opens
// without a password.
func buildSigContentsFile(tb testing.TB, v Version) []byte {
	tb.Helper()
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, v, &WriterOptions{OwnerPassword: "owner"})
	if err != nil {
		tb.Fatal(err)
	}
	if err := addPage(w); err != nil {
		tb.Fatal(err)
	}
	sig := Dict{
		"Type":      Name("Sig"),
		"ByteRange": Array{Integer(0), Integer(1), Integer(2), Integer(3)},
		"Contents":  String("signature bytes!"),
		"Reason":    String("encrypted reason"),
	}
	if err := w.Put(w.Alloc(), sig); err != nil {
		tb.Fatal(err)
	}
	if err := w.Close(); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

// withStartXRef returns a copy of data whose last startxref value is
// replaced by val.
func withStartXRef(t *testing.T, data []byte, val string) []byte {
	t.Helper()
	i := bytes.LastIndex(data, []byte("startxref"))
	if i < 0 {
		t.Fatal("no startxref keyword")
	}
	j := bytes.Index(data[i:], []byte("%%EOF"))
	if j < 0 {
		t.Fatal("no end-of-file marker")
	}
	var out []byte
	out = append(out, data[:i]...)
	out = append(out, "startxref\n"+val+"\n"...)
	return append(out, data[i+j:]...)
}

// TestNewReaderRebuildsXRef checks that a file whose startxref value does
// not lead to a cross-reference section is opened by scanning for objects.
func TestNewReaderRebuildsXRef(t *testing.T) {
	data := writeBaseFile(t, nil, "rebuilt")
	pos := lastStartXRef(t, data)
	for _, val := range []string{
		strconv.FormatInt(pos+1, 10),
		strconv.FormatInt(pos-20, 10),
		"-1",
		"0",
		strconv.Itoa(len(data) + 100),
		"x",
	} {
		t.Run(val, func(t *testing.T) {
			bad := withStartXRef(t, data, val)

			r, err := NewReader(bytes.NewReader(bad), int64(len(bad)), nil)
			if err != nil {
				t.Fatal(err)
			}
			meta := r.GetMeta()
			if meta.Catalog.Pages == 0 {
				t.Fatal("no page tree")
			}
			if _, err := NewCursor(r).DictTyped(meta.Catalog.Pages, "Pages"); err != nil {
				t.Error(err)
			}
			if got := meta.Info.Title.String(); got != "rebuilt" {
				t.Errorf("title %q, want %q", got, "rebuilt")
			}
			if r.XRefOffsets() != nil {
				t.Errorf("unexpected xref offsets %v", r.XRefOffsets())
			}
			for _, key := range []Name{"Size", "Prev", "Type", "W", "Index"} {
				if _, ok := meta.Trailer[key]; ok {
					t.Errorf("trailer has /%s", key)
				}
			}
			if meta.Trailer["Root"] == nil {
				t.Error("trailer has no /Root")
			}

			_, err = newReaderFromXRef(bytes.NewReader(bad), int64(len(bad)), &ReaderOptions{})
			if !IsMalformed(err) {
				t.Errorf("got %v, want a malformed-file error", err)
			}
		})
	}
}

// TestNewReaderRebuildsCatalog checks that a file whose cross-reference
// table reads, but leads to no usable document catalog, is opened by
// scanning for objects.
func TestNewReaderRebuildsCatalog(t *testing.T) {
	data := writeBaseFile(t, nil, "")
	pos := lastStartXRef(t, data)
	// shift all objects, so that every table offset is wrong, and keep
	// startxref pointing at the table
	i := bytes.Index(data, []byte("\n1 0 obj")) + 1
	bad := slices.Concat(data[:i], []byte("\n\n\n"), data[i:])
	bad = withStartXRef(t, bad, strconv.FormatInt(pos+3, 10))

	xr := &Reader{r: bytes.NewReader(bad), size: int64(len(bad))}
	if _, _, err := xr.readXRef(); err != nil {
		t.Fatalf("cross-reference table unreadable: %v", err)
	}

	r, err := NewReader(bytes.NewReader(bad), int64(len(bad)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.GetMeta().Catalog.Pages == 0 {
		t.Error("no page tree")
	}

	if _, err := newReaderFromXRef(bytes.NewReader(bad), int64(len(bad)), &ReaderOptions{}); err == nil {
		t.Error("table offsets unexpectedly usable")
	}
}

// TestNewReaderRebuildEncrypted checks that authentication works for a
// file whose cross-reference table is rebuilt, and that a failed
// authentication is reported as such.
func TestNewReaderRebuildEncrypted(t *testing.T) {
	data := writeBaseFile(t, &WriterOptions{UserPassword: "u", OwnerPassword: "o"}, "secret")
	bad := withStartXRef(t, data, "-1")

	_, err := NewReader(bytes.NewReader(bad), int64(len(bad)), nil)
	if _, ok := errors.AsType[*AuthenticationError](err); !ok {
		t.Errorf("got %v, want an authentication error", err)
	}

	r, err := NewReader(bytes.NewReader(bad), int64(len(bad)), &ReaderOptions{Password: "u"})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.GetMeta().Info.Title.String(); got != "secret" {
		t.Errorf("title %q, want %q", got, "secret")
	}
}

// TestNewReaderRebuildEncryptedObjStm checks that the objects inside the
// encrypted object streams of a file are found when its cross-reference
// table is rebuilt.
func TestNewReaderRebuildEncryptedObjStm(t *testing.T) {
	wopt := &WriterOptions{UserPassword: "u", OwnerPassword: "o"}
	bad, refs := damagedFile(t, V1_7, wopt, true, "")

	r, err := NewReader(bytes.NewReader(bad), int64(len(bad)), &ReaderOptions{Password: "u"})
	if err != nil {
		t.Fatal(err)
	}
	if r.startXRef != 0 {
		t.Fatal("the test file opens through its cross-reference table")
	}
	for i, want := range []Name{"keep", "old", "drop"} {
		if r.xref[refs[i].Number()].InStream == 0 {
			t.Errorf("object %s is not in an object stream", refs[i])
		}
		if obj, err := r.Get(refs[i], true); err != nil || obj != want {
			t.Errorf("object %s reads as %v, %v, want %s", refs[i], obj, err, want)
		}
	}
}

func TestReaderFileSize(t *testing.T) {
	buf := &bytes.Buffer{}
	w, err := NewWriter(buf, V1_7, nil)
	if err != nil {
		t.Fatal(err)
	}
	pagesRef := w.Alloc()
	pageRef := w.Alloc()
	err = w.Put(pageRef, Dict{
		"Type":     Name("Page"),
		"Parent":   pagesRef,
		"MediaBox": Array{Integer(0), Integer(0), Integer(100), Integer(100)},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = w.Put(pagesRef, Dict{
		"Type":  Name("Pages"),
		"Kids":  Array{pageRef},
		"Count": Integer(1),
	})
	if err != nil {
		t.Fatal(err)
	}
	w.GetMeta().Catalog.Pages = pagesRef
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	r, err := NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.FileSize(); got != int64(buf.Len()) {
		t.Errorf("FileSize() = %d, want %d", got, buf.Len())
	}
}
