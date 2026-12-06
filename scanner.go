// Copyright 2021 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"

	"seehuhn.de/go/pdf/internal/number"
)

const (
	scannerBufSize = 1024
	regexpOverlap  = 64

	// maxScannerNestDepth caps the nesting depth of arrays and dictionaries
	// the scanner will accept.
	maxScannerNestDepth = 256
)

// Per-object size bounds, declared as variables so tests can substitute
// smaller values when exercising the bound checks.  In production, all
// are set well above any value seen in legitimate PDF input.
var (
	// maxStringBytes caps the byte length of string and hex-string objects.
	maxStringBytes = 16 * 1024 * 1024
	// maxNameBytes caps the byte length of name and number tokens.
	// PDF 1.7 requires at least 127 bytes for names.
	maxNameBytes = 4096
	// maxArrayLen caps the number of entries in an array.
	maxArrayLen = 1 << 20
	// maxDictLen caps the number of entries in a dictionary.
	maxDictLen = 64 << 10
)

// endstreamPat matches the spec-conformant terminator for a stream
// whose dictionary is missing /Length: a single EOL byte followed by
// the keyword endstream (PDF 7.3.8.2).  Used by
// [scanner.ReadStreamData] in the recovery path.
var endstreamPat = regexp.MustCompile(`[\r\n]endstream`)

type scanner struct {
	src     io.Reader
	filePos int64 // how far into the reader the start of buf is
	buf     []byte
	pos     int // current position within buf
	used    int // end of valid data within buf

	// fileReader, if set, is the underlying io.ReaderAt for the whole file.
	// This is used to create streamReader instances that can read at
	// absolute file positions.
	fileReader io.ReaderAt

	// GetInt is used to get the length of a stream, when the length is
	// specified as an indirect object.
	getInt getIntFn

	// scalarOnly, when set, makes ReadObject refuse composite objects
	// (dict, array, stream).  It is used while resolving an indirect
	// /Length, where the result must be a scalar integer.  Refusing
	// composites stops ReadObject before it can read a stream body, which
	// prevents the unbounded recursion a cyclic /Length would otherwise
	// cause.
	scalarOnly bool

	nestDepth int

	// ext is passed on to the streams read, see [Stream].
	ext ExternalFiles

	enc         *encryptInfo
	encRef      Reference
	unencrypted map[Reference]bool // objects with no encryption

	// err latches the first non-EOF error returned by src.Read.
	// Once set, refill returns it without re-reading from src.
	err error
}

type getIntFn func(Object) (Integer, error)

func newScanner(r io.Reader, getInt getIntFn, enc *encryptInfo) *scanner {
	return &scanner{
		src:    r,
		buf:    make([]byte, scannerBufSize),
		getInt: getInt,
		enc:    enc,
	}
}

// eofToMalformed turns an end-of-input error into a [MalformedFileError],
// reporting that the named construct is truncated.  Other errors are returned
// unchanged.
func eofToMalformed(err error, what string) error {
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return &MalformedFileError{
			Err: fmt.Errorf("unexpected EOF while reading %s", what),
		}
	}
	return err
}

// CurrentPos returns the current position in the file.
func (s *scanner) CurrentPos() int64 {
	return s.filePos + int64(s.pos)
}

// ReadIndirectObject reads an indirect object, from the object number up to
// and including the "endobj" keyword.  If the input ends before the object is
// complete, a [MalformedFileError] is returned.  If "endobj" is missing but
// other data follows, the object is returned and the scanner position after
// the call is unspecified.
func (s *scanner) ReadIndirectObject() (_ Native, _ Reference, err error) {
	defer func() {
		err = eofToMalformed(err, "indirect object")
	}()

	number, err := s.ReadInteger()
	if err != nil {
		return nil, 0, err
	}
	generation, err := s.ReadInteger()
	if err != nil {
		return nil, 0, err
	}
	err = s.SkipWhiteSpace()
	if err != nil {
		return nil, 0, err
	}

	err = s.SkipString("obj")
	if err != nil {
		return nil, 0, err
	}
	err = s.SkipWhiteSpace()
	if err != nil {
		return nil, 0, err
	}

	if number <= 0 || number >= maxXRefSize || generation < 0 || generation > maxGeneration {
		return nil, 0, &MalformedFileError{
			Err: fmt.Errorf("invalid reference %d %d", number, generation),
		}
	}
	ref := NewReference(uint32(number), uint16(generation))
	if s.unencrypted[ref] {
		// some objects are not encrypted, e.g. xref dictionaries
		s.enc = nil
	} else {
		s.encRef = ref
	}

	// an indirect object with no value is the null object
	var obj Native
	buf, err := s.PeekN(6)
	if err != nil {
		return nil, 0, err
	}
	if !bytes.Equal(buf, []byte("endobj")) {
		obj, err = s.ReadObject()
		if err != nil {
			return nil, 0, err
		}
		err = s.SkipWhiteSpace()
		if err != nil {
			return nil, 0, err
		}
	}

	if a, ok := obj.(Integer); ok {
		// Check whether this is the start of a reference to an indirect
		// object.  If not, the integer is the value of the object.
		buf, err := s.PeekN(6)
		if err != nil {
			return nil, 0, err
		}
		if !bytes.Equal(buf, []byte("endobj")) {
			b, err := s.readReferenceTail()
			if err == nil {
				// A reference to an object which cannot exist is a
				// reference to the null object (PDF 7.3.10).
				if a <= 0 || a >= maxXRefSize || b < 0 || b > maxGeneration {
					obj = nil
				} else {
					obj = NewReference(uint32(a), uint16(b))
				}
			} else if IsReadError(err) {
				return nil, 0, err
			}
		}
	}

	// A missing "endobj" keyword is tolerated if other data follows, since the
	// value has been read in full.  If the input ends within a prefix of the
	// keyword (including the empty prefix), the object may have been
	// truncated, as is the case for a dictionary followed by a prefix of
	// "stream".  A buffer shorter than the keyword means the input has ended.
	buf, err = s.PeekN(6)
	if err != nil {
		return nil, 0, err
	}
	if bytes.Equal(buf, []byte("endobj")) {
		s.pos += len(buf)
	} else if len(buf) < 6 {
		_, isDict := obj.(Dict)
		if bytes.HasPrefix([]byte("endobj"), buf) ||
			isDict && bytes.HasPrefix([]byte("stream"), buf) {
			return nil, 0, &MalformedFileError{
				Err: fmt.Errorf("expected \"endobj\" but found %q", buf),
			}
		}
	}

	return obj, ref, nil
}

