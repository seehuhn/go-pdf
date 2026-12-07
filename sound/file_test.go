// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package sound

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/file"
	"seehuhn.de/go/pdf/internal/debug/memfile"
)

var testSoundFile = []byte(".snd test sound file contents")

// buildFileSound writes a PDF file with an /F sound object, returns the file
// and the reference of the sound.
func buildFileSound(t *testing.T, build func(w *pdf.Writer) pdf.Dict) ([]byte, pdf.Native) {
	t.Helper()
	w, mem := memfile.NewPDFWriter(t, pdf.V1_7, nil)
	dict := build(w)
	dict["R"] = pdf.Integer(8000)
	ref := w.Alloc()
	if err := w.Put(ref, pdf.NewStream(dict, nil)); err != nil {
		t.Fatal(err)
	}
	w.GetMeta().Trailer["Quir:E"] = ref
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return mem.Data, ref
}

func readFileSound(t *testing.T, data []byte, opt *pdf.ReaderOptions) *Sound {
	t.Helper()
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)), opt)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Extract(pdf.CursorAt(pdf.NewExtractor(r), nil), r.GetMeta().Trailer["Quir:E"], false)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func readAllFile(t *testing.T, s *Sound) ([]byte, error) {
	t.Helper()
	rc, err := s.OpenFile()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// fileSourceInfo returns the file specification and filters of a sound read
// with an /F entry.
func fileSourceInfo(t *testing.T, src Source) (*file.Specification, []pdf.Filter) {
	t.Helper()
	fs, ok := src.(*fileSource)
	if !ok {
		t.Fatalf("got %T, want *fileSource", src)
	}
	return fs.spec, fs.filters
}

func hexEncode(b []byte) []byte {
	return []byte(fmt.Sprintf("%x>", b))
}

func externalSoundDict(w *pdf.Writer) pdf.Dict {
	return pdf.Dict{
		"F":       pdf.String("sound.snd.hex"),
		"FFilter": pdf.Name("ASCIIHexDecode"),
	}
}

// cryptSoundDict gives external data a Crypt filter, which external data
// cannot have.
func cryptSoundDict(w *pdf.Writer) pdf.Dict {
	return pdf.Dict{
		"F":       pdf.String("sound.snd.hex"),
		"FFilter": pdf.Array{pdf.Name("Crypt"), pdf.Name("ASCIIHexDecode")},
	}
}

func TestOpenFileExternal(t *testing.T) {
	data, _ := buildFileSound(t, externalSoundDict)
	fsys := fstest.MapFS{"sound.snd.hex": {Data: hexEncode(testSoundFile)}}

	s := readFileSound(t, data, &pdf.ReaderOptions{ExternalFiles: pdf.FSExternalFiles(fsys)})
	if !s.IsFile() {
		t.Error("IsFile is false")
	}
	got, err := readAllFile(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, testSoundFile) {
		t.Errorf("got %q, want %q", got, testSoundFile)
	}
	if _, err := s.Data.Reader(); err == nil {
		t.Error("Reader succeeded for a sound file")
	}
}

func TestOpenFileUnavailable(t *testing.T) {
	data, _ := buildFileSound(t, externalSoundDict)
	s := readFileSound(t, data, &pdf.ReaderOptions{
		ExternalFiles: pdf.FSExternalFiles(fstest.MapFS{}),
	})
	_, err := readAllFile(t, s)
	if !errors.Is(err, pdf.ErrExternalUnavailable) {
		t.Errorf("got %v, want ErrExternalUnavailable", err)
	}
}

func embeddedSoundDict(w *pdf.Writer) pdf.Dict {
	emb := w.Alloc()
	err := w.Put(emb, pdf.NewStream(pdf.Dict{"Type": pdf.Name("EmbeddedFile")}, testSoundFile))
	if err != nil {
		panic(err)
	}
	return pdf.Dict{"F": pdf.Dict{
		"Type": pdf.Name("Filespec"),
		"F":    pdf.String("sound.snd"),
		"EF":   pdf.Dict{"F": emb},
	}}
}

func TestOpenFileEmbedded(t *testing.T) {
	data, _ := buildFileSound(t, embeddedSoundDict)
	s := readFileSound(t, data, nil)
	got, err := readAllFile(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, testSoundFile) {
		t.Errorf("got %q, want %q", got, testSoundFile)
	}
}

// TestFileSoundRoundTrip checks that a sound with an /F entry keeps it when
// written, also into a file which inlines external data.
func TestFileSoundRoundTrip(t *testing.T) {
	tests := []struct {
		name  string
		build func(w *pdf.Writer) pdf.Dict
		fsys  fstest.MapFS
	}{
		{"external", externalSoundDict, fstest.MapFS{"sound.snd.hex": {Data: hexEncode(testSoundFile)}}},
		{"embedded", embeddedSoundDict, nil},
		{"crypt filter", cryptSoundDict, fstest.MapFS{"sound.snd.hex": {Data: hexEncode(testSoundFile)}}},
	}
	for _, test := range tests {
		for _, inline := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s inline=%t", test.name, inline), func(t *testing.T) {
				data, _ := buildFileSound(t, test.build)
				var ropt *pdf.ReaderOptions
				if test.fsys != nil {
					ropt = &pdf.ReaderOptions{ExternalFiles: pdf.FSExternalFiles(test.fsys)}
				}
				first := readFileSound(t, data, ropt)

				w, mem := memfile.NewPDFWriter(t, pdf.V1_7, &pdf.WriterOptions{InlineExternal: inline})
				rm := pdf.NewResourceManager(w)
				obj, err := rm.Embed(first)
				if err != nil {
					t.Fatal(err)
				}
				if err := rm.Close(); err != nil {
					t.Fatal(err)
				}
				w.GetMeta().Trailer["Quir:E"] = obj
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}

				second := readFileSound(t, mem.Data, ropt)
				if !second.IsFile() {
					t.Fatalf("second read: got %T, want a sound file", second.Data)
				}
				spec1, filters1 := fileSourceInfo(t, first.Data)
				spec2, filters2 := fileSourceInfo(t, second.Data)
				if diff := cmp.Diff(spec1, spec2); diff != "" {
					t.Errorf("file specification differs (-first +second):\n%s", diff)
				}
				if diff := cmp.Diff(filters1, filters2); diff != "" {
					t.Errorf("filters differ (-first +second):\n%s", diff)
				}
				got, err := readAllFile(t, second)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, testSoundFile) {
					t.Errorf("got %q, want %q", got, testSoundFile)
				}
			})
		}
	}
}

