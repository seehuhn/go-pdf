// Copyright 2023 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
)

// FileInfo contains global information about a PDF file.
type FileInfo struct {
	R             io.ReaderAt
	FileSize      int64
	PDFStart      int64
	PDFEnd        int64
	HeaderVersion Version
	Sections      []*FileSection

	// objIndex maps each indirect reference to its FileObject.  It is built
	// once by indexObjects so findObject runs in constant time; resolving an
	// indirect /Length for every object would otherwise be O(N²).
	objIndex map[Reference]*FileObject
}

// FileSection contains information about the part of the PDF file
// described by a single xref table.
type FileSection struct {
	// StartPos and EndPos bound the byte range covered by the section:
	// StartPos is the offset of its first recognised marker, EndPos the
	// offset just past its last one.
	StartPos      int64
	EndPos        int64
	XRefPos       int64
	TrailerPos    int64
	StartXRefPos  int64
	EOFPos        int64
	Objects       []*FileObject
	Catalog       *FileObject
	ObjectStreams []*FileObject
}

// FileObject contains information about an indirect object in a PDF file.
type FileObject struct {
	Reference
	ObjStart int64
	ObjEnd   int64
	Broken   bool
	Type     string
	Subtype  Name
}

// SequentialScan reads a PDF file sequentially, extracting information
// about the file structure and the location of indirect objects.
// This can be used to attempt to read damaged PDF files, in particular
// in cases where the cross-reference table is missing or corrupt.
func SequentialScan(r io.ReaderAt, size int64) (*FileInfo, error) {
	fi := &FileInfo{R: r, FileSize: size}
	err := fi.locateObjects()
	if err != nil {
		return nil, err
	}

	fi.indexObjects()

	err = fi.checkObjects()
	if err != nil {
		return nil, err
	}

	return fi, nil
}

// Read reads the object described by objInfo from the file.  The result is
// nil if objInfo is nil.
//
// External files are unavailable to the streams returned.  Use
// [FileInfo.MakeReader] to read streams whose data is stored in an external
// file.
func (fi *FileInfo) Read(objInfo *FileObject) (Object, error) {
	obj, _, err := fi.doRead(objInfo, fi.makeSafeGetInt(), false)
	return obj, err
}

func (fi *FileInfo) doRead(objInfo *FileObject, getInt getIntFn, scalarOnly bool) (Object, int64, error) {
	if objInfo == nil {
		return nil, 0, nil
	}

	sr := io.NewSectionReader(fi.R, objInfo.ObjStart, fi.FileSize-objInfo.ObjStart)
	s := newScanner(sr, getInt, nil)
	s.fileReader = fi.R
	s.filePos = objInfo.ObjStart
	s.scalarOnly = scalarOnly

	x, ref, err := s.ReadIndirectObject()
	if err != nil {
		return nil, 0, err
	}

	if ref != objInfo.Reference {
		return nil, 0, &MalformedFileError{
			Err: fmt.Errorf("object header mismatch: %s vs %s", ref, objInfo.Reference),
			Loc: []string{objInfo.Reference.String()},
		}
	}

	return x, s.CurrentPos(), nil
}

// MakeReader creates a new reader for the PDF file described by fi.
func (fi *FileInfo) MakeReader(opt *ReaderOptions) (*Reader, error) {
	if opt == nil {
		opt = &ReaderOptions{}
	}

	r := &Reader{
		r:           fi.R,
		size:        fi.FileSize,
		unencrypted: make(map[Reference]bool),
		ext:         opt.ExternalFiles,
	}

	r.headerOffset = fi.PDFStart
	r.meta.Version = fi.HeaderVersion

	r.xref = fi.makeXRef(opt.ExternalFiles)
	r.objstms = newObjstmCache()

	// Record the cross-reference streams the rebuilt table points to.
	// These are not encrypted (section 7.5.8.1).
	r.scannedXRefStreams = make(map[uint32]bool)
	for _, sect := range fi.Sections {
		for _, obj := range sect.Objects {
			if obj.Broken || obj.Type != "Stream" || obj.Subtype != "XRef" {
				continue
			}
			entry := r.xref[obj.Number()]
			if entry == nil || entry.InStream != 0 || entry.Pos != obj.ObjStart-fi.PDFStart {
				continue
			}
			r.unencrypted[obj.Reference] = true
			r.scannedXRefStreams[obj.Number()] = true
		}
	}

	raw, err := fi.getTrailer()
	if err != nil {
		return nil, err
	}
	trailer := documentTrailer(raw)

	if err := r.decodeTrailerCore(trailer, opt); err != nil {
		return nil, err
	}
	r.meta.Trailer = trailer

	return r, nil
}