// readReferenceTail reads the generation number and the keyword "R" of an
// indirect reference, together with any following white space.
func (s *scanner) readReferenceTail() (Integer, error) {
	b, err := s.ReadInteger()
	if err != nil {
		return 0, err
	}
	err = s.SkipWhiteSpace()
	if err != nil {
		return 0, err
	}
	err = s.SkipString("R")
	if err != nil {
		return 0, err
	}
	err = s.SkipWhiteSpace()
	if err != nil {
		return 0, err
	}
	return b, nil
}

// native converts the result of a typed read to a Native, giving a nil
// interface value on error.
func native[T Native](v T, err error) (Native, error) {
	if err != nil {
		return nil, err
	}
	return v, nil
}

func (s *scanner) ReadObject() (Native, error) {
	buf, err := s.PeekN(len("false") + len("startxref"))
	if err != nil {
		return nil, err
	}

	switch {
	case len(buf) == 0:
		// Test this first, so that we can use buf[0] in the following cases.
		return nil, &MalformedFileError{
			Err: errors.New("unexpected EOF while reading object"),
		}
	case hasKeyword(buf, "null"):
		s.pos += 4
		return nil, nil
	case hasKeyword(buf, "true"):
		s.pos += 4
		return Boolean(true), nil
	case hasKeyword(buf, "false"):
		s.pos += 5
		return Boolean(false), nil
	case buf[0] == '/':
		return native(s.ReadName())
	case buf[0] >= '0' && buf[0] <= '9', buf[0] == '+', buf[0] == '-', buf[0] == '.':
		return s.ReadNumber()
		// It is the caller's responsibility to check whether this is the start
		// of a reference.

	case bytes.HasPrefix(buf, []byte("<<")):
		if s.scalarOnly {
			return nil, &MalformedFileError{Err: errors.New("integer expected, got composite object")}
		}
		dict, err := s.ReadDict()
		if err != nil {
			return nil, err
		}

		// check whether this is the start of a stream
		err = s.SkipWhiteSpace()
		if err != nil && err != io.EOF {
			return nil, err
		}
		buf, _ = s.PeekN(6) // len("stream") == 6
		if !bytes.HasPrefix(buf, []byte("stream")) {
			return dict, nil
		}
		return native(s.ReadStreamData(dict))
	case buf[0] == '(':
		s.pos++
		return native(s.ReadString())
	case buf[0] == '<':
		s.pos++
		return native(s.ReadHexString())
	case buf[0] == '[':
		if s.scalarOnly {
			return nil, &MalformedFileError{Err: errors.New("integer expected, got composite object")}
		}
		s.pos++
		return native(s.ReadArray())
	}

	// A token which is not an object has no value, but the enclosing object
	// can still be read.
	skipped, err := s.skipJunk()
	if err != nil {
		return nil, err
	}
	if skipped {
		return nil, nil
	}

	return nil, &MalformedFileError{
		Err: fmt.Errorf("unexpected character %q", buf[0]),
	}
}

// structuralKeywords are the keywords which end an object or start a new part
// of the file.  Where an object is expected, they show that the enclosing
// array or dictionary is unterminated.
var structuralKeywords = [][]byte{
	[]byte("endobj"),
	[]byte("endstream"),
	[]byte("obj"),
	[]byte("startxref"),
	[]byte("stream"),
	[]byte("trailer"),
	[]byte("xref"),
}

// hasStructuralPrefix reports whether buf starts with a structural keyword.
func hasStructuralPrefix(buf []byte) bool {
	for _, kw := range structuralKeywords {
		if bytes.HasPrefix(buf, kw) {
			return true
		}
	}
	return false
}

