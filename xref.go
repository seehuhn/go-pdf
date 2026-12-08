// Copyright 2021 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/bits"
	"slices"
	"strconv"

	"seehuhn.de/go/pdf/internal/limits"
)

func (r *Reader) findXRef(size int64) (int64, error) {
	pos, err := r.lastOccurence("startxref", size)
	if err != nil {
		return 0, err
	}
	s := r.scannerFrom(pos+9, false)

	xRefPos, err := s.ReadInteger()
	if err != nil {
		return 0, Wrap(eofToMalformed(err, "startxref"), fmt.Sprintf("byte %d", pos+9))
	}

	if xRefPos <= 0 || int64(xRefPos) >= size-r.headerOffset {
		return 0, &MalformedFileError{
			Err: fmt.Errorf("invalid xref position %d", xRefPos),
			Loc: []string{fmt.Sprintf("byte %d", pos+9)},
		}
	}

	return int64(xRefPos) + r.headerOffset, nil
}

func (r *Reader) readXRef() (map[uint32]*xRefEntry, Dict, error) {
	start, err := r.findXRef(r.size)
	if err != nil {
		return nil, nil, err
	}

	r.startXRef = start - r.headerOffset

	xref := make(map[uint32]*xRefEntry)
	trailer := Dict{}
	first := true
	seen := make(map[int64]bool)
	stmTried := make(map[int64]bool)
	for !seen[start] {
		seen[start] = true

		sec, dict, err := r.readXRefSection(start, xref, stmTried)
		if err != nil {
			if first || IsReadError(err) {
				return nil, nil, err
			}
			// a malformed older section ends the /Prev chain
			break
		}
		r.xrefOffsets = append(r.xrefOffsets, start)
		mergeXRef(xref, sec)

		if first {
			trailer = documentTrailer(dict)
			// The spec treats objects numbered above Size as missing.
			// The reader deliberately deviates and keeps them, to be
			// permissive; Size only seeds the next object number for
			// incremental updates.
			if size, ok := dict["Size"].(Integer); ok && size > 0 {
				r.trailerSize = int64(size)
			}
			first = false
		} else {
			// Some writers put only changed entries into an update trailer.
			// Take the document entry points from the newest trailer that
			// has them.
			for _, key := range []Name{"Root", "Encrypt", "ID"} {
				if _, ok := trailer[key]; ok {
					continue
				}
				if val, ok := dict[key]; ok {
					trailer[key] = val
				}
			}
		}

		prev := dict["Prev"]
		if prev == nil {
			break
		}
		prevStart, ok := prev.(Integer)
		if !ok || prevStart <= 0 || int64(prevStart) >= r.size-r.headerOffset {
			// an invalid /Prev is dropped and ends the chain
			break
		}
		start = int64(prevStart) + r.headerOffset
	}

	repairFreeList(xref)
	return xref, trailer, nil
}

// documentTrailer returns the entries of a trailer or cross-reference
// stream dictionary which describe the document, leaving out those which
// describe one cross-reference section.
func documentTrailer(dict Dict) Dict {
	trailer := Dict{}
	for key, val := range dict {
		if key == "Root" || key == "Encrypt" || key == "Info" || key == "ID" ||
			key.isSecondClassName() ||
			key.isThirdClassName() {
			trailer[key] = val
		}
	}
	return trailer
}

