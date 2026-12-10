// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf_test

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"testing"
	"testing/fstest"
	"testing/iotest"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/file"
	"seehuhn.de/go/pdf/internal/debug/memfile"
)

// junkData is in-file stream data which no flate decoder accepts.
const junkData = "this is not flate data"

// buildExternalFile writes a PDF file with the given streams and returns
// the file contents.  Each stream has the in-file data junkData and a
// /Filter which cannot decode it.
func buildExternalFile(t *testing.T, opt *pdf.WriterOptions, build func(w *pdf.Writer)) []byte {
	t.Helper()
	w, mem := memfile.NewPDFWriter(t, pdf.V1_7, opt)
	build(w)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return mem.Data
}

// putJunkStream writes a stream with the given dictionary and the in-file
// data junkData.  It uses the unchecked [pdf.Writer.Put], since OpenStream
// refuses the entries for external stream data.
func putJunkStream(t *testing.T, w *pdf.Writer, ref pdf.Reference, dict pdf.Dict) {
	t.Helper()
	if dict["Filter"] == nil {
		dict["Filter"] = pdf.Name("FlateDecode")
	}
	if err := w.Put(ref, pdf.NewStream(dict, []byte(junkData))); err != nil {
		t.Fatal(err)
	}
}

func openExternalReader(t *testing.T, data []byte, opt *pdf.ReaderOptions) *pdf.Reader {
	t.Helper()
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)), opt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func decodeRef(t *testing.T, r pdf.Getter, ref pdf.Reference) ([]byte, error) {
	t.Helper()
	obj, err := pdf.Resolve(r, ref)
	if err != nil {
		t.Fatal(err)
	}
	stm, ok := obj.(*pdf.Stream)
	if !ok {
		t.Fatalf("got %T, want stream", obj)
	}
	rc, err := pdf.DecodeStream(r, nil, stm)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func deflate(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExternalStreamData(t *testing.T) {
	plain := []byte("external data")
	fsys := fstest.MapFS{
		"dir/plain.bin": {Data: plain},
		"dir/flate.bin": {Data: deflate(t, plain)},
	}

	tests := []struct {
		name string
		dict pdf.Dict
	}{
		{"string", pdf.Dict{"F": pdf.String("dir/plain.bin")}},
		{"dict", pdf.Dict{"F": pdf.Dict{
			"Type": pdf.Name("Filespec"),
			"F":    pdf.String("dir/plain.bin"),
		}}},
		{"unicode name preferred", pdf.Dict{"F": pdf.Dict{
			"F":  pdf.String("missing.bin"),
			"UF": pdf.String("dir/plain.bin"),
		}}},
		{"ffilter", pdf.Dict{
			"F":       pdf.String("dir/flate.bin"),
			"FFilter": pdf.Name("FlateDecode"),
		}},
		{"ffilter array", pdf.Dict{
			"F":            pdf.String("dir/flate.bin"),
			"FFilter":      pdf.Array{pdf.Name("FlateDecode")},
			"FDecodeParms": pdf.Array{nil},
		}},
		{"ffilter with parms", pdf.Dict{
			"F":            pdf.String("dir/flate.bin"),
			"FFilter":      pdf.Name("FlateDecode"),
			"FDecodeParms": pdf.Dict{"Predictor": pdf.Integer(1)},
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var ref pdf.Reference
			data := buildExternalFile(t, nil, func(w *pdf.Writer) {
				ref = w.Alloc()
				putJunkStream(t, w, ref, test.dict)
			})
			r := openExternalReader(t, data, &pdf.ReaderOptions{
				ExternalFiles: pdf.FSExternalFiles(fsys),
			})
			got, err := decodeRef(t, r, ref)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, plain) {
				t.Errorf("got %q, want %q", got, plain)
			}
		})
	}
}

// TestExternalStreamEncrypted checks that external data is used as it is,
// even in an encrypted document.
func TestExternalStreamEncrypted(t *testing.T) {
	plain := []byte("external data")
	fsys := fstest.MapFS{"x.bin": {Data: plain}}

	var ref pdf.Reference
	data := buildExternalFile(t, &pdf.WriterOptions{UserPassword: "secret"}, func(w *pdf.Writer) {
		ref = w.Alloc()
		putJunkStream(t, w, ref, pdf.Dict{"F": pdf.String("x.bin")})
	})
	r := openExternalReader(t, data, &pdf.ReaderOptions{
		Password:      "secret",
		ExternalFiles: pdf.FSExternalFiles(fsys),
	})
	got, err := decodeRef(t, r, ref)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("got %q, want %q", got, plain)
	}
}

// unusableSpecs are /F entries which do not lead to the stream data.
var unusableSpecs = map[string]pdf.Object{
	"not a file specification": pdf.Integer(1),
	"empty dict":               pdf.Dict{},
	"empty string":             pdf.String(""),
	"empty name":               pdf.Dict{"F": pdf.String("")},
	"name not a string":        pdf.Dict{"F": pdf.Integer(7)},
	"only other entries":       pdf.Dict{"Type": pdf.Name("Filespec"), "Desc": pdf.String("x")},
	"legacy name only":         pdf.Dict{"Unix": pdf.String("x.bin")},
	"unknown file system":      pdf.Dict{"FS": pdf.Name("Other"), "F": pdf.String("x.bin")},
}