// hasKeyword reports whether buf starts with the token kw.  The token ends
// where a delimiter, white space or a structural keyword follows, or where
// the input ends.
func hasKeyword(buf []byte, kw string) bool {
	if !bytes.HasPrefix(buf, []byte(kw)) {
		return false
	}
	rest := buf[len(kw):]
	return len(rest) == 0 || class[rest[0]] != regular || hasStructuralPrefix(rest)
}

// skipJunk skips a run of regular characters at the current position and
// reports whether there was one.  A run which starts with a structural
// keyword is left in place.
func (s *scanner) skipJunk() (bool, error) {
	buf, err := s.PeekN(len("startxref"))
	if err != nil {
		return false, err
	}
	if len(buf) == 0 || class[buf[0]] != regular || hasStructuralPrefix(buf) {
		return false, nil
	}
	err = s.skipRegular()
	return err == nil, err
}

// skipRegular skips a run of regular characters.
func (s *scanner) skipRegular() error {
	err := s.ScanBytes(func(b byte) bool {
		return class[b] == regular
	})
	if err == io.EOF {
		err = nil
	}
	return err
}

// ReadInteger reads an integer, optionally preceded by white space.
func (s *scanner) ReadInteger() (Integer, error) {
	err := s.SkipWhiteSpace()
	if err != nil {
		return 0, err
	}

	first := true
	overflow := false
	var res []byte
	err = s.ScanBytes(func(b byte) bool {
		if first && (b == '+' || b == '-') {
			// ok
		} else if b >= '0' && b <= '9' {
			// ok
		} else {
			return false
		}
		first = false
		if len(res) < maxNameBytes {
			res = append(res, b)
		} else {
			overflow = true
		}
		return true
	})
	if err != nil && err != io.EOF {
		return 0, err
	}
	if overflow {
		return 0, &MalformedFileError{Err: errors.New("integer too long")}
	}

	x, err := strconv.ParseInt(string(res), 10, 64)
	if err != nil {
		return 0, &MalformedFileError{Err: errors.New("malformed integer")}
	}
	return Integer(x), nil
}

// ReadNumber reads an integer or real number.  Besides the PDF syntax for
// numbers, the PostScript exponential format ("6.02E23") and radix format
// ("16#FFFE") are accepted.
//
// A numeric token with no PDF value yields a null object: the token has been
// consumed in full, so the enclosing object can still be read.  This is the
// case for a token which is too long to record, which is outside the range of
// its type, or which continues with characters that are not part of a number.
// One of the keywords "R", "true", "false" and "null", or a structural keyword
// such as "endobj", may follow a number without white space in between.
func (s *scanner) ReadNumber() (Native, error) {
	overflow := false
	var res []byte
	record := func(b byte) {
		if len(res) < maxNameBytes {
			res = append(res, b)
		} else {
			overflow = true
		}
	}

	// decimal part
	hasDot := false
	first := true
	err := s.ScanBytes(func(b byte) bool {
		if !hasDot && b == '.' {
			hasDot = true
		} else if first && (b == '+' || b == '-') {
			// ok
		} else if b >= '0' && b <= '9' {
			// ok
		} else {
			return false
		}
		first = false
		record(b)
		return true
	})
	if err != nil && err != io.EOF {
		return nil, err
	}

	// exponent or radix part
	buf, err := s.PeekN(3)
	if err != nil {
		return nil, err
	}
	if n := exponentPrefix(buf); n > 0 {
		for _, b := range buf[:n] {
			record(b)
		}
		s.pos += n
		err = s.ScanBytes(func(b byte) bool {
			if b < '0' || b > '9' {
				return false
			}
			record(b)
			return true
		})
		if err != nil && err != io.EOF {
			return nil, err
		}
	} else if len(buf) > 0 && buf[0] == '#' {
		record('#')
		s.pos++
		err = s.scanRadixDigits(record)
		if err != nil {
			return nil, err
		}
	}

	// The token ends here only if a delimiter, white space or a keyword
	// follows.
	buf, err = s.PeekN(len("false") + len("startxref"))
	if err != nil {
		return nil, err
	}
	if len(buf) > 0 && class[buf[0]] == regular && !hasNumberSuffix(buf) && !hasStructuralPrefix(buf) {
		err = s.skipRegular()
		return nil, err
	}

	if overflow {
		return nil, nil
	}
	switch kind, i, x := number.Parse(res); kind {
	case number.Integer:
		return Integer(i), nil
	case number.Real:
		return Real(x), nil
	default:
		return nil, nil
	}
}

// scanRadixDigits reads the digits of a radix number, i.e. the letters and
// digits after "#".  The digits end before a structural keyword, since
// letters such as those in "endobj" could otherwise be taken as digits.
func (s *scanner) scanRadixDigits(record func(byte)) error {
	for {
		buf, err := s.PeekN(len("startxref"))
		if err != nil {
			return err
		}
		if len(buf) == 0 || hasStructuralPrefix(buf) {
			return nil
		}
		c := buf[0]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return nil
		}
		record(c)
		s.pos++
	}
}