// readXRefSection reads the cross-reference section at byte offset start,
// together with the cross-reference stream named by a hybrid-reference
// table's /XRefStm entry.  The entries are returned in a new map, so that
// a section which fails to read leaves no partial entries behind.  The map
// newer holds the entries of all newer sections; table entries which these
// shadow are not decoded.  The map stmTried holds the offsets of all
// /XRefStm streams already tried, so that each is decoded at most once.
func (r *Reader) readXRefSection(start int64, newer map[uint32]*xRefEntry, stmTried map[int64]bool) (map[uint32]*xRefEntry, Dict, error) {
	s := r.scannerFrom(start, false)
	buf, err := s.PeekN(4)
	if err != nil {
		return nil, nil, Wrap(err, fmt.Sprintf("xref at byte %d", start))
	}

	sec := make(map[uint32]*xRefEntry)
	if !bytes.Equal(buf, []byte("xref")) {
		dict, ref, err := r.readXRefStream(sec, s)
		if err != nil {
			return nil, nil, Wrap(err, fmt.Sprintf("stream at byte %d", start))
		}
		if ref != 0 {
			r.unencrypted[ref] = true
		}
		return sec, dict, nil
	}

	dict, err := readXRefTable(sec, newer, s)
	if err != nil {
		return nil, nil, Wrap(err, fmt.Sprintf("table at byte %d", start))
	}

	// /XRefStm is optional: an invalid value, or one which does not lead
	// to a well-formed cross-reference stream, is dropped
	zStart, ok := dict["XRefStm"].(Integer)
	if !ok || zStart <= 0 || int64(zStart) >= r.size-r.headerOffset {
		return sec, dict, nil
	}
	// a /Prev chain may share one /XRefStm across all its tables
	stmStart := int64(zStart) + r.headerOffset
	if stmTried[stmStart] {
		return sec, dict, nil
	}
	stmTried[stmStart] = true
	s = r.scannerFrom(stmStart, false)
	stm := make(map[uint32]*xRefEntry)
	_, ref, err := r.readXRefStream(stm, s)
	if IsReadError(err) {
		return nil, nil, Wrap(err, "XRefStm")
	} else if err != nil {
		return sec, dict, nil
	}
	if ref != 0 {
		r.unencrypted[ref] = true
	}
	// table entries take precedence over the stream's
	mergeXRef(sec, stm)
	return sec, dict, nil
}

// mergeXRef adds the entries of older to xref, for object numbers which
// xref does not yet define.
func mergeXRef(xref, older map[uint32]*xRefEntry) {
	for n, entry := range older {
		if xref[n] == nil {
			xref[n] = entry
		}
	}
}

// nextFreeNumber converts the next-free field of a free entry to an object
// number.  A value which cannot be an object number is replaced by 0, the
// end of the list.
func nextFreeNumber(a int64) uint32 {
	if a < 0 || a >= maxXRefSize {
		return 0
	}
	return uint32(a)
}

// repairFreeList truncates the list of free entries headed by entry 0 at
// the first link which does not lead to a free entry with generation
// number below 65535, or which closes a cycle.  Free entries not in the
// list keep their next-free numbers.  Since object number 0 cannot be used
// (PDF 7.3.10), entry 0 is made free, with the generation number 65535
// which the specification requires.
func repairFreeList(xref map[uint32]*xRefEntry) {
	head := xref[0]
	if head == nil {
		return
	}
	head.Pos = -1
	head.InStream = 0
	head.Generation = maxGeneration

	seen := map[uint32]bool{0: true}
	prev := head
	for {
		n := prev.NextFree
		if n == 0 {
			return
		}
		entry := xref[n]
		if seen[n] || entry == nil || !entry.IsFree() || entry.Generation == maxGeneration {
			prev.NextFree = 0
			return
		}
		seen[n] = true
		prev = entry
	}
}