func TestExternalStreamUnavailable(t *testing.T) {
	fsys := fstest.MapFS{
		"x.bin":     {Data: []byte("data")},
		"dir/y.bin": {Data: []byte("data")},
	}
	tests := []struct {
		name string
		dict pdf.Dict
		ext  pdf.ExternalFiles
	}{
		{"no loader", pdf.Dict{"F": pdf.String("x.bin")}, nil},
		{"missing file", pdf.Dict{"F": pdf.String("y.bin")}, pdf.FSExternalFiles(fsys)},
		{"url", pdf.Dict{"F": pdf.Dict{
			"FS": pdf.Name("URL"),
			"F":  pdf.String("x.bin"),
		}}, pdf.FSExternalFiles(fsys)},
		{"absolute", pdf.Dict{"F": pdf.String("/x.bin")}, pdf.FSExternalFiles(fsys)},
		{"directory", pdf.Dict{"F": pdf.String("dir")}, pdf.FSExternalFiles(fsys)},
	}
	for name, spec := range unusableSpecs {
		tests = append(tests, struct {
			name string
			dict pdf.Dict
			ext  pdf.ExternalFiles
		}{name, pdf.Dict{"F": spec}, pdf.FSExternalFiles(fsys)})
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var ref pdf.Reference
			data := buildExternalFile(t, nil, func(w *pdf.Writer) {
				ref = w.Alloc()
				putJunkStream(t, w, ref, test.dict)
			})
			r := openExternalReader(t, data, &pdf.ReaderOptions{ExternalFiles: test.ext})
			_, err := decodeRef(t, r, ref)
			if !errors.Is(err, pdf.ErrExternalUnavailable) {
				t.Errorf("got %v, want ErrExternalUnavailable", err)
			}
			// the file refers to data which it does not provide
			if !pdf.IsMalformed(err) {
				t.Errorf("error %v is not a malformed-file error", err)
			}
		})
	}
}

// countingFiles counts the requests it receives and serves no files.
type countingFiles struct {
	requests int
}

func (c *countingFiles) OpenExternal(ref *pdf.ExternalRef) (fs.File, error) {
	c.requests++
	return nil, fs.ErrNotExist
}

// TestExternalStreamBadFilterNoRequest checks that a stream whose /FFilter
// entry is malformed does not cause a request for the external file.
func TestExternalStreamBadFilterNoRequest(t *testing.T) {
	var ref pdf.Reference
	data := buildExternalFile(t, nil, func(w *pdf.Writer) {
		ref = w.Alloc()
		putJunkStream(t, w, ref, pdf.Dict{
			"F":       pdf.String("x.bin"),
			"FFilter": pdf.Integer(1),
		})
	})
	loader := &countingFiles{}
	r := openExternalReader(t, data, &pdf.ReaderOptions{ExternalFiles: loader})
	if _, err := decodeRef(t, r, ref); err == nil {
		t.Error("expected an error")
	}
	if loader.requests != 0 {
		t.Errorf("got %d requests for the external file, want 0", loader.requests)
	}
}

// TestExternalStreamNullF checks that an /F entry which is a reference to an
// undefined or malformed object reads as null, so that the in-file data is
// the stream data, and that this is kept when the stream is copied.
func TestExternalStreamNullF(t *testing.T) {
	tests := map[string]func(w *pdf.Writer) pdf.Object{
		// the reference leads to no object
		"undefined object": func(w *pdf.Writer) pdf.Object {
			return w.Alloc()
		},
		// the reference leads to a reference to itself
		"reference cycle": func(w *pdf.Writer) pdf.Object {
			loop := w.Alloc()
			if err := w.Put(loop, loop); err != nil {
				t.Fatal(err)
			}
			return loop
		},
	}
	for name, makeF := range tests {
		t.Run(name, func(t *testing.T) {
			var ref pdf.Reference
			data := buildExternalFile(t, nil, func(w *pdf.Writer) {
				ref = w.Alloc()
				dict := pdf.Dict{"F": makeF(w)}
				if err := w.Put(ref, pdf.NewStream(dict, []byte("in-file data"))); err != nil {
					t.Fatal(err)
				}
			})
			r := openExternalReader(t, data, nil)

			got, err := decodeRef(t, r, ref)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != "in-file data" {
				t.Errorf("got %q, want in-file data", got)
			}

			w, mem := memfile.NewPDFWriter(t, pdf.V1_7, nil)
			newRef, err := pdf.NewCopier(w, r).CopyReference(ref)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			got2, err := decodeRef(t, openExternalReader(t, mem.Data, nil), newRef)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, got2) {
				t.Errorf("copy: got %q, want %q", got2, got)
			}
		})
	}
}

// TestExternalStreamUnusableCopy checks that a stream whose /F entry is not
// usable can be read, and that a read-write-read cycle is stable.
func TestExternalStreamUnusableCopy(t *testing.T) {
	for name, spec := range unusableSpecs {
		t.Run(name, func(t *testing.T) {
			var ref pdf.Reference
			data := buildExternalFile(t, nil, func(w *pdf.Writer) {
				ref = w.Alloc()
				putJunkStream(t, w, ref, pdf.Dict{
					"F":       spec,
					"FFilter": pdf.Name("ASCIIHexDecode"),
				})
			})
			src := openExternalReader(t, data, nil)

			w, mem := memfile.NewPDFWriter(t, pdf.V1_7, nil)
			newRef, err := pdf.NewCopier(w, src).CopyReference(ref)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			dst := openExternalReader(t, mem.Data, nil)

			read := func(r pdf.Getter, ref pdf.Reference) (pdf.Dict, []pdf.Name) {
				obj, err := pdf.Resolve(r, ref)
				if err != nil {
					t.Fatal(err)
				}
				dict := obj.(*pdf.Stream).Dict
				filters, err := pdf.GetFilters(r, nil, dict)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := decodeRef(t, r, ref); !errors.Is(err, pdf.ErrExternalUnavailable) {
					t.Errorf("got %v, want ErrExternalUnavailable", err)
				}
				return dict, filterNames(t, filters)
			}
			dict1, filters1 := read(src, ref)
			dict2, filters2 := read(dst, newRef)
			if diff := cmp.Diff(dict1, dict2); diff != "" {
				t.Errorf("round trip failed (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(filters1, filters2); diff != "" {
				t.Errorf("filters changed (-want +got):\n%s", diff)
			}
		})
	}
}

func TestExternalStreamEmbedded(t *testing.T) {
	plain := []byte("embedded data")

	var ref pdf.Reference
	data := buildExternalFile(t, nil, func(w *pdf.Writer) {
		ref = w.Alloc()
		embRef := w.Alloc()
		wc, err := w.OpenStream(embRef, pdf.Dict{"Filter": pdf.Name("FlateDecode")})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wc.Write(deflate(t, plain)); err != nil {
			t.Fatal(err)
		}
		if err := wc.Close(); err != nil {
			t.Fatal(err)
		}
		putJunkStream(t, w, ref, pdf.Dict{"F": pdf.Dict{
			"F":  pdf.String("name.bin"),
			"EF": pdf.Dict{"F": embRef},
		}})
	})
	// the embedded file is used even where the external file exists
	fsys := fstest.MapFS{"name.bin": {Data: []byte("external data")}}
	r := openExternalReader(t, data, &pdf.ReaderOptions{ExternalFiles: pdf.FSExternalFiles(fsys)})
	got, err := decodeRef(t, r, ref)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("got %q, want %q", got, plain)
	}
}