// exponentPrefix returns the length of the start of an exponent at the
// beginning of buf: the letter "e" or "E", an optional sign and one digit.
// The result is 0 if buf does not start with an exponent.
func exponentPrefix(buf []byte) int {
	if len(buf) < 2 || buf[0] != 'e' && buf[0] != 'E' {
		return 0
	}
	n := 1
	if buf[n] == '+' || buf[n] == '-' {
		n++
	}
	if n >= len(buf) || buf[n] < '0' || buf[n] > '9' {
		return 0
	}
	return n + 1
}

// hasNumberSuffix reports whether buf starts with a keyword which may follow
// a number without white space in between.
func hasNumberSuffix(buf []byte) bool {
	for _, kw := range []string{"R", "true", "false", "null"} {
		if hasKeyword(buf, kw) {
			return true
		}
	}
	return false
}

// ReadString reads a ()-delimited string, starting after the opening bracket.
func (s *scanner) ReadString() (_ String, err error) {
	defer func() {
		err = eofToMalformed(err, "String")
	}()

	var res []byte
	bracketLevel := 1 // we are already inside the opening "("
	ignoreLF := false
	for {
		if len(res) >= maxStringBytes {
			return nil, &MalformedFileError{
				Err: errors.New("string too long"),
			}
		}
		b, err := s.ReadByte()
		if err != nil {
			return nil, err
		}
		if ignoreLF {
			ignoreLF = false
			if b == '\n' {
				continue
			}
		}
		switch b {
		case '(':
			bracketLevel++
			res = append(res, b)
		case ')':
			bracketLevel--
			if bracketLevel == 0 {
				res, err = s.decryptString(res)
				if err != nil {
					return nil, err
				}
				return String(res), nil
			}
			res = append(res, b)
		case '\\':
			esc, err := s.ReadByte()
			if err != nil {
				return nil, err
			}
			switch esc {
			case 'n':
				res = append(res, '\n')
			case 'r':
				res = append(res, '\r')
			case 't':
				res = append(res, '\t')
			case 'b':
				res = append(res, '\b')
			case 'f':
				res = append(res, '\f')
			case '\n':
				// line continuation
			case '\r':
				// line continuation; ignore an immediately following LF
				ignoreLF = true
			case '0', '1', '2', '3', '4', '5', '6', '7':
				oct := esc - '0'
				for range 2 {
					buf, err := s.PeekN(1)
					if err != nil && err != io.EOF {
						return nil, err
					}
					if len(buf) == 0 || buf[0] < '0' || buf[0] > '7' {
						break
					}
					oct = oct*8 + (buf[0] - '0')
					s.pos++
				}
				res = append(res, oct)
			default:
				res = append(res, esc)
			}
		case '\r':
			// unescaped CR or CR+LF, normalised to LF per PDF 7.3.4.2
			res = append(res, '\n')
			ignoreLF = true
		default:
			res = append(res, b)
		}
	}
}

// ReadHexString reads a <>-delimited string, starting after the opening
// angled bracket.
func (s *scanner) ReadHexString() (String, error) {
	raw, err := s.readHexBytes()
	if err != nil {
		return nil, err
	}
	res, err := s.decryptString(raw)
	if err != nil {
		return nil, err
	}
	return String(res), nil
}

// readHexBytes reads the bytes of a hex string, without decryption.
func (s *scanner) readHexBytes() (res []byte, err error) {
	defer func() {
		err = eofToMalformed(err, "hex String")
	}()

	var hexVal byte
	first := true
	tooLong := false
	err = s.ScanBytes(func(b byte) bool {
		var d byte
		if b >= '0' && b <= '9' {
			d = b - '0'
		} else if b >= 'A' && b <= 'F' {
			d = b - 'A' + 10
		} else if b >= 'a' && b <= 'f' {
			d = b - 'a' + 10
		} else if b == '>' {
			return false
		} else {
			return true
		}
		if first {
			hexVal = d
		} else {
			if len(res) >= maxStringBytes {
				tooLong = true
				return false
			}
			res = append(res, 16*hexVal+d)
		}
		first = !first
		return true
	})
	if err != nil {
		return nil, err
	}
	if tooLong {
		return nil, &MalformedFileError{
			Err: errors.New("hex string too long"),
		}
	}
	if !first {
		res = append(res, 16*hexVal)
	}

	err = s.SkipString(">")
	if err != nil {
		return nil, err
	}

	return res, nil
}