// readXRefTable decodes a cross-reference table into xref and returns its
// trailer dictionary.  Entries for object numbers which newer defines are
// skipped without being decoded.
func readXRefTable(xref, newer map[uint32]*xRefEntry, s *scanner) (_ Dict, err error) {
	defer func() {
		err = eofToMalformed(err, "xref table")
	}()

	err = s.SkipString("xref")
	if err != nil {
		return nil, err
	}
	err = s.SkipWhiteSpace()
	if err != nil {
		return nil, err
	}

	for {
		buf, err := s.PeekN(1)
		if err != nil {
			return nil, err
		}
		if len(buf) == 0 || buf[0] < '0' || buf[0] > '9' {
			break
		}

		start, err := s.ReadInteger()
		if err != nil {
			return nil, Wrap(eofToMalformed(err, "xref table"), fmt.Sprintf("byte %d", s.CurrentPos()))
		}
		length, err := s.ReadInteger()
		if err != nil {
			return nil, Wrap(eofToMalformed(err, "xref table"), fmt.Sprintf("byte %d", s.CurrentPos()))
		}

		if start < 0 || length < 0 || start >= maxXRefSize || start+length > maxXRefSize {
			return nil, &MalformedFileError{
				Err: errInvalidXref,
				Loc: []string{fmt.Sprintf("byte %d", s.CurrentPos())},
			}
		}

		err = s.SkipWhiteSpace()
		if err != nil {
			return nil, err
		}

		err = decodeXRefSection(xref, newer, s, uint32(start), uint32(start+length))
		if err != nil {
			return nil, err
		}
		err = s.SkipWhiteSpace()
		if err != nil {
			return nil, err
		}
	}

	err = s.SkipWhiteSpace()
	if err != nil {
		return nil, err
	}
	err = s.SkipString("trailer")
	if err != nil {
		return nil, err
	}
	err = s.SkipWhiteSpace()
	if err != nil {
		return nil, err
	}
	return s.ReadDict()
}

func decodeXRefSection(xref, newer map[uint32]*xRefEntry, s *scanner, start, end uint32) error {
	offByOne := uint32(0)
	for i := start; i < end; i++ {
		buf, err := s.PeekN(20)
		if err != nil {
			return err
		}
		if len(buf) < 20 {
			return &MalformedFileError{
				Err: io.ErrUnexpectedEOF,
			}
		}

		// some mal-formed PDF files use one-byte line endings; the
		// width must be computed the same way whether or not the entry
		// is skipped below, so that later entries stay aligned
		width := 20
		if buf[19] != '\n' && buf[19] != '\r' {
			width = 19
		}

		// Some PDF files number the first section "1 n" although its
		// first entry is that of object 0.  This is detected before the
		// skip below, so that later entries go to the correct numbers
		// even when a newer section defines object 1.
		if i == start && start == 1 && isObjectZeroEntry(buf) {
			offByOne = 1
		}

		if xref[i-offByOne] != nil || newer[i-offByOne] != nil {
			s.pos += width
			continue
		}

		a, err := strconv.ParseInt(string(buf[:10]), 10, 64)
		if err != nil {
			return &MalformedFileError{Err: err}
		}
		b, err := strconv.ParseUint(string(buf[11:16]), 10, 16)
		if err != nil {
			// fix an error seen in some PDF files
			if bytes.HasPrefix(buf, objectZeroGen65536) {
				b = maxGeneration
				buf[17] = 'f'
			} else {
				return &MalformedFileError{Err: err}
			}
		}

		c := buf[17]
		switch c {
		case 'f':
			xref[i-offByOne] = &xRefEntry{
				Pos:        -1,
				Generation: uint16(b),
				NextFree:   nextFreeNumber(a),
			}
		case 'n':
			xref[i-offByOne] = &xRefEntry{
				Pos:        a,
				Generation: uint16(b),
			}
		default:
			return &MalformedFileError{
				Err: errInvalidXref,
				Loc: []string{fmt.Sprintf("byte %d", s.CurrentPos())},
			}
		}

		s.pos += width
	}
	return nil
}

// objectZeroGen65536 starts the entry for object 0 as written by some PDF
// files, with the out-of-range generation 65536 instead of 65535.
var objectZeroGen65536 = []byte("0000000000 65536 ")

// isObjectZeroEntry reports whether a 20-byte cross-reference table entry
// has the form of the entry for object 0: offset 0 and generation 65535.
// The malformed generation 65536, seen in some PDF files, is accepted too.
func isObjectZeroEntry(buf []byte) bool {
	if bytes.HasPrefix(buf, objectZeroGen65536) {
		return true
	}
	a, err := strconv.ParseInt(string(buf[:10]), 10, 64)
	if err != nil || a != 0 {
		return false
	}
	b, err := strconv.ParseUint(string(buf[11:16]), 10, 16)
	return err == nil && b == maxGeneration
}