func TestIsFileInline(t *testing.T) {
	s := makeSound(8000, 1, 8, EncodingRaw, []byte{1, 2})
	if s.IsFile() {
		t.Error("IsFile is true for an inline sound")
	}
}

func TestOpenFileExternalFileSource(t *testing.T) {
	s := &Sound{
		SampleRate:    8000,
		Channels:      1,
		BitsPerSample: 8,
		Data:          &ExternalFileSource{File: &file.Specification{FileName: "a.au"}},
	}
	if !s.IsFile() {
		t.Error("IsFile is false")
	}
	if _, err := s.OpenFile(); err == nil {
		t.Error("OpenFile succeeded for an ExternalFileSource")
	}
}

// TestFileSoundUnusable checks that a sound with an /F entry which cannot be
// used is read as a sound file whose data is unavailable, that the stream
// body is not read in its place, and that the /F entry survives a round
// trip.
func TestFileSoundUnusable(t *testing.T) {
	tests := []struct {
		name string
		dict pdf.Dict

		// unavailable is set if OpenFile reports the data as unavailable,
		// rather than as malformed
		unavailable bool
	}{
		{"not a file specification", pdf.Dict{"F": pdf.Integer(1)}, true},
		{"malformed filter", pdf.Dict{
			"F":       pdf.String("sound.snd"),
			"FFilter": pdf.Integer(1),
		}, false},
	}
	fsys := fstest.MapFS{"sound.snd": {Data: testSoundFile}}
	ropt := &pdf.ReaderOptions{ExternalFiles: pdf.FSExternalFiles(fsys)}
	for _, test := range tests {
		for _, inline := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s inline=%t", test.name, inline), func(t *testing.T) {
				w, mem := memfile.NewPDFWriter(t, pdf.V1_7, nil)
				dict := maps.Clone(test.dict)
				dict["R"] = pdf.Integer(8000)
				ref := w.Alloc()
				if err := w.Put(ref, pdf.NewStream(dict, []byte("samples"))); err != nil {
					t.Fatal(err)
				}
				w.GetMeta().Trailer["Quir:E"] = ref
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}

				first := readFileSound(t, mem.Data, ropt)
				if !first.IsFile() {
					t.Fatalf("first read: got %T, want a sound file", first.Data)
				}
				checkUnusable(t, first, test.unavailable)

				w2, mem2 := memfile.NewPDFWriter(t, pdf.V1_7, &pdf.WriterOptions{InlineExternal: inline})
				rm := pdf.NewResourceManager(w2)
				obj, err := rm.Embed(first)
				if err != nil {
					t.Fatal(err)
				}
				if err := rm.Close(); err != nil {
					t.Fatal(err)
				}
				w2.GetMeta().Trailer["Quir:E"] = obj
				if err := w2.Close(); err != nil {
					t.Fatal(err)
				}

				second := readFileSound(t, mem2.Data, ropt)
				if !second.IsFile() {
					t.Fatalf("second read: got %T, want a sound file", second.Data)
				}
				checkUnusable(t, second, test.unavailable)
			})
		}
	}
}

// checkUnusable checks that the sound file of s cannot be opened, with an
// error wrapping [pdf.ErrExternalUnavailable] if unavailable is set.
func checkUnusable(t *testing.T, s *Sound, unavailable bool) {
	t.Helper()
	got, err := readAllFile(t, s)
	switch {
	case err == nil:
		t.Errorf("OpenFile succeeded with %q", got)
	case unavailable && !errors.Is(err, pdf.ErrExternalUnavailable):
		t.Errorf("got %v, want ErrExternalUnavailable", err)
	}
}