func TestExternalStreamEmbeddedCycle(t *testing.T) {
	var ref pdf.Reference
	data := buildExternalFile(t, nil, func(w *pdf.Writer) {
		ref = w.Alloc()
		putJunkStream(t, w, ref, pdf.Dict{"F": pdf.Dict{
			"F":  pdf.String("name.bin"),
			"EF": pdf.Dict{"F": ref},
		}})
	})
	r := openExternalReader(t, data, nil)
	_, err := decodeRef(t, r, ref)
	if !errors.Is(err, pdf.ErrExternalUnavailable) || !errors.Is(err, pdf.ErrCycle) {
		t.Errorf("got %v, want an unavailable-data error for a cycle", err)
	}
}

// TestExternalStreamCopy checks that copying a stream keeps the /F entry
// and the data in the file.
func TestExternalStreamCopy(t *testing.T) {
	plain := []byte("external data")
	fsys := fstest.MapFS{"x.bin": {Data: plain}}

	var ref pdf.Reference
	data := buildExternalFile(t, nil, func(w *pdf.Writer) {
		ref = w.Alloc()
		putJunkStream(t, w, ref, pdf.Dict{"F": pdf.String("x.bin")})
	})
	opt := &pdf.ReaderOptions{ExternalFiles: pdf.FSExternalFiles(fsys)}
	src := openExternalReader(t, data, opt)

	w, mem := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	newRef, err := pdf.NewCopier(w, src).CopyReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	dst := openExternalReader(t, mem.Data, opt)
	obj, err := pdf.Resolve(dst, newRef)
	if err != nil {
		t.Fatal(err)
	}
	stm := obj.(*pdf.Stream)
	if f, _ := stm.Dict["F"].(pdf.String); string(f) != "x.bin" {
		t.Errorf("F entry lost: %v", stm.Dict["F"])
	}
	raw, err := pdf.RawStreamReader(dst, stm)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(raw)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != junkData {
		t.Errorf("in-file data changed: %q", got)
	}
	// the copy reads the external data, too
	dec, err := decodeRef(t, dst, newRef)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dec, plain) {
		t.Errorf("got %q, want %q", dec, plain)
	}
}