func (r *Reader) readXRefStream(xref map[uint32]*xRefEntry, s *scanner) (Dict, Reference, error) {
	obj, ref, err := s.ReadIndirectObject()
	if err != nil {
		return nil, 0, err
	}
	stream, ok := obj.(*Stream)
	if !ok {
		return nil, 0, &MalformedFileError{
			Err: fmt.Errorf("found %T instead of xref stream", obj),
		}
	}
	dict := stream.Dict

	w, ss, err := checkXRefStreamDict(dict, stream.length)
	if err != nil {
		return nil, 0, err
	}
	decoded, err := decodeInFileStream(r, nil, stream, allFilters, false)
	if err != nil {
		return nil, 0, err
	}
	err = decodeXRefStream(xref, decoded, w, ss)
	if err != nil {
		return nil, 0, err
	}

	return dict, ref, nil
}

// maxXRefSize caps the value of /Size in an xref stream and bounds the
// maximum object number (the largest legal object number is maxXRefSize-1).
// PDF 32000-2 §7.6.3.2 step (b) mixes only the low 3 bytes of the object
// number into the per-object encryption key, so values >= 1<<24 would
// silently collide on key derivation.  The cap also bounds the number of
// iterations and map entries decodeXRefStream can produce on adversarial
// input.
const maxXRefSize = 1 << 24

// maxGeneration is the largest legal generation number.  PDF 32000-2 §7.5.4
// caps generations at 65535, and §7.6.3.2 step (b) mixes only the low 2 bytes
// of the generation into the per-object encryption key, so values > 65535
// would silently collide on key derivation if this cap were relaxed.
const maxGeneration = 1<<16 - 1

// checkXRefStreamDict validates the dictionary of a cross-reference stream
// and returns the field widths W and the subsections to read.  rawLen is the
// stream's on-disk (encoded) byte length; it bounds the number of entries the
// stream may declare so that a small, highly compressible body cannot force
// memory use disproportionate to the input size.
func checkXRefStreamDict(dict Dict, rawLen int64) ([]int, []*xRefSubSection, error) {
	size, ok := dict["Size"].(Integer)
	if !ok || size < 0 || size > maxXRefSize {
		return nil, nil, &MalformedFileError{
			Err: errInvalidXref,
		}
	}
	W, ok := dict["W"].(Array)
	if !ok || len(W) != 3 {
		return nil, nil, &MalformedFileError{
			Err: errInvalidXref,
		}
	}
	// The specification sets no upper limit on field widths; a field
	// wider than 8 bytes is usable when its leading bytes are zero.  An
	// entry cannot be longer than the decoded stream, so the decoding
	// budget bounds the row width and with it the buffer allocated for
	// one entry.
	maxRow := limits.StreamBudget(rawLen)
	var w []int
	var wTotal int64
	for _, Wi := range W {
		wi, ok := Wi.(Integer)
		if !ok || wi < 0 || int64(wi) > maxRow || wTotal+int64(wi) > maxRow {
			return nil, nil, &MalformedFileError{
				Err: errInvalidXref,
			}
		}
		w = append(w, int(wi))
		wTotal += int64(wi)
	}
	if wTotal == 0 {
		return nil, nil, &MalformedFileError{
			Err: errInvalidXref,
		}
	}

	// reject entry counts disproportionate to the input size; decoding
	// allocates one heap entry per declared object
	maxEntries := min(int64(maxXRefSize), limits.MaxXRefEntries(rawLen))

	Index := dict["Index"]
	var ss []*xRefSubSection
	if Index == nil {
		ss = append(ss, &xRefSubSection{0, uint32(size)})
	} else {
		ind, ok := Index.(Array)
		if !ok || len(ind)%2 != 0 {
			return nil, nil, &MalformedFileError{
				Err: errInvalidXref,
			}
		}
		for i := 0; i < len(ind); i += 2 {
			subStart, ok1 := ind[i].(Integer)
			subSize, ok2 := ind[i+1].(Integer)
			if !ok1 || !ok2 || subStart < 0 || subSize < 0 || int64(subSize) > maxEntries {
				return nil, nil, &MalformedFileError{
					Err: errInvalidXref,
				}
			}
			// Entries beyond Size are kept, like those of a
			// cross-reference table.  Entries at or above maxXRefSize
			// are skipped by decodeXRefStream, so the start can be
			// clamped to keep the arithmetic in uint32.
			subStart = min(subStart, maxXRefSize)
			ss = append(ss, &xRefSubSection{uint32(subStart), uint32(subSize)})
		}
	}

	var total int64
	for _, sec := range ss {
		total += int64(sec.Size)
	}
	if total > maxEntries {
		return nil, nil, &MalformedFileError{
			Err: errInvalidXref,
		}
	}

	return w, ss, nil
}