// decryptString decrypts the raw bytes of a string, if the file is encrypted.
//
// A string which cannot be decrypted is returned unchanged.  The key is
// already authenticated, so a length which rules out AES ciphertext (fewer
// than 32 bytes, or not a multiple of 16) or invalid padding means the
// writer stored the string as plaintext; its bytes are the best reading
// available.
func (s *scanner) decryptString(raw []byte) ([]byte, error) {
	if s.enc == nil || s.encRef == 0 {
		return raw, nil
	}
	res, err := s.enc.DecryptBytes(s.encRef, raw)
	if errors.Is(err, errCorrupted) || IsMalformed(err) {
		return raw, nil
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

// ReadName reads a PDF name object.
func (s *scanner) ReadName() (Name, error) {
	err := s.SkipString("/")
	if err != nil {
		return "", err
	}

	var res []byte
	for {
		buf, err := s.PeekN(1)
		if err != nil && err != io.EOF {
			return "", err
		}
		if len(buf) == 0 {
			break
		}
		if len(res) >= maxNameBytes {
			return "", &MalformedFileError{
				Err: errors.New("name too long"),
			}
		}
		b := buf[0]
		if b == '#' {
			if b, ok := s.tryHex(); ok {
				res = append(res, b)
				continue
			}
			// PDF 7.3.5: when "#" is not followed by two hex digits,
			// treat the "#" as a literal character.
			res = append(res, '#')
		} else if class[b] != regular {
			break
		} else {
			res = append(res, b)
		}
		s.pos++
	}

	return Name(res), nil
}

// tryHex peeks at "#" and the two bytes after it. If both are valid hex
// digits it consumes all three bytes and returns the decoded byte. Otherwise
// it returns (0, false) without consuming.
func (s *scanner) tryHex() (byte, bool) {
	buf, _ := s.PeekN(3)
	if len(buf) != 3 {
		return 0, false
	}
	hi := hexDigit(buf[1])
	lo := hexDigit(buf[2])
	if hi == 255 || lo == 255 {
		return 0, false
	}
	// a name cannot contain a NUL byte, so "#00" stays literal
	if hi == 0 && lo == 0 {
		return 0, false
	}
	s.pos += 3
	return hi<<4 | lo, true
}

func hexDigit(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	}
	return 255
}

// ReadArray reads an array, starting after the opening "[".
func (s *scanner) ReadArray() (array Array, err error) {
	defer func() {
		if err != nil {
			err = Wrap(eofToMalformed(err, "Array"), fmt.Sprintf("byte %d", s.CurrentPos()))
		}
	}()

	if s.nestDepth >= maxScannerNestDepth {
		return nil, &MalformedFileError{
			Err: errors.New("nesting depth exceeded"),
		}
	}
	s.nestDepth++
	defer func() { s.nestDepth-- }()

	// At this point we already have read the opening "[",
	// so we don't want to return nil.
	array = Array{}

	integersSeen := 0
	for {
		err = s.SkipWhiteSpace()
		if err != nil {
			return nil, err
		}

		var buf []byte
		buf, err = s.PeekN(1)
		if err != nil {
			return nil, err
		}
		if buf[0] == ']' {
			break
		}
		if integersSeen >= 2 && buf[0] == 'R' {
			s.pos++
			k := len(array)
			a := array[k-2].(Integer)
			b := array[k-1].(Integer)
			if a <= 0 || a >= maxXRefSize || b < 0 || b > maxGeneration {
				array = append(array[:k-2], nil)
			} else {
				array = append(array[:k-2], NewReference(uint32(a), uint16(b)))
			}
			integersSeen = 0
			continue
		}

		var obj Native
		obj, err = s.ReadObject()
		if err != nil {
			return nil, err
		}

		if _, isInt := obj.(Integer); isInt {
			integersSeen++
		} else {
			integersSeen = 0
		}

		if len(array) >= maxArrayLen {
			return nil, &MalformedFileError{
				Err: errors.New("array too long"),
			}
		}
		array = append(array, obj)
	}
	s.pos++ // we have already seen the closing "]"

	return array, nil
}

// ReadDict reads a PDF dictionary.
//
// Entries whose value is null, or a token which reads as null, are omitted
// from the result, and so is a final key with no value.  A token of regular
// characters where a key is expected is skipped.
func (s *scanner) ReadDict() (dict Dict, err error) {
	defer func() {
		if err != nil {
			err = Wrap(eofToMalformed(err, "Dict"), fmt.Sprintf("byte %d", s.CurrentPos()))
		}
	}()

	if s.nestDepth >= maxScannerNestDepth {
		return nil, &MalformedFileError{
			Err: errors.New("nesting depth exceeded"),
		}
	}
	s.nestDepth++
	defer func() { s.nestDepth-- }()

	err = s.SkipString("<<")
	if err != nil {
		return nil, err
	}
	err = s.SkipWhiteSpace()
	if err != nil {
		return nil, err
	}

	dict = make(map[Name]Object)
	var rawContents []byte // undecrypted hex /Contents, for signature dicts
	for {
		// a stray token between entries is skipped
		var skipped bool
		skipped, err = s.skipJunk()
		if err != nil {
			return nil, err
		}
		if skipped {
			err = s.SkipWhiteSpace()
			if err != nil {
				return nil, err
			}
			continue
		}

		var key Name
		key, err = s.ReadName()
		if IsMalformed(err) {
			break
		} else if err != nil {
			return nil, err
		}

		err = s.SkipWhiteSpace()
		if err != nil {
			return nil, err
		}

		var val Object
		if key == "Contents" {
			rawContents = nil // a duplicate key replaces an earlier value
		}

		// a key without a value is the same as an absent entry
		var buf []byte
		buf, err = s.PeekN(2)
		if err != nil {
			return nil, err
		}
		if bytes.Equal(buf, []byte(">>")) {
			delete(dict, key)
			break
		}

		if key == "Contents" && s.enc != nil && s.encRef != 0 {
			if len(buf) == 2 && buf[0] == '<' && buf[1] != '<' {
				s.pos++
				rawContents, err = s.readHexBytes()
				if err != nil {
					return nil, err
				}
				var dec []byte
				dec, err = s.decryptString(rawContents)
				if err != nil {
					return nil, err
				}
				val = String(dec)
			}
		}
		if val == nil {
			val, err = s.ReadObject()
			if err != nil {
				return nil, err
			}
		}
		err = s.SkipWhiteSpace()
		if err != nil {
			return nil, err
		}

		// If we found an integer, check whether this is a reference to an
		// indirect object.
		if a, isInt := val.(Integer); isInt {
			buf, err := s.PeekN(1)
			if err != nil {
				return nil, err
			}
			if len(buf) == 0 {
				return nil, io.ErrUnexpectedEOF
			}
			if c := buf[0]; c >= '0' && c <= '9' || c == '+' || c == '-' {
				// Anything other than the tail of a reference is a stray
				// token, which is skipped.
				b, err := s.ReadInteger()
				if err == nil {
					err = s.SkipWhiteSpace()
					if err != nil {
						return nil, err
					}
					buf, err := s.PeekN(1)
					if err != nil {
						return nil, err
					}
					if len(buf) > 0 && buf[0] == 'R' {
						s.pos++
						err = s.SkipWhiteSpace()
						if err != nil {
							return nil, err
						}
						if a <= 0 || a >= maxXRefSize || b < 0 || b > maxGeneration {
							val = nil
						} else {
							val = NewReference(uint32(a), uint16(b))
						}
					}
				} else if !IsMalformed(err) {
					return nil, err
				} else if err = s.SkipWhiteSpace(); err != nil {
					return nil, err
				}
			}
		}

		// a null value is the same as an absent entry (PDF 7.3.7)
		if val == nil {
			delete(dict, key)
			continue
		}

		if _, exists := dict[key]; !exists && len(dict) >= maxDictLen {
			return nil, &MalformedFileError{
				Err: errors.New("dictionary too large"),
			}
		}
		dict[key] = val
	}
	err = s.SkipString(">>")
	if err != nil {
		return nil, err
	}

	// the hex /Contents of a signature dictionary is not encrypted (7.6.2)
	if _, ok := dict["Contents"].(String); ok && rawContents != nil && isSignatureDict(dict) {
		dict["Contents"] = String(rawContents)
	}

	return dict, nil
}

// ReadStreamData reads the data of a PDF Stream, starting after the Dict.
func (s *scanner) ReadStreamData(dict Dict) (stm *Stream, err error) {
	defer func() {
		if err != nil {
			err = Wrap(eofToMalformed(err, "Stream"), fmt.Sprintf("byte %d", s.CurrentPos()))
		}
	}()

	// /Length is required, but real-world PDFs (and fuzz mutations) omit it,
	// give an indirect length that cannot be resolved, or give a plainly wrong
	// value.  Resolve a candidate here; a missing or unusable one is treated as
	// unknown and the stream extent is recovered by scanning for endstream.
	lengthObj, hasLength := dict["Length"]
	declared := int64(-1)
	if hasLength {
		if n, err := s.getInt(lengthObj); err == nil && n >= 0 {
			declared = int64(n)
		}
	}

	err = s.SkipString("stream")
	if err != nil {
		return nil, err
	}

	// tolerate spaces or tabs before the EOL; the data starts after it
	err = s.ScanBytes(func(b byte) bool { return b == ' ' || b == '\t' })
	if err != nil {
		return nil, err
	}

	buf, err := s.PeekN(2)
	if err != nil {
		return nil, err
	}
	if len(buf) >= 1 && buf[0] == '\n' {
		s.pos++
	} else if len(buf) >= 2 && buf[0] == '\r' && buf[1] == '\n' {
		s.pos += 2
	} else if len(buf) >= 1 && buf[0] == '\r' {
		// not allowed by the spec, but seen in the wild
		s.pos++
	} else {
		return nil, &MalformedFileError{
			Err: errors.New("stream does not start with newline"),
		}
	}

	origReader := s.fileReader
	if origReader == nil {
		return nil, &MalformedFileError{
			Err: errors.New("cannot read stream data"),
		}
	}
	start := s.CurrentPos()

	var crypt *filterCrypt
	if s.enc != nil {
		crypt = &filterCrypt{enc: s.enc, ref: s.encRef}
	} else if name, err := leadingCryptName(dict); err != nil || (name != "" && name != "Identity") {
		// an unencrypted file has no named crypt filters, so the entry
		// is dropped; Identity is kept, since it changes nothing
		stripLeadingCrypt(dict)
	}

	var l int64
	if declared >= 0 && endstreamAt(origReader, start+declared) {
		l = declared
		err = s.Discard(l)
		if err != nil {
			return nil, err
		}
		err = s.SkipWhiteSpace()
		if err != nil {
			return nil, err
		}
		err = s.SkipString("endstream")
		if err != nil {
			return nil, err
		}
	} else {
		// missing or unusable /Length: recover by scanning forward for a
		// spec-conformant EOL+endstream (PDF 7.3.8.2); matching only when
		// preceded by an EOL byte avoids cutting streams whose content
		// contains the substring "endstream"
		eolPos, _, err := s.Find(endstreamPat)
		if err != nil {
			return nil, err
		}
		l = eolPos - start
		l = trimTrailingEOL(origReader, start, l)
	}

	// /Length describes one serialisation of the stream rather than the
	// stream itself, and the value above may have been repaired or recovered.
	// Keeping it in the dictionary would leave two copies of the same fact
	// which can disagree, so the recovered extent is the only one we keep;
	// the writer computes /Length afresh.  See [Stream.Length].
	delete(dict, "Length")

	return &Stream{
		Dict:         dict,
		data:         origReader,
		start:        start,
		length:       l,
		crypt:        crypt,
		ext:          s.ext,
		embeddedFile: dict["Type"] == Name("EmbeddedFile"),
	}, nil
}

// trimTrailingEOL returns length with any single trailing \n, \r, or
// \r\n removed.  The bytes before "endstream" are an EOL per spec
// (PDF 7.3.8.2) and must not be considered part of the stream
// content.
func trimTrailingEOL(r io.ReaderAt, start, length int64) int64 {
	if length <= 0 {
		return length
	}
	var probe [2]byte
	readAt := start + length - int64(len(probe))
	readLen := len(probe)
	if readAt < start {
		readAt = start
		readLen = int(length)
	}
	n, _ := r.ReadAt(probe[:readLen], readAt)
	if n == 0 {
		return length
	}
	switch probe[n-1] {
	case '\n':
		length--
		if n >= 2 && probe[n-2] == '\r' {
			length--
		}
	case '\r':
		length--
	}
	return length
}

// endstreamAt reports whether the bytes at absolute offset pos, after any run
// of PDF whitespace, begin with the "endstream" keyword.  ReadStreamData uses
// it to confirm a declared /Length before trusting it; a length that fails
// this check is treated as broken and the stream extent is recovered by
// scanning for endstream instead.
func endstreamAt(r io.ReaderAt, pos int64) bool {
	var buf [64]byte
	for {
		n, _ := r.ReadAt(buf[:], pos)
		i := 0
		for i < n && class[buf[i]] == space {
			i++
		}
		if i < n {
			pos += int64(i)
			break
		}
		if n < len(buf) {
			return false // reached EOF inside the whitespace run
		}
		pos += int64(n)
	}
	var kw [9]byte // len("endstream")
	n, _ := r.ReadAt(kw[:], pos)
	return n == len(kw) && string(kw[:]) == "endstream"
}

// PeekN returns a view of the next n bytes of input from the scanner's buffer.
// The argument n must not exceed scannerBufSize.
// If an EOF is encountered before n bytes can be read, the function returns
// the remaining bytes without an error code.
func (s *scanner) PeekN(n int) ([]byte, error) {
	if n > scannerBufSize {
		panic("peek window too large")
	}

	var err error
	if s.pos+n > s.used {
		err = s.refill()
	}

	if s.pos+n > s.used {
		return s.buf[s.pos:s.used], err
	}

	return s.buf[s.pos : s.pos+n], nil
}

// ReadByte returns the next byte from the input, consuming it. It returns
// io.EOF if no more input is available.
func (s *scanner) ReadByte() (byte, error) {
	buf, err := s.PeekN(1)
	if err != nil && err != io.EOF {
		return 0, err
	}
	if len(buf) == 0 {
		return 0, io.EOF
	}
	c := buf[0]
	s.pos++
	return c, nil
}

func (s *scanner) Discard(n int64) error {
	if n < 0 {
		panic(fmt.Sprintf("negative discard offset %d", n))
	}
	unread := int64(s.used - s.pos)
	if n <= unread {
		s.pos += int(n)
		return nil
	}

	n -= unread
	s.filePos += int64(s.used)
	s.pos = 0
	s.used = 0

	n, err := io.CopyN(io.Discard, s.src, n)
	s.filePos += n
	return err
}

// ScanBytes iterates over the bytes of s until `accept()` returns false. The
// scanner position after the call returns is the byte for which `accept()`
// returned false; the next read will start with this byte.
// If the end of the input is reached before `accept()` returns false,
// `ScanBytes` returns io.EOF.
func (s *scanner) ScanBytes(accept func(b byte) bool) error {
	empty := true
	for {
		for s.pos < s.used {
			if !accept(s.buf[s.pos]) {
				return nil
			}
			s.pos++
			empty = false
		}
		err := s.refill()
		if err == io.EOF && !empty {
			return nil
		}
		if s.used == 0 {
			if err == nil {
				err = io.EOF
			}
			return err
		}
	}
}

// SkipWhiteSpace skips over all whitespace characters until the next
// non-whitespace character. If the end of the input is reached, the function
// returns io.EOF.
func (s *scanner) SkipWhiteSpace() error {
	isComment := false
	return s.ScanBytes(func(b byte) bool {
		if isComment {
			if b == '\r' || b == '\n' {
				isComment = false
			}
		} else if b == '%' {
			isComment = true
		} else {
			return class[b] == space
		}
		return true
	})
}

// SkipString skips over the given string.
// If the string is not found, the function returns a MalformedFileError.
func (s *scanner) SkipString(pat string) error {
	patBytes := []byte(pat)
	n := len(patBytes)
	buf, err := s.PeekN(n)
	if err != nil {
		return err
	}
	if !bytes.Equal(buf, patBytes) {
		return &MalformedFileError{
			Err: fmt.Errorf("expected %q but found %q", pat, string(buf)),
		}
	}
	s.pos += n
	return nil
}

func (s *scanner) SkipAfter(pat string) error {
	patBytes := []byte(pat)
	n := len(patBytes)
	if n > scannerBufSize {
		panic("SkipAfter target string too long")
	}

	for {
		idx := bytes.Index(s.buf[s.pos:s.used], patBytes)
		if idx >= 0 {
			s.pos += idx + n
			return nil
		}
		s.pos = s.used
		err := s.refill()
		if err != nil {
			return err
		}
		if s.used == 0 {
			return io.EOF
		}
	}
}

// Find returns the next non-overlapping occurrence of the regular expression pat
// in the file. It returns the position of the match, and the submatches as
// returned by regexp.FindStringSubmatch.
func (s *scanner) Find(pat *regexp.Regexp) (int64, []string, error) {
	for {
		// search for a match in the current buffer
		m := pat.FindSubmatchIndex(s.buf[s.pos:s.used])
		if m != nil {
			matchPos := s.filePos + int64(s.pos+m[0])

			// found a match
			res := make([]string, len(m)/2)
			for i := range res {
				a, b := m[2*i], m[2*i+1]
				if a >= 0 && b > a {
					res[i] = string(s.buf[s.pos+a : s.pos+b])
				}
			}

			s.pos += m[1]
			return matchPos, res, nil
		}

		// There are no more matches in the current buffer, so we read more data.
		// We need to be prepared for a partial match at the end of the buffer.
		nextPos := s.used - regexpOverlap
		if nextPos > s.pos {
			s.pos = nextPos
		}
		endBefore := s.used
		err := s.refill()
		if err != nil {
			return 0, nil, err
		}
		endAfter := s.used
		if endBefore < scannerBufSize && endBefore == endAfter {
			return 0, nil, io.EOF
		}
	}
}

// refill discards the read part of the buffer and reads as much new data as
// possible.  Once the end of file is reached, s.used will be smaller than the
// buffer size, but no error will be returned.  Non-EOF errors from src.Read
// are latched in s.err and returned on every subsequent call.
func (s *scanner) refill() error {
	if s.err != nil {
		return s.err
	}

	// move the remaining data to the beginning of the buffer
	s.filePos += int64(s.pos)
	copy(s.buf, s.buf[s.pos:s.used])
	s.used -= s.pos
	s.pos = 0

	// try to read more data
	n, err := io.ReadFull(s.src, s.buf[s.used:])
	s.used += n

	if err == io.EOF || err == io.ErrUnexpectedEOF {
		err = nil
	} else if err != nil {
		s.err = err
		if n > 0 {
			err = nil
		}
	}
	return err
}

type streamReader struct {
	r     io.ReaderAt
	start int64
	pos   int64
	end   int64
}

func (r *streamReader) Read(buf []byte) (int, error) {
	if r.pos >= r.end {
		return 0, io.EOF
	}
	if int64(len(buf)) > r.end-r.pos {
		buf = buf[:r.end-r.pos]
	}
	n, err := r.r.ReadAt(buf, r.pos)
	r.pos += int64(n)
	if err == io.EOF {
		if n > 0 {
			err = nil
		}
	}
	return n, err
}

func (r *streamReader) Seek(offset int64, whence int) (int64, error) {
	var abs int64
	switch whence {
	case io.SeekStart:
		abs = r.start + offset
	case io.SeekCurrent:
		abs = r.pos + offset
	case io.SeekEnd:
		abs = r.end + offset
	default:
		return 0, errors.New("invalid whence")
	}

	if abs < r.start {
		abs = r.start
	} else if abs > r.end {
		abs = r.end
	}

	r.pos = abs
	return abs - r.start, nil
}

type characterClass byte

const (
	regular characterClass = iota
	space
	delimiter
)

// class classifies each byte per PDF 2.0 section 7.2.3 (whitespace and
// delimiters).
// regular is the zero value, so unlisted bytes are regular by default.
var class = [256]characterClass{
	0:   space,
	9:   space,
	10:  space,
	12:  space,
	13:  space,
	32:  space,
	'(': delimiter,
	')': delimiter,
	'<': delimiter,
	'>': delimiter,
	'[': delimiter,
	']': delimiter,
	'/': delimiter,
	'%': delimiter,
}