func (fi *FileInfo) locateObjects() error {
	pos, version, err := ReadHeader(fi.R, fi.FileSize)
	if err != nil {
		return err
	}
	fi.PDFStart = pos
	fi.HeaderVersion = version

	sr := io.NewSectionReader(fi.R, pos, fi.FileSize-pos)
	s := newScanner(sr, nil, nil)
	s.filePos = pos

	section := &FileSection{}

	used := false
	inTrailer := false
	var sectionStart, lastEnd int64
	mark := func(pos int64, width int64) {
		if !used {
			sectionStart = pos
		}
		if pos+width > lastEnd {
			lastEnd = pos + width
		}
		used = true
	}
	finish := func() {
		if used {
			section.StartPos = sectionStart
			section.EndPos = lastEnd
			fi.Sections = append(fi.Sections, section)
		}
		inTrailer = false
		used = false
		section = &FileSection{}
		lastEnd = 0
	}

scanLoop:
	for {
		pos, m, err := s.Find(markerRegexp)
		if err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		pos += countLeadingSpaces(m[0])

		switch {
		case m[2] != "":
			// We found an indirect object.
			// m is of the form ["\n1 0 obj" "1 0 obj" "1" "0"]
			// object number 0 is the head of the free list
			n, err := strconv.ParseUint(m[2], 10, 32)
			if err != nil || n == 0 || n >= maxXRefSize {
				continue scanLoop
			}
			g, err := strconv.ParseUint(m[3], 10, 16)
			if err != nil {
				continue scanLoop
			}

			if inTrailer {
				finish()
			}
			obj := &FileObject{
				ObjStart:  pos,
				Reference: NewReference(uint32(n), uint16(g)),
			}
			section.Objects = append(section.Objects, obj)
			mark(pos, int64(len(m[0]))-countLeadingSpaces(m[0]))
		case m[1] == "xref":
			section.XRefPos = pos
			inTrailer = true
			mark(pos, int64(len(m[0]))-countLeadingSpaces(m[0]))
		case m[1] == "trailer":
			section.TrailerPos = pos
			inTrailer = true
			mark(pos, int64(len(m[0]))-countLeadingSpaces(m[0]))
		case m[1] == "startxref":
			section.StartXRefPos = pos
			inTrailer = true
			mark(pos, int64(len(m[0]))-countLeadingSpaces(m[0]))
		case m[1] == "%%EOF":
			section.EOFPos = pos
			mark(pos, int64(len(m[0]))-countLeadingSpaces(m[0]))
			finish()
		default:
			// The regexp alternation above guarantees m[1] is one of the
			// five handled keywords, so this branch cannot execute.
			panic("unreachable")
		}
	}
	finish()

	err = s.SkipWhiteSpace()
	if err != nil && err != io.EOF {
		return err
	}
	fi.PDFEnd = s.CurrentPos()

	if len(fi.Sections) == 0 {
		return &MalformedFileError{
			Err: errors.New("no PDF content found in file"),
		}
	}

	return nil
}

func (fi *FileInfo) checkObjects() error {
	for _, section := range fi.Sections {
		for _, objInfo := range section.Objects {
			// Resolve indirect /Length values so a stream whose length is an
			// indirect reference is classified as a stream (and kept) rather
			// than marked broken.  makeSafeGetInt bounds recursion and detects
			// cycles, so this stays safe on malformed input.
			x, endPos, err := fi.doRead(objInfo, fi.makeSafeGetInt(), false)
			if err != nil {
				if IsMalformed(err) {
					objInfo.Broken = true
					continue
				}
				return err
			}
			objInfo.ObjEnd = endPos

			switch o := x.(type) {
			case Array:
				objInfo.Type = "Array"
			case Boolean:
				objInfo.Type = "Bool"
			case Dict:
				objInfo.Type = "Dict"
				if t, ok := o["Type"].(Name); ok {
					objInfo.Subtype = t

					if t == "Catalog" {
						_, hasPages := o["Pages"]
						if section.Catalog == nil || hasPages {
							section.Catalog = objInfo
						}
					}
				}
			case Integer:
				objInfo.Type = "Integer"
			case Name:
				objInfo.Type = "Name"
			case Real:
				objInfo.Type = "Real"
			case Reference:
				objInfo.Type = "Reference"
			case *Stream:
				objInfo.Type = "Stream"
				if t, ok := o.Dict["Type"].(Name); ok {
					objInfo.Subtype = t

					if t == "ObjStm" {
						// The stream's own generation number need not be zero
						// in damaged or hand-edited files; makeXRef records
						// whatever generation the scan found.  References to
						// objects *contained* in the stream always have
						// generation 0 (PDF 32000-2 §7.5.4).
						_, hasFirst := o.Dict["First"]
						if hasFirst {
							section.ObjectStreams = append(section.ObjectStreams, objInfo)
						}
					}
				}
			case String:
				objInfo.Type = "String"
			}
		}
	}
	return nil
}