func decodeXRefStream(xref map[uint32]*xRefEntry, r io.Reader, w []int, ss []*xRefSubSection) error {
	wTotal := 0
	for _, wi := range w {
		wTotal += wi
	}
	buf := make([]byte, wTotal)

	w0 := w[0]
	w1 := w[1]
	w2 := w[2]
	for _, sec := range ss {
		for i := sec.Start; i < sec.Start+sec.Size; i++ {
			_, err := io.ReadFull(r, buf)
			if err != nil {
				return eofToMalformed(err, "xref stream")
			}

			if i >= maxXRefSize || xref[i] != nil {
				continue
			}

			// An entry type other than 0, 1 and 2 is a reference to the
			// null object (PDF 32000-2:2020, section 7.5.8.3).  It is
			// stored as a free entry outside the list of free objects
			// (next-free number 0), so that it shadows older sections.
			tp, err := decodeInt(buf[:w0])
			if w0 == 0 {
				tp = 1
			} else if err != nil || tp > 2 {
				xref[i] = &xRefEntry{Pos: -1, Generation: maxGeneration}
				continue
			}

			// silently skip entries whose individual fields overflow
			// int64; valid PDFs never need 8-byte fields with the high
			// bit set, so this only affects corrupted or adversarial
			// files, and the rest of the table is still useful
			a, err := decodeInt(buf[w0 : w0+w1])
			if err != nil {
				continue
			}
			b, err := decodeInt(buf[w0+w1 : w0+w1+w2])
			if err != nil {
				continue
			}
			switch tp {
			case 0:
				// free/deleted object
				// a = next free object
				// b = generation number to be used if the object is resurrected
				if b > maxGeneration {
					// dropping this entry leaves a hole in the free
					// list, which repairFreeList closes
					continue
				}
				xref[i] = &xRefEntry{
					Pos:        -1,
					Generation: uint16(b),
					NextFree:   nextFreeNumber(a),
				}
			case 1:
				// used object, not compressed
				// a = byte offset of the object
				// b = generation number
				if b > maxGeneration {
					continue
				}
				xref[i] = &xRefEntry{
					Pos:        a,
					Generation: uint16(b),
				}
			case 2:
				// used object, compressed
				// a = object number of the compressed stream (generation number 0)
				// b = index within the stream
				if a == 0 || a >= maxXRefSize {
					continue
				}
				xref[i] = &xRefEntry{
					Pos:      b,
					InStream: NewReference(uint32(a), 0),
				}
			}
		}
	}
	return nil
}

// decodeInt decodes a big-endian unsigned integer from buf.  It returns an
// error if the value would not fit in a non-negative int64.
func decodeInt(buf []byte) (int64, error) {
	for len(buf) > 8 && buf[0] == 0 {
		buf = buf[1:]
	}
	if len(buf) > 8 {
		return 0, errInvalidXref
	}
	var res uint64
	for _, x := range buf {
		res = res<<8 | uint64(x)
	}
	if res > math.MaxInt64 {
		return 0, errInvalidXref
	}
	return int64(res), nil
}