// TestCopierInlineExternal checks that, with [pdf.WriterOptions.InlineExternal],
// the copy of a stream holds the data which the /F entry of the source
// leads to, in encoded form, and can be read without access to external
// files.  Where the data cannot be read at the time of copying, the copy
// keeps its /F entry, so that a reader with access to the file can use it.
func TestCopierInlineExternal(t *testing.T) {
	plain := []byte("external data, external data, external data")
	copyFS := fstest.MapFS{
		"plain.bin": {Data: plain},
		"flate.bin": {Data: deflate(t, plain)},
	}
	readFS := maps.Clone(copyFS)
	readFS["later.bin"] = &fstest.MapFile{Data: deflate(t, plain)}

	tests := []struct {
		name  string
		build func(w *pdf.Writer) pdf.Dict // the stream dictionary

		// inlined tells whether the copy holds the data, and wantFilters
		// gives the filters of the inlined data
		inlined     bool
		wantFilters []pdf.Filter
	}{
		{
			name: "external",
			build: func(w *pdf.Writer) pdf.Dict {
				return pdf.Dict{"F": pdf.String("plain.bin")}
			},
			inlined: true,
		},
		{
			name: "external with filter",
			build: func(w *pdf.Writer) pdf.Dict {
				return pdf.Dict{
					"F":       pdf.String("flate.bin"),
					"FFilter": pdf.Name("FlateDecode"),
				}
			},
			inlined:     true,
			wantFilters: []pdf.Filter{pdf.FilterFlate{Predictor: pdf.FlatePredictorNone}},
		},
		{
			name: "external with crypt filter",
			build: func(w *pdf.Writer) pdf.Dict {
				return pdf.Dict{
					"F":       pdf.String("flate.bin"),
					"FFilter": pdf.Array{pdf.Name("Crypt"), pdf.Name("FlateDecode")},
				}
			},
			inlined:     true,
			wantFilters: []pdf.Filter{pdf.FilterFlate{Predictor: pdf.FlatePredictorNone}},
		},
		{
			name: "embedded",
			build: func(w *pdf.Writer) pdf.Dict {
				emb := w.Alloc()
				body, err := w.OpenEmbeddedFileStream(emb, nil, pdf.FilterFlate{})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := body.Write(plain); err != nil {
					t.Fatal(err)
				}
				if err := body.Close(); err != nil {
					t.Fatal(err)
				}
				return pdf.Dict{"F": pdf.Dict{
					"F":  pdf.String("name.bin"),
					"EF": pdf.Dict{"F": emb},
				}}
			},
			inlined:     true,
			wantFilters: []pdf.Filter{pdf.FilterFlate{Predictor: pdf.FlatePredictorNone}},
		},
		{
			name: "unavailable",
			build: func(w *pdf.Writer) pdf.Dict {
				return pdf.Dict{
					"F":       pdf.String("later.bin"),
					"FFilter": pdf.Name("FlateDecode"),
				}
			},
			inlined: false,
		},
	}
	for _, test := range tests {
		for _, encrypted := range []bool{false, true} {
			name := test.name
			var srcOpt *pdf.WriterOptions
			if encrypted {
				name += " encrypted"
				srcOpt = &pdf.WriterOptions{UserPassword: "secret"}
			}
			t.Run(name, func(t *testing.T) {
				var ref pdf.Reference
				data := buildExternalFile(t, srcOpt, func(w *pdf.Writer) {
					dict := test.build(w)
					dict["Marker"] = pdf.Integer(7)
					ref = w.Alloc()
					putJunkStream(t, w, ref, dict)
				})
				src := openExternalReader(t, data, &pdf.ReaderOptions{
					Password:      "secret",
					ExternalFiles: pdf.FSExternalFiles(copyFS),
				})

				opt := &pdf.WriterOptions{InlineExternal: true}
				w, mem := memfile.NewPDFWriter(t, pdf.V1_7, opt)
				newRef, err := pdf.NewCopier(w, src).CopyReference(ref)
				if err != nil {
					t.Fatal(err)
				}
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}

				// external files are available for reading only where the
				// data was not inlined
				var readOpt *pdf.ReaderOptions
				if !test.inlined {
					readOpt = &pdf.ReaderOptions{ExternalFiles: pdf.FSExternalFiles(readFS)}
				}
				dst := openExternalReader(t, mem.Data, readOpt)
				obj, err := pdf.Resolve(dst, newRef)
				if err != nil {
					t.Fatal(err)
				}
				stm := obj.(*pdf.Stream)
				if stm.Dict["Marker"] != pdf.Integer(7) {
					t.Errorf("other entries lost: %v", stm.Dict)
				}
				if test.inlined {
					for _, key := range []pdf.Name{"F", "FFilter", "FDecodeParms"} {
						if stm.Dict[key] != nil {
							t.Errorf("copy has /%s entry", key)
						}
					}
					filters, err := pdf.GetFilters(dst, nil, stm.Dict)
					if err != nil {
						t.Fatal(err)
					}
					if diff := cmp.Diff(test.wantFilters, filters, cmpopts.EquateEmpty()); diff != "" {
						t.Errorf("wrong filters (-want +got):\n%s", diff)
					}
				} else if stm.Dict["F"] == nil {
					t.Error("copy has no /F entry")
				}
				got, err := decodeRef(t, dst, newRef)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, plain) {
					t.Errorf("got %q, want %q", got, plain)
				}
			})
		}
	}
}

// TestCopierInlineExternalSound checks that, with
// [pdf.WriterOptions.InlineExternal], a stream which looks like a sound object
// keeps its /F entry, and other streams with an /F entry are inlined.
func TestCopierInlineExternalSound(t *testing.T) {
	plain := []byte("external data")
	fsys := fstest.MapFS{"plain.bin": {Data: plain}}

	tests := []struct {
		name    string
		dict    pdf.Dict
		inlined bool
	}{
		{"sound", pdf.Dict{"R": pdf.Integer(8000)}, false},
		{"sound with type", pdf.Dict{"R": pdf.Integer(8000), "Type": pdf.Name("Sound")}, false},
		{"other type", pdf.Dict{"R": pdf.Integer(8000), "Type": pdf.Name("XObject")}, true},
		{"no rate", pdf.Dict{}, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dict := maps.Clone(test.dict)
			dict["F"] = pdf.String("plain.bin")
			var ref pdf.Reference
			data := buildExternalFile(t, nil, func(w *pdf.Writer) {
				ref = w.Alloc()
				putJunkStream(t, w, ref, dict)
			})
			src := openExternalReader(t, data, &pdf.ReaderOptions{
				ExternalFiles: pdf.FSExternalFiles(fsys),
			})

			w, mem := memfile.NewPDFWriter(t, pdf.V1_7, &pdf.WriterOptions{InlineExternal: true})
			newRef, err := pdf.NewCopier(w, src).CopyReference(ref)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}

			dst := openExternalReader(t, mem.Data, &pdf.ReaderOptions{
				ExternalFiles: pdf.FSExternalFiles(fsys),
			})
			obj, err := pdf.Resolve(dst, newRef)
			if err != nil {
				t.Fatal(err)
			}
			if has := obj.(*pdf.Stream).Dict["F"] != nil; has == test.inlined {
				t.Errorf("/F entry present: %t, want %t", has, !test.inlined)
			}
			got, err := decodeRef(t, dst, newRef)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, plain) {
				t.Errorf("got %q, want %q", got, plain)
			}
		})
	}
}

// growingFiles serves files whose Stat method reports only the first
// size bytes of data, as for a file which grows after it was opened.
type growingFiles struct {
	data []byte
	size int
}

func (g *growingFiles) OpenExternal(ref *pdf.ExternalRef) (fs.File, error) {
	fsys := fstest.MapFS{"x.bin": {Data: g.data}}
	f, err := fsys.Open("x.bin")
	if err != nil {
		return nil, err
	}
	return &growingFile{File: f, size: int64(g.size)}, nil
}

type growingFile struct {
	fs.File
	size int64
}

func (f *growingFile) Stat() (fs.FileInfo, error) {
	info, err := f.File.Stat()
	if err != nil {
		return nil, err
	}
	return &sizedInfo{FileInfo: info, size: f.size}, nil
}

