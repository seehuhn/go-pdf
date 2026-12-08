// Copyright 2021 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"

	"seehuhn.de/go/pdf/internal/limits"
)

// ReaderOptions provides additional information for opening a PDF file.
type ReaderOptions struct {
	// Password is the password to use for opening encrypted PDF files.
	// Both Password and the empty string are tried, as owner and as user
	// password, and the file is opened with the most permissive access
	// either grants.
	// If authentication fails, [Open] and [NewReader] return an
	// [AuthenticationError].
	Password string

	// ExternalFiles loads files which the PDF file refers to but does not
	// contain, for example the data of streams stored in an external file.
	// If ExternalFiles is nil, external files are unavailable.
	ExternalFiles ExternalFiles
}

// Reader represents a pdf file opened for reading.  Use [Open] or
// [NewReader] to create a Reader.
//
// After construction, [Reader.Get] and [Reader.GetMeta] are safe for
// concurrent use from multiple goroutines.
type Reader struct {
	meta MetaInfo // immutable after construction

	r          io.ReaderAt // concurrent-safe by contract
	size       int64       // immutable after construction
	ownsReader bool        // true if Close should close r

	xref map[uint32]*xRefEntry // read-only after construction

	headerOffset int64 // byte position of '%' in '%PDF-'

	// startXRef is the header-relative offset of the newest cross-reference
	// section, and trailerSize the /Size entry of its trailer (0 if absent).
	// Both are needed to append an incremental update.  Both are 0 when the
	// cross-reference table was rebuilt by scanning the file.
	startXRef   int64
	trailerSize int64

	// xrefOffsets holds the offsets of the file's well-formed
	// cross-reference sections, newest first, as visited by the Prev
	// chain.  Read-only after construction.
	xrefOffsets []int64

	ext ExternalFiles // read-only after construction

	enc         *encryptInfo       // read-only after construction
	unencrypted map[Reference]bool // read-only after construction

	// scannedXRefStreams holds, for a reader which rebuilt the
	// cross-reference table by scanning, the object numbers whose entry in
	// the rebuilt table is a cross-reference stream.  An update of the file
	// leaves them out of its section, since they no longer serve as
	// cross-reference streams there.
	scannedXRefStreams map[uint32]bool

	// exemptMetadata is the reference of the catalog metadata stream, if
	// /EncryptMetadata false places it outside document encryption.
	exemptMetadata Reference

	// objstms caches decoded object streams, so that resolving the many
	// objects inside one ObjStm does not re-run its filter chain for every
	// lookup.  Methods of the cache are safe for concurrent use, matching
	// the concurrency guarantees of Get.
	objstms *objstmCache
}

// Open opens the named PDF file for reading.  After use, [Reader.Close] must
// be called to close the file the Reader is reading from.
func Open(fname string, opt *ReaderOptions) (*Reader, error) {
	fd, err := os.Open(fname)
	if err != nil {
		return nil, Wrap(err, fname)
	}
	fi, err := fd.Stat()
	if err != nil {
		fd.Close()
		return nil, Wrap(err, fname)
	}
	r, err := NewReader(fd, fi.Size(), opt)
	if err != nil {
		fd.Close()
		return nil, Wrap(err, fname)
	}
	r.ownsReader = true
	return r, nil
}

// NewReader creates a new Reader object.
//
// Malformed parts of the file are repaired or ignored where possible.
// If the file cannot be opened through its cross-reference information,
// the reader rebuilds the cross-reference table by scanning the file for
// objects.  An incremental update of such a file writes the rebuilt table
// out, see [NewUpdater].
func NewReader(data io.ReaderAt, size int64, opt *ReaderOptions) (*Reader, error) {
	if opt == nil {
		opt = &ReaderOptions{}
	}

	r, err := newReaderFromXRef(data, size, opt)
	if err == nil || !IsMalformed(err) {
		return r, err
	}

	// A malformed-file error of the rebuilt reader is reported as the
	// original one, which names the first damage found; any other error,
	// for example a failed authentication, is reported as is.
	fi, scanErr := SequentialScan(data, size)
	if scanErr == nil {
		r, scanErr = fi.MakeReader(opt)
	}
	if IsReadError(scanErr) {
		return nil, scanErr
	} else if scanErr != nil {
		return nil, err
	}
	return r, nil
}