func (r *Reader) lastOccurence(pat string, size int64) (int64, error) {
	const chunkSize = 1024

	buf := make([]byte, chunkSize)
	k := int64(len(pat))
	pos := size
	for pos >= k {
		start := max(pos-chunkSize, 0)
		n, err := r.r.ReadAt(buf[:pos-start], start)
		if err != nil && err != io.EOF {
			return 0, err
		}

		idx := bytes.LastIndex(buf[:n], []byte(pat))
		if idx >= 0 {
			return start + int64(idx), nil
		}

		pos = start + k - 1
	}
	return 0, &MalformedFileError{
		Err: fmt.Errorf("pattern %q not found", pat),
	}
}

// setXRef adds a new entry to the xref table.
// If the entry is already present, an error is returned.
func (w *Writer) setXRef(ref Reference, entry *xRefEntry) error {
	_, seen := w.xref[ref.Number()]
	if seen {
		return errDuplicateRef
	}
	if !entry.IsFree() {
		if err := w.checkInUseRef(ref); err != nil {
			return err
		}
	}
	if w.nextRef <= ref.Number() {
		w.nextRef = ref.Number() + 1
	}
	w.xref[ref.Number()] = entry
	return nil
}

// checkInUseRef checks that an object may be written under ref.  In a newly
// created file, all objects have generation number 0 (PDF 7.3.10).  In an
// incremental update, an object number new to the file has generation
// number 0, and an existing object number keeps the generation number
// recorded in the xref table of the original file (PDF 7.5.4).
func (w *Writer) checkInUseRef(ref Reference) error {
	if ref.Number() == 0 {
		return errors.New("object number 0 is reserved")
	}

	var gen uint16
	if w.base != nil {
		if e := w.base.xref[ref.Number()]; e != nil {
			if e.IsFree() && e.Generation == maxGeneration {
				return fmt.Errorf("object number %d cannot be reused", ref.Number())
			}
			gen = e.Generation
		}
	}
	if ref.Generation() != gen {
		return fmt.Errorf("object %s: expected generation number %d", ref, gen)
	}
	return nil
}

// xRefRun is a contiguous range of object numbers covered by a
// cross-reference section.
type xRefRun struct {
	start, count uint32
}

// xRefRunsOf returns the contiguous runs covering the keys of xref and the
// extra numbers, in increasing order.
func xRefRunsOf(xref map[uint32]*xRefEntry, extra ...uint32) []xRefRun {
	nums := slices.AppendSeq(slices.Clone(extra), maps.Keys(xref))
	slices.Sort(nums)
	nums = slices.Compact(nums)
	var runs []xRefRun
	for _, n := range nums {
		if k := len(runs); k > 0 && runs[k-1].start+runs[k-1].count == n {
			runs[k-1].count++
		} else {
			runs = append(runs, xRefRun{start: n, count: 1})
		}
	}
	return runs
}

// sectionEntries links the free entries and returns the entries the
// cross-reference section lists, together with the object-number runs it
// covers.  A new file and an update of a file whose table was rebuilt by
// scanning list every object number; any other update lists only the
// entries written in this session, and the extra numbers.
func (w *Writer) sectionEntries(extra ...uint32) (map[uint32]*xRefEntry, []xRefRun) {
	switch {
	case w.base == nil:
		linkFreeEntries(w.xref, nil)
		return w.xref, []xRefRun{{0, w.nextRef}}
	case w.fullXRef:
		// The section stands alone, so it restates the base entries.  Those
		// are copied, since the base Reader goes on reading through its
		// own, and their positions are made absolute, as the Writer's are.
		// The old cross-reference streams are left out: listed as objects,
		// they would be read as encrypted.
		xref := make(map[uint32]*xRefEntry, len(w.base.xref)+len(w.xref))
		for n, entry := range w.base.xref {
			if w.base.scannedXRefStreams[n] {
				continue
			}
			e := *entry
			if e.InStream == 0 && e.Pos >= 0 {
				e.Pos += w.headerOffset
			}
			xref[n] = &e
		}
		maps.Copy(xref, w.xref)
		linkFreeEntries(xref, nil)
		return xref, []xRefRun{{0, w.nextRef}}
	default:
		linkFreeEntries(w.xref, w.base.xref)
		return w.xref, xRefRunsOf(w.xref, extra...)
	}
}