type sizedInfo struct {
	fs.FileInfo
	size int64
}

func (i *sizedInfo) Size() int64 { return i.size }

// TestExternalStreamSize checks that only the bytes which the external file
// had when it was opened are read.
func TestExternalStreamSize(t *testing.T) {
	data := []byte("external data, then more")
	const size = 13

	var ref pdf.Reference
	pdfData := buildExternalFile(t, nil, func(w *pdf.Writer) {
		ref = w.Alloc()
		putJunkStream(t, w, ref, pdf.Dict{"F": pdf.String("x.bin")})
	})
	r := openExternalReader(t, pdfData, &pdf.ReaderOptions{
		ExternalFiles: &growingFiles{data: data, size: size},
	})
	got, err := decodeRef(t, r, ref)
	if err != nil {
		t.Fatal(err)
	}
	if want := data[:size]; !bytes.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestFSExternalFiles(t *testing.T) {
	fsys := fstest.MapFS{
		"a.txt":     {Data: []byte("a")},
		"dir/b.txt": {Data: []byte("b")},
		"pipe":      {Mode: fs.ModeNamedPipe},
	}
	ext := pdf.FSExternalFiles(fsys)

	ok := []string{"a.txt", "dir/b.txt", "./a.txt", "dir//b.txt", "./dir/./b.txt"}
	for _, name := range ok {
		f, err := ext.OpenExternal(&pdf.ExternalRef{Name: name, Use: pdf.ExternalStreamData})
		if err != nil {
			t.Errorf("%q: %v", name, err)
			continue
		}
		f.Close()
	}

	refused := []*pdf.ExternalRef{
		{Name: "/a.txt"},
		{Name: "../a.txt"},
		{Name: "dir/../a.txt"},
		{Name: `dir\b.txt`},
		{Name: `dir\/b.txt`},
		{Name: "a.txt", IsURL: true},
		{Name: ""},
	}
	for _, ref := range refused {
		_, err := ext.OpenExternal(ref)
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("%+v: got %v, want ErrPermission", ref, err)
		}
	}

	for _, name := range []string{".", "dir", "pipe"} {
		_, err := ext.OpenExternal(&pdf.ExternalRef{Name: name})
		if !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%q: got %v, want ErrInvalid", name, err)
		}
	}

	_, err := ext.OpenExternal(&pdf.ExternalRef{Name: "missing.txt"})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("got %v, want ErrNotExist", err)
	}
}

// filterNames returns the names of the filters in a filter chain.
func filterNames(t *testing.T, filters []pdf.Filter) []pdf.Name {
	t.Helper()
	var names []pdf.Name
	for _, f := range filters {
		name, _, err := f.Info(pdf.V2_0)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	return names
}

// TestGetFiltersExternal checks that GetFilters returns the filters of the
// data which DecodeStream reads.
func TestGetFiltersExternal(t *testing.T) {
	w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	embRef := w.Alloc()
	putJunkStream(t, w, embRef, pdf.Dict{"Filter": pdf.Name("LZWDecode")})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		dict pdf.Dict
		want []pdf.Name
	}{
		{"in-file", pdf.Dict{
			"Filter": pdf.Name("ASCIIHexDecode"),
		}, []pdf.Name{"ASCIIHexDecode"}},
		{"external", pdf.Dict{
			"F":       pdf.String("x.bin"),
			"Filter":  pdf.Name("ASCIIHexDecode"),
			"FFilter": pdf.Name("FlateDecode"),
		}, []pdf.Name{"FlateDecode"}},
		{"external without filter", pdf.Dict{
			"F":      pdf.String("x.bin"),
			"Filter": pdf.Name("ASCIIHexDecode"),
		}, nil},
		{"embedded", pdf.Dict{
			"F": pdf.Dict{
				"F":  pdf.String("x.bin"),
				"EF": pdf.Dict{"F": embRef},
			},
			"Filter":  pdf.Name("ASCIIHexDecode"),
			"FFilter": pdf.Name("FlateDecode"),
		}, []pdf.Name{"LZWDecode"}},
		{"not a file specification", pdf.Dict{
			"F":       pdf.Integer(1),
			"Filter":  pdf.Name("ASCIIHexDecode"),
			"FFilter": pdf.Name("FlateDecode"),
		}, []pdf.Name{"FlateDecode"}},
		{"no file name", pdf.Dict{
			"F":       pdf.Dict{},
			"Filter":  pdf.Name("ASCIIHexDecode"),
			"FFilter": pdf.Name("FlateDecode"),
		}, []pdf.Name{"FlateDecode"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			filters, err := pdf.GetFilters(w, nil, test.dict)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(test.want, filterNames(t, filters)); diff != "" {
				t.Errorf("wrong filters (-want +got):\n%s", diff)
			}
		})
	}
}

// TestFilterInObjStm checks that a /Filter entry may refer to an object
// which is stored in an object stream.
func TestFilterInObjStm(t *testing.T) {
	plain := []byte("stream data")

	var filterRef pdf.Reference
	data := buildExternalFile(t, nil, func(w *pdf.Writer) {
		filterRef = w.Alloc()
		err := w.WriteCompressed([]pdf.Reference{filterRef},
			pdf.Array{pdf.Name("FlateDecode")})
		if err != nil {
			t.Fatal(err)
		}
	})
	r := openExternalReader(t, data, nil)

	// The writer inlines the filters of the streams it writes, so the
	// stream is built here instead of being read from the file.
	stm := pdf.NewStream(pdf.Dict{"Filter": filterRef}, deflate(t, plain))
	got, err := pdf.ReadAll(r, nil, stm, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("got %q, want %q", got, plain)
	}
}