// indexObjects builds fi.objIndex.  Objects are added in scan order, so when
// a reference is defined more than once the last definition overwrites the
// earlier ones and wins, matching the resolution order PDF readers use.
func (fi *FileInfo) indexObjects() {
	index := make(map[Reference]*FileObject)
	for _, section := range fi.Sections {
		for _, obj := range section.Objects {
			index[obj.Reference] = obj
		}
	}
	fi.objIndex = index
}

func (fi *FileInfo) findObject(ref Reference) *FileObject {
	return fi.objIndex[ref]
}

func (fi *FileInfo) makeSafeGetInt() getIntFn {
	var getInt func(obj Object) (Integer, error)

	seen := make(map[Reference]bool)
	getInt = func(obj Object) (Integer, error) {
		for {
			ref, isReference := obj.(Reference)
			if !isReference {
				break
			}

			if seen[ref] || len(seen) > 8 {
				return 0, &MalformedFileError{Err: errors.New("circular reference")}
			}
			seen[ref] = true

			// resolve in scalar-only mode: a /Length must be an integer, and
			// refusing composites stops the scanner before it reads a stream
			// body, keeping the cost of resolution proportional to the input
			x, _, err := fi.doRead(fi.findObject(ref), getInt, true)
			if err != nil {
				return 0, err
			}
			obj = x
		}

		switch x := obj.(type) {
		case Integer:
			return x, nil
		case nil:
			return 0, &MalformedFileError{Err: errors.New("expected integer, got null")}
		default:
			return 0, &MalformedFileError{Err: fmt.Errorf("expected integer, got %T", obj)}
		}
	}
	return getInt
}

// sequentialGetter adapts a FileInfo to the Getter interface, so the object
// stream decoder can resolve indirect references (e.g. an indirect stream
// /Length) during a sequential scan.
type sequentialGetter struct {
	fi   *FileInfo
	ver  Version
	seen map[Reference]bool
}

func (g *sequentialGetter) GetMeta() *MetaInfo {
	return &MetaInfo{Version: g.ver}
}

func (g *sequentialGetter) Get(ref Reference, _ bool) (Native, error) {
	if g.seen[ref] {
		return nil, &MalformedFileError{Err: errors.New("circular reference")}
	}
	objInfo := g.fi.findObject(ref)
	if objInfo == nil {
		return nil, &MalformedFileError{
			Err: fmt.Errorf("object %s not found", ref),
			Loc: []string{"object stream lookup"},
		}
	}
	g.seen[ref] = true
	defer delete(g.seen, ref)
	x, _, err := g.fi.doRead(objInfo, g.fi.makeSafeGetInt(), false)
	if err != nil {
		return nil, err
	}
	native, ok := x.(Native)
	if !ok {
		return nil, &MalformedFileError{Err: fmt.Errorf("object %s is not a PDF value", ref)}
	}
	return native, nil
}

// decodeObjStmIndex decodes an object stream found during the sequential
// scan and returns its index: one entry per contained object, holding the
// object number and its absolute byte offset within the decoded body.
// The argument ext loads the data of an object stream with an /F entry.
func (fi *FileInfo) decodeObjStmIndex(objInfo *FileObject, ext ExternalFiles) ([]stmObj, error) {
	x, err := fi.Read(objInfo)
	if err != nil {
		return nil, err
	}
	stm, ok := x.(*Stream)
	if !ok {
		return nil, &MalformedFileError{Err: errors.New("not a stream")}
	}
	stm.ext = ext
	N, ok := stm.Dict["N"].(Integer)
	if !ok || N < 0 || N > 10000 {
		return nil, &MalformedFileError{Err: errors.New("no valid /N")}
	}
	first, ok := stm.Dict["First"].(Integer)
	if !ok || first < 0 {
		return nil, &MalformedFileError{Err: errors.New("no valid /First")}
	}

	getter := &sequentialGetter{fi: fi, ver: fi.HeaderVersion, seen: make(map[Reference]bool)}

	in, err := decodeStream(getter, nil, stm, allFilters, false)
	if err != nil {
		return nil, err
	}
	defer in.Close()

	s := newScanner(in, nil, nil)
	idx := make([]stmObj, N)
	for i := range int(N) {
		no, err := s.ReadInteger()
		if err != nil {
			return nil, eofToMalformed(err, "object stream index")
		}
		offs, err := s.ReadInteger()
		if err != nil {
			return nil, eofToMalformed(err, "object stream index")
		}
		if no < 0 || no > math.MaxUint32 || offs < 0 || offs > math.MaxInt {
			return nil, &MalformedFileError{Err: errors.New("invalid object number or offset")}
		}
		idx[i].number = uint32(no)
		idx[i].offs = int(offs)
	}
	for i := range idx {
		x := idx[i].offs + int(first)
		if x < idx[i].offs { // check for integer overflow
			return nil, &MalformedFileError{Err: errors.New("invalid object offset")}
		}
		idx[i].offs = x
	}
	return idx, nil
}