// linkFreeEntries sets the next-free numbers of the free entries in xref, so
// that those with generation numbers below 65535 form the list headed by
// entry 0 (PDF 32000-2:2020, section 7.5.4).  Other free entries link to
// object 0 without being in the list.
//
// If base is nil, xref is the whole table and the list holds all its free
// entries.  Otherwise xref holds the entries of an incremental update and
// base the table of the original: the entries freed in the update are put
// in front of the list of the original, and entries of the original which
// the update put back in use are taken out.  Only entries whose next-free
// number changes are restated in xref.
func linkFreeEntries(xref, base map[uint32]*xRefEntry) {
	var list []uint32
	for n, entry := range xref {
		if n != 0 && entry.IsFree() && entry.Generation < maxGeneration {
			list = append(list, n)
		}
	}
	slices.Sort(list)

	// the original's list is valid after repairFreeList
	if head := base[0]; head != nil {
		for n := head.NextFree; n != 0; n = base[n].NextFree {
			if _, replaced := xref[n]; !replaced {
				list = append(list, n)
			}
		}
	}

	setNext := func(n, next uint32) {
		entry := xref[n]
		if entry == nil {
			// n is 0 or a list member of the original
			orig := base[n]
			switch {
			case orig == nil && next == 0:
				return
			case orig == nil:
				entry = &xRefEntry{Pos: -1, Generation: maxGeneration}
			case orig.NextFree == next:
				return
			default:
				restated := *orig
				entry = &restated
			}
			xref[n] = entry
		}
		entry.NextFree = next
	}
	prev := uint32(0)
	for _, n := range list {
		setNext(prev, n)
		prev = n
	}
	setNext(prev, 0)
}

func (w *Writer) writeXRefTable(xRefDict Dict) error {
	xref, runs := w.sectionEntries()
	if len(runs) == 0 {
		// an update which changed nothing still needs one subsection
		runs = []xRefRun{{}}
	}

	_, err := w.w.Write([]byte("xref\n"))
	if err != nil {
		return err
	}
	for _, run := range runs {
		_, err = fmt.Fprintf(w.w, "%d %d\n", run.start, run.count)
		if err != nil {
			return err
		}
		for i := run.start; i < run.start+run.count; i++ {
			entry := xref[i]
			switch {
			case entry != nil && entry.InStream != 0:
				return errors.New("cannot use xref tables with object streams")
			case entry != nil && entry.Pos >= 0:
				_, err = fmt.Fprintf(w.w, "%010d %05d n\r\n",
					entry.Pos-w.headerOffset, entry.Generation)
			case entry != nil:
				_, err = fmt.Fprintf(w.w, "%010d %05d f\r\n",
					entry.NextFree, entry.Generation)
			default:
				_, err = w.w.Write([]byte("0000000000 65535 f\r\n"))
			}
			if err != nil {
				return err
			}
		}
	}

	_, err = w.w.Write([]byte("trailer\n"))
	if err != nil {
		return err
	}
	err = Format(w.w, w.outputOptions, xRefDict)
	if err != nil {
		return err
	}
	_, err = w.w.Write([]byte{'\n'})
	return err
}