// TestDecodeStreamPartial checks that DecodeStreamPartial stops after the
// given number of filters, for data in the PDF file, in an external file and
// in an embedded file stream.
func TestDecodeStreamPartial(t *testing.T) {
	plain := []byte("stream data")
	flate := deflate(t, plain)
	hex := fmt.Appendf(nil, "%x>", flate)
	chain := pdf.Array{pdf.Name("ASCIIHexDecode"), pdf.Name("FlateDecode")}
	fsys := fstest.MapFS{"x.bin": {Data: hex}}

	var inFile, external, embedded pdf.Reference
	data := buildExternalFile(t, nil, func(w *pdf.Writer) {
		put := func(dict pdf.Dict, body []byte) pdf.Reference {
			ref := w.Alloc()
			if err := w.Put(ref, pdf.NewStream(dict, body)); err != nil {
				t.Fatal(err)
			}
			return ref
		}
		inFile = put(pdf.Dict{"Filter": chain}, hex)
		external = put(pdf.Dict{"F": pdf.String("x.bin"), "FFilter": chain}, nil)
		embedded = put(pdf.Dict{"F": pdf.Dict{
			"F":  pdf.String("missing.bin"),
			"EF": pdf.Dict{"F": inFile},
		}}, nil)
	})
	r := openExternalReader(t, data, &pdf.ReaderOptions{
		ExternalFiles: pdf.FSExternalFiles(fsys),
	})

	stages := [][]byte{hex, flate, plain}
	for name, ref := range map[string]pdf.Reference{
		"in-file":  inFile,
		"external": external,
		"embedded": embedded,
	} {
		t.Run(name, func(t *testing.T) {
			obj, err := pdf.Resolve(r, ref)
			if err != nil {
				t.Fatal(err)
			}
			stm := obj.(*pdf.Stream)
			for n, want := range stages {
				rc, err := pdf.DecodeStreamPartial(r, nil, stm, n)
				if err != nil {
					t.Fatalf("n=%d: %v", n, err)
				}
				got, err := io.ReadAll(rc)
				rc.Close()
				if err != nil {
					t.Fatalf("n=%d: %v", n, err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("n=%d: got %q, want %q", n, got, want)
				}
			}
		})
	}
}

// TestExternalStreamEmbeddedLegacyKey checks that an embedded file stream
// is found under one of the legacy keys of the /EF dictionary.
func TestExternalStreamEmbeddedLegacyKey(t *testing.T) {
	plain := []byte("embedded data")

	var ref pdf.Reference
	data := buildExternalFile(t, nil, func(w *pdf.Writer) {
		ref = w.Alloc()
		embRef := w.Alloc()
		wc, err := w.OpenStream(embRef, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wc.Write(plain); err != nil {
			t.Fatal(err)
		}
		if err := wc.Close(); err != nil {
			t.Fatal(err)
		}
		putJunkStream(t, w, ref, pdf.Dict{"F": pdf.Dict{
			"F":  pdf.String("name.bin"),
			"EF": pdf.Dict{"Unix": embRef},
		}})
	})
	r := openExternalReader(t, data, nil)
	got, err := decodeRef(t, r, ref)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("got %q, want %q", got, plain)
	}
}

// putExternal writes an external stream object with PutExternalStream.
func putExternal(w *pdf.Writer, ref pdf.Reference, dict pdf.Dict, spec pdf.FileSpec, filters ...pdf.Filter) error {
	rm := pdf.NewResourceManager(w)
	_, err := rm.EmbedFunc(func(e *pdf.EmbedHelper, ref pdf.Reference) (pdf.Native, error) {
		return ref, pdf.PutExternalStream(e, ref, dict, spec, filters...)
	}, ref)
	if err != nil {
		return err
	}
	return rm.Close()
}

// TestPutExternalStream checks that a stream written with PutExternalStream
// reads the data of an external file which was encoded with the same filters.
func TestPutExternalStream(t *testing.T) {
	plain := []byte("external stream data, external stream data")
	tests := []struct {
		name    string
		filters []pdf.Filter
	}{
		{"no filter", nil},
		{"filter with parameters", []pdf.Filter{
			pdf.FilterFlate{Predictor: pdf.FlatePredictorPNGUp, Columns: 7},
		}},
		{"two filters", []pdf.Filter{pdf.FilterASCIIHex{}, pdf.FilterFlate{}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var encoded bytes.Buffer
			fw, err := pdf.NewFilterWriter(&encoded, pdf.V1_7, test.filters...)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fw.Write(plain); err != nil {
				t.Fatal(err)
			}
			if err := fw.Close(); err != nil {
				t.Fatal(err)
			}
			fsys := fstest.MapFS{"data.bin": {Data: encoded.Bytes()}}

			var ref pdf.Reference
			data := buildExternalFile(t, nil, func(w *pdf.Writer) {
				ref = w.Alloc()
				spec := &file.Specification{FileName: "data.bin"}
				dict := pdf.Dict{"Type": pdf.Name("Test")}
				if err := putExternal(w, ref, dict, spec, test.filters...); err != nil {
					t.Fatal(err)
				}
			})
			r := openExternalReader(t, data, &pdf.ReaderOptions{
				ExternalFiles: pdf.FSExternalFiles(fsys),
			})
			got, err := decodeRef(t, r, ref)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, plain) {
				t.Errorf("got %q, want %q", got, plain)
			}

			obj, err := pdf.Resolve(r, ref)
			if err != nil {
				t.Fatal(err)
			}
			if tp := obj.(*pdf.Stream).Dict["Type"]; tp != pdf.Name("Test") {
				t.Errorf("Type entry is %v, want /Test", tp)
			}
		})
	}
}