// makeXRef builds the cross-reference table from the objects found by the
// scan.  The argument ext loads the data of object streams with an /F entry.
func (fi *FileInfo) makeXRef(ext ExternalFiles) map[uint32]*xRefEntry {
	xref := make(map[uint32]*xRefEntry)
	for _, section := range fi.Sections {
		for _, obj := range section.Objects {
			if obj.Broken {
				continue
			}
			ref := obj.Reference
			if entry, ok := xref[ref.Number()]; ok && ref.Generation() < entry.Generation {
				continue
			}

			xref[obj.Reference.Number()] = &xRefEntry{
				Pos:        obj.ObjStart - fi.PDFStart,
				Generation: obj.Reference.Generation(),
			}
		}

		// Objects compressed inside object streams: record each contained
		// object which is not already present in the cross-reference table.
		for _, osi := range section.ObjectStreams {
			if osi.Broken {
				continue
			}
			idx, err := fi.decodeObjStmIndex(osi, ext)
			if err != nil {
				continue // best effort: the file is damaged anyway
			}
			for pairIdx, so := range idx {
				if so.number == 0 || int64(so.number) >= maxXRefSize {
					continue
				}
				if _, exists := xref[so.number]; !exists {
					xref[so.number] = &xRefEntry{
						InStream: NewReference(osi.Reference.Number(), osi.Reference.Generation()),
						Pos:      int64(pairIdx),
					}
				}
			}
		}
	}
	return xref
}

func (fi *FileInfo) getTrailer() (Dict, error) {
	for _, sect := range slices.Backward(fi.Sections) {
		// method 1: Try to find a cross-reference stream.  If there are several,
		// use the last one.
		var xrefStream *FileObject
		for _, obj := range sect.Objects {
			if obj.Type == "Stream" && obj.Subtype == "XRef" {
				xrefStream = obj
			}
		}
		if xrefStream != nil {
			xref, err := fi.Read(xrefStream)
			if err == nil {
				stm, ok := xref.(*Stream)
				if ok && stm.Dict["Root"] != nil {
					return stm.Dict, nil
				}
			}
		}

		// method 2: Try to find a trailer dictionary.
		trailer, err := fi.readTrailer(sect)
		if err == nil {
			return trailer, nil
		}
	}

	// method 3: No intact trailer or cross-reference stream dictionary was
	// found anywhere in the file.  As a last resort, synthesise one from
	// the objects the scan identified: the newest plausible document
	// catalog becomes /Root, and /Size covers the highest object number.
	for _, sect := range slices.Backward(fi.Sections) {
		catalog := sect.Catalog
		if catalog == nil {
			continue
		}
		var maxNum uint32
		for _, obj := range sect.Objects {
			if !obj.Broken && obj.Number() > maxNum {
				maxNum = obj.Number()
			}
		}
		if int64(maxNum)+1 > maxXRefSize {
			continue
		}
		return Dict{
			"Root": catalog.Reference,
			"Size": Integer(maxNum + 1),
		}, nil
	}
	return nil, errors.New("no trailer found")
}

func (fi *FileInfo) readTrailer(sect *FileSection) (Dict, error) {
	if sect.TrailerPos == 0 {
		return nil, errors.New("no trailer found in section")
	}

	sr := io.NewSectionReader(fi.R, sect.TrailerPos, fi.FileSize-sect.TrailerPos)
	s := newScanner(sr, fi.makeSafeGetInt(), nil)
	s.filePos = sect.TrailerPos

	err := s.SkipString("trailer")
	if err != nil {
		return nil, err
	}
	err = s.SkipWhiteSpace()
	if err != nil {
		return nil, err
	}
	return s.ReadDict()
}

// countLeadingSpaces returns the number of leading whitespace characters in s.
func countLeadingSpaces(s string) int64 {
	var n int64
	for n < int64(len(s)) && class[s[n]] == space {
		n++
	}
	return n
}

var (
	whiteSpacePat = `[\000\011\012\014\015 ]+`
	eolPat        = `(?:\r\n|\r|\n|^)`
	objectPat     = `([0-9]+)` + whiteSpacePat + `([0-9]+)` + whiteSpacePat + `obj`
	markerPat     = eolPat + `(` + objectPat + `|xref|trailer|startxref|%%EOF)\b`
	markerRegexp  = regexp.MustCompile(markerPat)
)