// newReaderFromXRef opens a file using its cross-reference sections.
func newReaderFromXRef(data io.ReaderAt, size int64, opt *ReaderOptions) (*Reader, error) {
	r := &Reader{
		r:           data,
		size:        size,
		unencrypted: make(map[Reference]bool),
		ext:         opt.ExternalFiles,
	}

	headerOffset, version, err := ReadHeader(data, size)
	if err != nil {
		return nil, err
	}
	r.headerOffset = headerOffset
	r.meta.Version = version

	// Install a dummy xref table first, so that we don't crash if an invalid
	// trailer dictionary attempts to use indirect objects.
	r.xref = make(map[uint32]*xRefEntry)

	xref, trailer, err := r.readXRef()
	if err != nil {
		return nil, Wrap(err, "xref")
	}
	r.xref = xref // Now we can install the real xref table.
	r.objstms = newObjstmCache()

	if err := r.decodeEncryption(trailer, opt); err != nil {
		return nil, err
	}
	if err := r.decodeDocument(trailer); err != nil {
		return nil, err
	}

	r.meta.Trailer = trailer

	return r, nil
}

// decodeEncryption initialises the encryption context of r from a trailer
// dictionary, together with the document ID where the trailer holds it
// directly.  Together with decodeDocument, which must follow, it contains
// the parts of the file-opening sequence shared by NewReader and
// (*FileInfo).MakeReader; the two differ in how they obtain the trailer
// and how they clean it up afterwards.
func (r *Reader) decodeEncryption(trailer Dict, opt *ReaderOptions) error {
	// Malformed parts are dropped below; read errors are passed on.
	IDObj := trailer["ID"]
	r.meta.ID = getIDDirect(IDObj)
	r.meta.Permissions = PermAll
	if encObj, ok := trailer["Encrypt"]; ok {
		if ref, ok := encObj.(Reference); ok {
			r.unencrypted[ref] = true
		}
		// A null, dangling or non-dictionary /Encrypt means the file is
		// not encrypted.
		encDict, err := Optional(NewCursor(r).Dict(encObj))
		if err != nil {
			return Wrap(err, "encryption dictionary")
		}
		if encDict == nil {
			// drop the entry, so that an update cannot reuse a dangling
			// object number for an unrelated object
			delete(trailer, "Encrypt")
		} else {
			// If the file is encrypted, ID is guaranteed to be a direct object.
			if r.meta.ID == nil {
				return &MalformedFileError{Err: errors.New("file is encrypted, but no ID found")}
			}
			var perm Perm
			r.enc, perm, err = r.parseEncryptDict(encDict, opt.Password)
			if err != nil {
				// An /Encrypt entry we cannot parse means we cannot decrypt
				// the file's streams, so the rest of the document would be
				// unreadable.
				// AuthenticationError is returned unwrapped so callers can
				// detect it cleanly via errors.As.
				if _, ok := errors.AsType[*AuthenticationError](err); ok {
					return err
				}
				return Wrap(err, "encryption dictionary")
			}
			r.meta.Permissions = perm
			r.meta.Encryption = r.enc.publicInfo()
		}
	}
	return nil
}