// TestWriterExternalFiles checks that a stream which is read back from a
// file being written gets its external data from the loader given in the
// writer options.
func TestWriterExternalFiles(t *testing.T) {
	plain := []byte("external data")
	fsys := fstest.MapFS{"data.bin": {Data: plain}}

	opt := &pdf.WriterOptions{ExternalFiles: pdf.FSExternalFiles(fsys)}
	w, _ := memfile.NewPDFWriter(t, pdf.V1_7, opt)
	ref := w.Alloc()
	spec := &file.Specification{FileName: "data.bin"}
	if err := putExternal(w, ref, nil, spec); err != nil {
		t.Fatal(err)
	}

	got, err := decodeRef(t, w, ref)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("got %q, want %q", got, plain)
	}
}

// TestUpdateExternalFiles checks that an incremental update reads external
// data through the loader given in the update options, both for streams of
// the original and for streams written by the update.
func TestUpdateExternalFiles(t *testing.T) {
	plain := []byte("external data")
	fsys := fstest.MapFS{"data.bin": {Data: plain}}

	var oldRef pdf.Reference
	data := buildExternalFile(t, nil, func(w *pdf.Writer) {
		oldRef = w.Alloc()
		putJunkStream(t, w, oldRef, pdf.Dict{"F": pdf.String("data.bin")})
	})

	dst := memfile.New()
	opt := &pdf.UpdateOptions{ExternalFiles: pdf.FSExternalFiles(fsys)}
	w, err := pdf.NewUpdaterTo(bytes.NewReader(data), int64(len(data)), dst, opt)
	if err != nil {
		t.Fatal(err)
	}
	newRef := w.Alloc()
	spec := &file.Specification{FileName: "data.bin"}
	if err := putExternal(w, newRef, nil, spec); err != nil {
		t.Fatal(err)
	}

	for _, ref := range []pdf.Reference{oldRef, newRef} {
		got, err := decodeRef(t, w, ref)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, plain) {
			t.Errorf("%s: got %q, want %q", ref, got, plain)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateInlineExternal checks that [pdf.UpdateOptions.InlineExternal]
// makes a copy into an incremental update hold the data of an external
// file.
func TestUpdateInlineExternal(t *testing.T) {
	plain := []byte("external data")
	fsys := fstest.MapFS{"data.bin": {Data: plain}}

	var srcRef pdf.Reference
	srcData := buildExternalFile(t, nil, func(w *pdf.Writer) {
		srcRef = w.Alloc()
		putJunkStream(t, w, srcRef, pdf.Dict{"F": pdf.String("data.bin")})
	})
	src := openExternalReader(t, srcData, &pdf.ReaderOptions{
		ExternalFiles: pdf.FSExternalFiles(fsys),
	})

	orig := buildExternalFile(t, nil, func(w *pdf.Writer) {})
	dst := memfile.New()
	opt := &pdf.UpdateOptions{InlineExternal: true}
	w, err := pdf.NewUpdaterTo(bytes.NewReader(orig), int64(len(orig)), dst, opt)
	if err != nil {
		t.Fatal(err)
	}
	newRef, err := pdf.NewCopier(w, src).CopyReference(srcRef)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	r := openExternalReader(t, dst.Data, nil)
	obj, err := pdf.Resolve(r, newRef)
	if err != nil {
		t.Fatal(err)
	}
	stm, ok := obj.(*pdf.Stream)
	if !ok {
		t.Fatalf("got %T, want stream", obj)
	}
	if stm.Dict["F"] != nil {
		t.Error("copy has /F entry")
	}
	got, err := decodeRef(t, r, newRef)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("got %q, want %q", got, plain)
	}
}

// TestPutExternalStreamEmbedded checks that a file specification with an
// embedded file supplies the stream data.
func TestPutExternalStreamEmbedded(t *testing.T) {
	plain := []byte("embedded data")

	var ref pdf.Reference
	data := buildExternalFile(t, nil, func(w *pdf.Writer) {
		ref = w.Alloc()
		spec := &file.Specification{
			FileName: "data.bin",
			EmbeddedFiles: map[string]*file.Stream{
				"F": {WriteData: func(w io.Writer) error {
					_, err := w.Write(plain)
					return err
				}},
			},
		}
		if err := putExternal(w, ref, nil, spec); err != nil {
			t.Fatal(err)
		}
	})
	r := openExternalReader(t, data, nil)
	got, err := decodeRef(t, r, ref)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("got %q, want %q", got, plain)
	}
}

func TestPutExternalStreamErrors(t *testing.T) {
	spec := &file.Specification{FileName: "data.bin"}

	type testCase struct {
		name    string
		version pdf.Version
		dict    pdf.Dict
		filters []pdf.Filter
	}
	tests := []testCase{
		{"crypt filter", pdf.V1_7, nil, []pdf.Filter{pdf.FilterCryptIdentity{}}},
		{"filter too new", pdf.V1_4, nil, []pdf.Filter{pdf.FilterJPX{}}},
		{"version too old", pdf.V1_1, nil, nil},
	}
	for _, key := range []pdf.Name{"Length", "Filter", "DecodeParms", "DP", "F", "FFilter", "FDecodeParms"} {
		tests = append(tests, testCase{"dict with " + string(key), pdf.V1_7, pdf.Dict{key: pdf.Integer(0)}, nil})
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			w, _ := memfile.NewPDFWriter(t, test.version, nil)
			if err := putExternal(w, w.Alloc(), test.dict, spec, test.filters...); err == nil {
				t.Error("expected an error")
			}
		})
	}
}

// TestOpenStreamExternalKeys checks that OpenStream leaves the entries for
// external stream data to PutExternalStream.
func TestOpenStreamExternalKeys(t *testing.T) {
	for _, key := range []pdf.Name{"F", "FFilter", "FDecodeParms"} {
		dict := pdf.Dict{key: pdf.String("x.bin")}

		w, _ := memfile.NewPDFWriter(t, pdf.V1_7, nil)
		if _, err := w.OpenStream(w.Alloc(), dict); err == nil {
			t.Errorf("OpenStream with %s: expected an error", key)
		}

		w, _ = memfile.NewPDFWriter(t, pdf.V1_7, nil)
		if _, err := w.OpenEmbeddedFileStream(w.Alloc(), dict); err == nil {
			t.Errorf("OpenEmbeddedFileStream with %s: expected an error", key)
		}
	}
}