func (w *Writer) writeXRefStream(xRefDict Dict) error {
	ref := w.Alloc()
	// no more object allocations after this point

	xref, runs := w.sectionEntries(ref.Number())

	xRefDict["Type"] = Name("XRef")
	xRefDict["Size"] = Integer(w.nextRef)

	// the stream lists itself; it starts at the current position because
	// its data is assembled in memory before OpenStream is called
	own := &xRefEntry{Pos: w.w.pos}
	if len(runs) != 1 || runs[0].start != 0 || runs[0].count != w.nextRef {
		var index Array
		for _, run := range runs {
			index = append(index, Integer(run.start), Integer(run.count))
		}
		xRefDict["Index"] = index
	}

	// Object numbers without an entry, which occur only in sections listing
	// every number, are free entries which are never reused, as in
	// writeXRefTable.
	fields := func(i uint32) (tp byte, f2, f3 uint64) {
		entry := xref[i]
		switch {
		case i == ref.Number():
			return 1, uint64(own.Pos - w.headerOffset), 0
		case entry == nil:
			return 0, 0, maxGeneration
		case entry.InStream != 0:
			return 2, uint64(entry.InStream.Number()), uint64(entry.Pos)
		case entry.Pos >= 0:
			return 1, uint64(entry.Pos - w.headerOffset), uint64(entry.Generation)
		default:
			return 0, uint64(entry.NextFree), uint64(entry.Generation)
		}
	}

	maxField2 := uint64(0)
	maxField3 := uint64(0)
	for _, run := range runs {
		for i := run.start; i < run.start+run.count; i++ {
			_, f2, f3 := fields(i)
			maxField2 = max(maxField2, f2)
			maxField3 = max(maxField3, f3)
		}
	}
	w2 := (bits.Len64(maxField2) + 7) / 8
	w3 := (bits.Len64(maxField3) + 7) / 8
	W := Array{Integer(1), Integer(w2), Integer(w3)}
	xRefDict["W"] = W

	// Compress the xref stream in memory, to make sure we know the size of the
	// stream before writing the xref stream object.
	filter := FilterFlate{
		Predictor: FlatePredictorPNGUp,
		Columns:   1 + w2 + w3,
	}
	xRefBuf := &bytes.Buffer{}
	wxRaw, err := encodeFilters(w.meta.Version, withDummyClose{xRefBuf}, []Filter{filter})
	if err != nil {
		return err
	}
	wx := bufio.NewWriter(wxRaw)
	for _, run := range runs {
		for i := run.start; i < run.start+run.count; i++ {
			tp, f2, f3 := fields(i)
			err := wx.WriteByte(tp)
			if err != nil {
				return err
			}
			err = encodeInt64(wx, f2, w2)
			if err != nil {
				return err
			}
			err = encodeInt64(wx, f3, w3)
			if err != nil {
				return err
			}
		}
	}
	err = wx.Flush()
	if err != nil {
		return err
	}
	err = wxRaw.Close()
	if err != nil {
		return err
	}
	xRefData := xRefBuf.Bytes()

	name, parms, err := filter.Info(w.meta.Version)
	if err != nil {
		return err
	}
	xRefDict["Filter"] = name
	xRefDict["DecodeParms"] = parms
	xRefDict["Length"] = Integer(len(xRefData))

	swx, err := w.OpenStream(ref, xRefDict)
	if err != nil {
		return err
	}
	_, err = swx.Write(xRefData)
	if err != nil {
		return err
	}
	err = swx.Close()
	return err
}

func encodeInt64(data io.ByteWriter, x uint64, w int) error {
	for i := w - 1; i >= 0; i-- {
		err := data.WriteByte(byte(x >> (i * 8)))
		if err != nil {
			return err
		}
	}
	return nil
}

type xRefSubSection struct {
	Start, Size uint32
}

type xRefEntry struct {
	InStream   Reference
	Pos        int64
	Generation uint16

	// NextFree is the object number of the next entry in the list of free
	// entries (PDF 32000-2:2020, section 7.5.4).  It is only used for free
	// entries.
	NextFree uint32
}

// IsFree reports whether the entry is free.  A nil entry is free.
func (entry *xRefEntry) IsFree() bool {
	return entry == nil || entry.Pos < 0
}