// decodeDocument completes the work of decodeEncryption: it reads an
// indirect document ID, the document catalog and the document info
// dictionary of r.
func (r *Reader) decodeDocument(trailer Dict) error {
	// Malformed parts are dropped below; read errors are passed on.
	if IDObj := trailer["ID"]; r.meta.ID == nil && IDObj != nil {
		// If the file is not encrypted, ID may be an indirect object.
		var err error
		r.meta.ID, err = r.getID(IDObj)
		if IsReadError(err) {
			return err
		}
	}
	if r.meta.Version >= V2_0 {
		for _, id := range r.meta.ID {
			if len(id) < 16 {
				r.meta.ID = nil
				break
			}
		}
	}

	catalogDict, err := NewCursor(r).Dict(trailer["Root"])
	if IsReadError(err) {
		return Wrap(err, "document catalog")
	}

	// With /EncryptMetadata false, the catalog metadata stream is stored
	// outside document encryption.  This must be recorded before
	// DecodeCatalog reads the stream below.
	if r.enc != nil && r.enc.sec.unencryptedMetadata {
		if err := r.markExemptMetadata(catalogDict["Metadata"]); err != nil {
			return err
		}
	}

	x := NewExtractor(r)
	r.meta.Catalog, err = CursorAt(x, nil).Decode(catalogDict, DecodeCatalog)
	if IsReadError(err) {
		return err
	} else if r.meta.Catalog == nil || r.meta.Catalog.Pages == 0 {
		return &MalformedFileError{
			Err: errors.New("no pages in PDF document catalog"),
		}
	}
	// A catalog Version takes effect only if later than the header
	// version; a lower one is ineffective and is dropped.  The entry
	// exists only from PDF 1.4 on, so an earlier value cannot be written
	// back and is dropped as well.
	switch {
	case r.meta.Catalog.Version < V1_4:
		r.meta.Catalog.Version = 0
	case r.meta.Catalog.Version > r.meta.Version:
		r.meta.Version = r.meta.Catalog.Version
	case r.meta.Catalog.Version < r.meta.Version:
		r.meta.Catalog.Version = 0
	}

	// /EncryptMetadata=false exempts only the catalog metadata stream;
	// record that on the typed value so a rewrite preserves the policy
	if r.enc != nil && r.enc.sec.unencryptedMetadata && r.meta.Catalog.Metadata != nil {
		r.meta.Catalog.Metadata.Plaintext = true
	}

	if r.meta.Version == V1_0 {
		r.meta.ID = nil
	}

	r.meta.Info, err = CursorAt(x, nil).Decode(trailer["Info"], ExtractInfo)
	if IsReadError(err) {
		return err
	}
	return nil
}

// FileSize returns the size of the input file in bytes.
func (r *Reader) FileSize() int64 {
	return r.size
}