// recordingFiles records the last request and serves files from fsys.
type recordingFiles struct {
	fsys fs.FS
	ref  *pdf.ExternalRef
}

func (r *recordingFiles) OpenExternal(ref *pdf.ExternalRef) (fs.File, error) {
	r.ref = ref
	return pdf.FSExternalFiles(r.fsys).OpenExternal(ref)
}

// TestExternalStreamRef checks the description of the external file which a
// stream passes to the loader.
func TestExternalStreamRef(t *testing.T) {
	fsys := fstest.MapFS{"x.bin": {Data: []byte("data")}}
	var ref pdf.Reference
	data := buildExternalFile(t, nil, func(w *pdf.Writer) {
		ref = w.Alloc()
		putJunkStream(t, w, ref, pdf.Dict{"F": pdf.Dict{
			"F":  pdf.String("x.bin"),
			"ID": pdf.Array{pdf.String("a"), pdf.String("b")},
			"V":  pdf.Boolean(true),
		}})
	})
	loader := &recordingFiles{fsys: fsys}
	r := openExternalReader(t, data, &pdf.ReaderOptions{ExternalFiles: loader})
	if _, err := decodeRef(t, r, ref); err != nil {
		t.Fatal(err)
	}

	want := &pdf.ExternalRef{
		Name:     "x.bin",
		ID:       []pdf.String{pdf.String("a"), pdf.String("b")},
		Volatile: true,
		Use:      pdf.ExternalStreamData,
	}
	if diff := cmp.Diff(want, loader.ref); diff != "" {
		t.Errorf("wrong request (-want +got):\n%s", diff)
	}
}

// failingFiles serves a file which yields data and then fails.
type failingFiles struct {
	data []byte
}

func (f *failingFiles) OpenExternal(ref *pdf.ExternalRef) (fs.File, error) {
	fsys := fstest.MapFS{"x.bin": {Data: f.data}}
	file, err := fsys.Open("x.bin")
	if err != nil {
		return nil, err
	}
	r := io.MultiReader(bytes.NewReader(f.data), iotest.ErrReader(errTestRead))
	// the reported size includes bytes which cannot be read
	return &failingFile{File: file, r: r, size: int64(len(f.data)) + 100}, nil
}

type failingFile struct {
	fs.File
	r    io.Reader
	size int64
}

func (f *failingFile) Read(p []byte) (int, error) {
	return f.r.Read(p)
}

func (f *failingFile) Stat() (fs.FileInfo, error) {
	info, err := f.File.Stat()
	if err != nil {
		return nil, err
	}
	return &sizedInfo{FileInfo: info, size: f.size}, nil
}

// TestExternalStreamReadError checks that a failure to read an external file
// reports the data as unavailable, with and without a filter.
func TestExternalStreamReadError(t *testing.T) {
	plain := []byte("external data")
	tests := []struct {
		name string
		dict pdf.Dict
		data []byte
	}{
		{"no filter", pdf.Dict{"F": pdf.String("x.bin")}, plain},
		{"flate", pdf.Dict{
			"F":       pdf.String("x.bin"),
			"FFilter": pdf.Name("FlateDecode"),
		}, deflate(t, plain)[:10]},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var ref pdf.Reference
			data := buildExternalFile(t, nil, func(w *pdf.Writer) {
				ref = w.Alloc()
				putJunkStream(t, w, ref, test.dict)
			})
			r := openExternalReader(t, data, &pdf.ReaderOptions{
				ExternalFiles: &failingFiles{data: test.data},
			})
			_, err := decodeRef(t, r, ref)
			if !errors.Is(err, pdf.ErrExternalUnavailable) || !errors.Is(err, errTestRead) {
				t.Errorf("got %v, want ErrExternalUnavailable wrapping the read error", err)
			}
			if !pdf.IsMalformed(err) {
				t.Errorf("error %v is not a malformed-file error", err)
			}
		})
	}
}

func TestOpenExternal(t *testing.T) {
	ref := &pdf.ExternalRef{Name: "x.bin", Use: pdf.ExternalMedia}

	t.Run("no loader", func(t *testing.T) {
		_, err := pdf.OpenExternal(nil, ref)
		if !errors.Is(err, pdf.ErrExternalUnavailable) || !pdf.IsMalformed(err) {
			t.Errorf("got %v, want ErrExternalUnavailable", err)
		}
	})

	t.Run("refused", func(t *testing.T) {
		_, err := pdf.OpenExternal(&countingFiles{}, ref)
		if !errors.Is(err, pdf.ErrExternalUnavailable) || !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("got %v, want ErrExternalUnavailable wrapping fs.ErrNotExist", err)
		}
		if !pdf.IsMalformed(err) {
			t.Errorf("error %v is not a malformed-file error", err)
		}
	})

	t.Run("size", func(t *testing.T) {
		data := []byte("external data, then more")
		const size = 13
		rc, err := pdf.OpenExternal(&growingFiles{data: data, size: size}, ref)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		if err := rc.Close(); err != nil {
			t.Fatal(err)
		}
		if want := data[:size]; !bytes.Equal(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("read error", func(t *testing.T) {
		rc, err := pdf.OpenExternal(&failingFiles{data: []byte("data")}, ref)
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		_, err = io.ReadAll(rc)
		if !errors.Is(err, pdf.ErrExternalUnavailable) || !errors.Is(err, errTestRead) {
			t.Errorf("got %v, want ErrExternalUnavailable wrapping the read error", err)
		}
		if !pdf.IsMalformed(err) {
			t.Errorf("error %v is not a malformed-file error", err)
		}
	})
}