// Close closes the Reader.
//
// This call only has an effect if the Reader was created by [Open].
func (r *Reader) Close() error {
	if r.objstms != nil {
		r.objstms.clear()
	}
	if r.ownsReader {
		err := r.r.(io.Closer).Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// GetMeta returns meta information about the file.
// This implements the [Getter] interface.
func (r *Reader) GetMeta() *MetaInfo {
	return &r.meta
}

func (r *Reader) isUnencrypted(ref Reference) bool {
	return r.unencrypted[ref]
}

// markExemptMetadata records that the metadata stream obj leads to is stored
// outside document encryption.  The stream is stored under the last
// reference of a chain such as "1 0 obj 2 0 R endobj", so the chain is
// followed.  An object which holds only a reference reads the same with and
// without encryption, so each object can be read as exempt before it is
// known whether it ends the chain.
func (r *Reader) markExemptMetadata(obj Object) error {
	var path *CycleCheck
	for {
		ref, ok := obj.(Reference)
		if !ok {
			return nil
		}
		var err error
		path, err = path.step(ref)
		if err != nil {
			return nil
		}

		r.unencrypted[ref] = true
		next, err := r.Get(ref, true)
		if IsReadError(err) {
			return err
		}
		if _, isRef := next.(Reference); !isRef {
			r.exemptMetadata = ref
			return nil
		}
		delete(r.unencrypted, ref)
		obj = next
	}
}

// XRefOffsets returns the byte offsets of the file's cross-reference
// sections, newest first.  The list ends before the first malformed
// section, since such a section also breaks the Prev chain.  Offsets
// count from the start of the data, so they are comparable with file
// lengths; in a file with bytes before the %PDF- header they exceed the
// values written after startxref and Prev by that header offset.  A
// hybrid-reference file's cross-reference stream belongs to the table
// whose trailer names it and is not listed separately.
func (r *Reader) XRefOffsets() []int64 {
	return slices.Clone(r.xrefOffsets)
}

// Get reads an indirect object from the PDF file.  If the object is not
// present, nil is returned without an error.
//
// The argument canObjStm specifies whether the object may be read from an
// object stream.  Normally, this should be set to true.  If canObjStm is false
// and the object is in an object stream, an error is returned.
func (r *Reader) Get(ref Reference, canObjStm bool) (Native, error) {
	return r.get(ref, canObjStm, false)
}

// get implements [Reader.Get].  If scalarOnly is set, the object is read in
// scalar-only mode, in which composite objects are refused.  This is used to
// resolve an indirect stream /Length, where the value must be a scalar
// integer; refusing composites prevents unbounded recursion on a cyclic
// /Length.
func (r *Reader) get(ref Reference, canObjStm, scalarOnly bool) (_ Native, err error) {
	defer func() {
		if err != nil {
			err = Wrap(err, "object "+ref.String())
		}
	}()

	entry := r.xref[ref.Number()]
	if entry.IsFree() || entry.Generation != ref.Generation() {
		return nil, nil
	}

	if entry.InStream != 0 {
		if !canObjStm {
			return nil, &MalformedFileError{
				Err: errors.New("object in object stream"),
				Loc: []string{"object " + ref.String()},
			}
		}
		getInt := safeGetInteger(lengthGetter{r}, true)
		return getFromObjStm(r, ref.Number(), entry.InStream, getInt, r.objstms)
	}

	s := r.scannerFrom(entry.Pos+r.headerOffset, canObjStm)
	s.scalarOnly = scalarOnly
	obj, fileRef, err := s.ReadIndirectObject()
	if err != nil {
		return nil, err
	}
	if ref != fileRef {
		return nil, &MalformedFileError{
			Err: errors.New("xref corrupted"),
			Loc: []string{"object " + ref.String() + "*"},
		}
	}
	return obj, nil
}

// lengthGetter wraps a Reader so that Get reads objects in scalar-only mode.
// It is used to resolve an indirect stream /Length: the value must be a scalar
// integer, and refusing composite objects prevents a cyclic /Length from
// causing unbounded recursion.
type lengthGetter struct{ *Reader }

func (g lengthGetter) Get(ref Reference, canObjStm bool) (Native, error) {
	return g.Reader.get(ref, canObjStm, true)
}

func getFromObjStm(r Getter, number uint32, sRef Reference, getInt getIntFn, cache *objstmCache) (obj Native, err error) {
	// We need to be careful to avoid infinite loops, in case reading from an
	// object stream requires opening other object streams first.  This could
	// be either caused by the stream object being contained in another object
	// stream, or by the length of the stream object being contained in another
	// object stream.  (Both cases are forbidden by the PDF spec.)
	container, err := resolve(r, sRef, false)
	if err != nil {
		return nil, err
	}
	objectStream, isStream := container.(*Stream)
	if !isStream {
		return nil, &MalformedFileError{
			Err: fmt.Errorf("got %T instead object stream", container),
			Loc: []string{"object " + sRef.String()},
		}
	}

	data, idx, err := cache.load(r, sRef, objectStream, getInt)
	if err != nil {
		return nil, Wrap(err, "object stream "+sRef.String())
	}

	offs, end, ok := lookupObjStm(idx, number, len(data))
	if !ok {
		return nil, &MalformedFileError{
			Err: fmt.Errorf("object %d not found", number),
			Loc: []string{"object stream " + sRef.String()},
		}
	}
	if offs < 0 || offs > len(data) {
		return nil, &MalformedFileError{
			Err: fmt.Errorf("invalid object offset %d", offs),
			Loc: []string{"object stream " + sRef.String()},
		}
	}

	// The cached data is immutable, so a fresh scanner over the object's
	// section gives every lookup an independent view.  Strings inside object
	// streams are never encrypted (PDF 32000-2, 7.5.7), so no encryptInfo is
	// needed.
	s := newScanner(bytes.NewReader(data[offs:end]), getInt, nil)
	// a comment counts as white space and may precede the object
	if err := s.SkipWhiteSpace(); err != nil && err != io.EOF {
		return nil, err
	}
	return s.ReadObject()
}

// lookupObjStm returns the byte range of the given object in a decoded
// object stream of length n.  An object ends where the object with the
// next larger offset starts, or at the end of the stream.  The index is
// not required to be sorted.
func lookupObjStm(idx []stmObj, number uint32, n int) (start, end int, ok bool) {
	for _, info := range idx {
		if info.number == number {
			start, ok = info.offs, true
			break
		}
	}
	if !ok {
		return 0, 0, false
	}
	end = n
	for _, info := range idx {
		if info.offs > start && info.offs < end {
			end = info.offs
		}
	}
	return start, end, true
}

// load decodes an object stream and parses its index.  Decoded streams are
// cached, because documents commonly keep most of their objects in one
// ObjStm, and re-running the filter chain for every single lookup makes
// resolving N objects cost N full decodes.
func (c *objstmCache) load(r Getter, sRef Reference, stream *Stream, getInt getIntFn) ([]byte, []stmObj, error) {
	if d := c.get(sRef); d != nil {
		return d.data, d.idx, nil
	}

	N, ok := stream.Dict["N"].(Integer)
	if !ok || N < 0 || N > 10000 {
		return nil, nil, &MalformedFileError{Err: errors.New("no valid /N")}
	}
	n := int(N)

	in, err := decodeStream(r, nil, stream, allFilters, false)
	if err != nil {
		return nil, nil, err
	}
	data, err := readAllLimited(in, int64(limits.MaxObjStmBytes))
	if err != nil {
		return nil, nil, err
	}
	s := newScanner(bytes.NewReader(data), getInt, nil)

	idx := make([]stmObj, n)
	for i := range n {
		no, err := s.ReadInteger()
		if err != nil {
			return nil, nil, eofToMalformed(err, "object stream index")
		}
		offs, err := s.ReadInteger()
		if err != nil {
			return nil, nil, eofToMalformed(err, "object stream index")
		}
		if no < 0 || no > math.MaxUint32 || offs < 0 || offs > math.MaxInt {
			return nil, nil, &MalformedFileError{Err: errors.New("invalid object number or offset")}
		}
		idx[i].number = uint32(no)
		idx[i].offs = int(offs)
	}

	pos := s.CurrentPos()
	first, ok := stream.Dict["First"].(Integer)
	firstInt := int(first)
	if !ok || first < Integer(pos) || first != Integer(firstInt) {
		return nil, nil, &MalformedFileError{Err: errors.New("no valid /First")}
	}
	for i := range idx {
		x := idx[i].offs + firstInt
		if x < idx[i].offs { // check for integer overflow
			return nil, nil, &MalformedFileError{Err: errors.New("invalid object offset")}
		}
		idx[i].offs = x
	}

	c.put(sRef, data, idx)
	return data, idx, nil
}

func (r *Reader) getID(obj Object) ([][]byte, error) {
	arr, err := NewCursor(r).Array(obj)
	if err != nil {
		return nil, err
	}
	if len(arr) != 2 {
		return nil, &MalformedFileError{
			Err: errInvalidID,
		}
	}
	id := make([][]byte, 2)
	for i, obj := range arr {
		s, err := NewCursor(r).String(obj)
		if err != nil {
			return nil, err
		}
		id[i] = []byte(s)
	}
	return id, nil
}

// getIDDirect tries to extract the ID from an object without resolving
// references to indirect objects.  If the object is not a valid ID, or if it
// contains indirect references, nil is returned.
//
// This is only used until the encryption dictionary has been parsed.
func getIDDirect(obj Object) [][]byte {
	if obj == nil {
		return nil
	}
	arr, ok := obj.(Array)
	if !ok || len(arr) != 2 {
		return nil
	}
	id := make([][]byte, 2)
	for i, obj := range arr {
		s, ok := obj.(String)
		if !ok {
			return nil
		}
		id[i] = []byte(s)
	}
	return id
}

type stmObj struct {
	number uint32
	offs   int
}

// safeGetInteger returns a function that reads an integer from a getter.
//
// If canObjStm is false, the function will return an error if the object is in
// an object stream.  This is used to avoid infinite recursion when reading
// object streams.
func safeGetInteger(r Getter, canObjStm bool) getIntFn {
	return func(obj Object) (Integer, error) {
		if x, ok := obj.(Integer); ok {
			return x, nil
		}
		if canObjStm {
			return getInteger(r, obj)
		}
		return getIntegerNoObjStm(r, obj)
	}
}

func (r *Reader) scannerFrom(pos int64, canObjStm bool) *scanner {
	getInt := safeGetInteger(lengthGetter{r}, canObjStm)
	sr := io.NewSectionReader(r.r, pos, r.size-pos)
	s := newScanner(sr, getInt, r.enc)
	s.ext = r.ext
	s.fileReader = r.r
	s.unencrypted = r.unencrypted
	s.filePos = pos
	return s
}
