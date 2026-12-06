// Copyright 2023 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"errors"
	"fmt"
	"io"
	"math"

	"seehuhn.de/go/membudget"
	"seehuhn.de/go/pdf/internal/limits"
)

// Getter represents a PDF file opened for reading.  The interface gives
// read helpers access to indirect objects without committing to a concrete
// reader implementation: it is implemented by Reader, by Writer (for files
// being written incrementally) and by the repair-path adapter in
// sequential.go.  The name is deliberately plain: the interface is wide
// enough to be implemented by all three, and every alternative considered
// (File, Document, ObjectSource) describes one implementation rather than
// the capability.
type Getter interface {
	GetMeta() *MetaInfo

	// Get reads an object from the file.
	//
	// The argument canObjStm specifies whether the object may be read from an
	// object stream.  Normally, this should be set to true.  If canObjStm is
	// false and the object is in an object stream, an error is returned.
	Get(ref Reference, canObjStm bool) (Native, error)
}

// exemptGetter is implemented by getters which store some objects outside
// document encryption.
type exemptGetter interface {
	// isUnencrypted reports whether the object at ref is stored outside
	// document encryption.
	isUnencrypted(ref Reference) bool
}

// Resolve resolves references to indirect objects.
//
// If obj is a [Reference], the function reads the corresponding object from
// the file and returns the result.  If obj is not a [Reference], it is
// returned unchanged.  The function recursively follows chains of references
// until it resolves to a non-reference object.
//
// If a reference loop is encountered, the function returns an error of type
// [MalformedFileError].
func Resolve(r Getter, obj Object) (Native, error) {
	return resolve(r, obj, true)
}

// resolve follows indirect references until it reaches a non-reference object.
// See [resolvePath] for the cycle and depth bounds.  Pass canObjStm=false to
// forbid reading from an object stream (used while resolving stream lengths).
func resolve(r Getter, obj Object, canObjStm bool) (Native, error) {
	n, _, err := resolvePath(r, nil, obj, canObjStm)
	return n, err
}

// getInteger resolves an integer, reading from object streams if needed.
func getInteger(r Getter, obj Object) (Integer, error) {
	resolved, err := resolve(r, obj, true)
	if err != nil {
		return 0, err
	}
	return asInteger(resolved)
}

func getIntegerNoObjStm(r Getter, obj Object) (Integer, error) {
	resolved, err := resolve(r, obj, false)
	if err != nil {
		return 0, err
	}
	return asInteger(resolved)
}

// RawStreamReader returns a reader for the raw stream data after decryption
// but before any filter decoding.  This is used to copy a stream to another
// PDF file while preserving its original encoding.
//
// Each call creates a fresh reader, so streams can be read multiple times.
//
// A leading /Crypt entry of the filter chain is not removed from the stream
// dictionary, but its decryption is applied.
func RawStreamReader(r Getter, x *Stream) (io.ReadCloser, error) {
	recipe, cfName, err := streamCryptRecipe(r, x)
	if err != nil {
		return nil, err
	}
	raw := x.NewReader()
	switch recipe {
	case cryptNone, cryptIdentity:
		return io.NopCloser(raw), nil
	case cryptDefault:
		return x.crypt.decrypt(x.crypt.enc.streamCF(x.embeddedFile), raw)
	case cryptNamed:
		cf, err := x.crypt.enc.namedCF(cfName)
		if err != nil {
			return nil, err
		}
		return x.crypt.decrypt(cf, raw)
	}
	panic("unreachable")
}

// cryptRecipe describes how a stream's on-disk bytes relate to its
// post-decryption form, controlling whether [RawStreamReader] needs to
// decrypt and whether [Copier] can install the source bytes verbatim.
type cryptRecipe int

const (
	// cryptNone: the source document is unencrypted.  On-disk bytes
	// equal post-decryption bytes.
	cryptNone cryptRecipe = iota

	// cryptDefault: the document is encrypted and the stream uses the
	// document's default crypt filter.
	cryptDefault

	// cryptIdentity: the document is encrypted but the stream's filter
	// chain declares /Crypt /Identity at position 0, overriding the
	// default StmF.  On-disk bytes are already plaintext.
	cryptIdentity

	// cryptNamed: the document is encrypted and the stream's filter
	// chain declares /Crypt at position 0, naming a crypt filter other
	// than Identity.
	cryptNamed
)

// streamCryptRecipe classifies how the encryption layer applies to x.
// It is shared between [RawStreamReader] and [Copier] so that both
// paths agree on which streams require decryption.
//
// The returned name is that of the crypt filter selected by a leading
// /Crypt entry, if this is not Identity.  It is reported for unencrypted
// documents too, where the /Crypt entry has no effect.
func streamCryptRecipe(r Getter, x *Stream) (cryptRecipe, Name, error) {
	recipe := cryptDefault
	if x.crypt == nil {
		recipe = cryptNone
	}

	cf, err := leadingCryptFilter(r, x.Dict)
	if err != nil {
		return 0, "", err
	}
	if cf == nil {
		return recipe, "", nil
	}
	name := cryptFilterName(cf)
	if name == "Identity" {
		if recipe == cryptDefault {
			recipe = cryptIdentity
		}
		return recipe, "", nil
	}
	if recipe == cryptDefault {
		recipe = cryptNamed
	}
	return recipe, name, nil
}

// leadingCryptFilter returns the crypt filter selected by a /Crypt entry at
// position 0 of the /Filter chain in dict, or nil if the chain does not
// start with /Crypt.  Only the first entry of the chain is examined: the
// raw stream data depends on nothing else, so the remaining entries need
// not be valid.  This also keeps the common case cheap, since
// /DecodeParms is resolved only for a leading /Crypt entry.
func leadingCryptFilter(r Getter, dict Dict) (CryptFilter, error) {
	filter, err := Resolve(r, dict["Filter"])
	if err != nil {
		return nil, err
	}
	var first Native
	switch f := filter.(type) {
	case Name:
		first = f
	case Array:
		if len(f) == 0 {
			return nil, nil
		}
		first, err = Resolve(r, f[0])
		if err != nil {
			return nil, err
		}
	}
	if first != Name("Crypt") {
		return nil, nil
	}

	parms, err := Resolve(r, decodeParmsEntry(dict))
	if err != nil {
		return nil, err
	}
	p0, err := Resolve(r, alignDecodeParms(filter, parms)[0])
	if err != nil {
		return nil, err
	}
	pDict, _ := p0.(Dict)
	return parseCrypt(pDict)
}

// DecodeStream returns a reader for the stream data with all filters of
// the stream applied.
//
// Each call creates a fresh reader, so streams can be decoded multiple times.
//
// For encrypted PDFs, decryption is applied on-the-fly before any other
// filters.
//
// If the stream dictionary has an /F entry, the data in the PDF file is
// ignored and the stream data is taken from the file which this file
// specification describes.  Where the file specification has an embedded file
// stream, that stream is decoded instead.  Otherwise the external file is
// loaded via [ReaderOptions.ExternalFiles] and decoded with the filters given
// by /FFilter and /FDecodeParms.  External data is never decrypted.  If the
// data cannot be obtained, for example because the external file cannot be
// opened or read, or because the /F entry is not a usable file specification,
// the returned error wraps [ErrExternalUnavailable].
//
// Errors returned by Read on the resulting reader are classified per the
// package-level two-class error model: malformed-content errors are tagged
// [*MalformedFileError] (wrapped by the filter layer), and real failures
// from the underlying byte source propagate unchanged — even when a filter
// layer would otherwise have transformed them (e.g. flate emitting
// [io.ErrUnexpectedEOF]), because a sticky source-error tracker promotes
// the original error at the top of the stack.  The exception is a failure
// to read an external file, which is reported as unavailable data, as above.
func DecodeStream(r Getter, path *CycleCheck, x *Stream) (io.ReadCloser, error) {
	return decodeStream(r, path, x, allFilters, true)
}

// DecodeStreamPartial is like [DecodeStream], but applies only the first n
// filters of the chain which [GetFilters] returns for the stream dictionary.
// The value n must be between 0 and the length of that chain.  Decryption is
// applied for every n, so that for n=0 the result is the encoded data of the
// stream.
//
// This gives access to the data of filters which the caller decodes, for
// example the JPEG 2000 data behind a JPXDecode filter.
func DecodeStreamPartial(r Getter, path *CycleCheck, x *Stream, n int) (io.ReadCloser, error) {
	return decodeStream(r, path, x, n, true)
}

// allFilters is the filter count which makes [decodeStream] apply the whole
// filter chain.
const allFilters = math.MaxInt

// decodeStream implements [DecodeStream] and [DecodeStreamPartial].  If
// canObjStm is false, no reference followed leads into an object stream.
// Object streams are decoded this way, so that decoding one never requires
// reading an object stream.
func decodeStream(r Getter, path *CycleCheck, x *Stream, n int, canObjStm bool) (io.ReadCloser, error) {
	spec, present, err := streamFileSpec(r, path, x.Dict, canObjStm)
	if err != nil {
		return nil, err
	}
	if present {
		return decodeExternalStream(r, path, x, spec, n, canObjStm)
	}
	return decodeInFileStream(r, path, x, n, canObjStm)
}

// decodeInFileStream implements [decodeStream] for the data stored in the
// PDF file, ignoring any /F entry.  Cross-reference streams use this
// directly, since they must not have an /F entry.
func decodeInFileStream(r Getter, path *CycleCheck, x *Stream, n int, canObjStm bool) (io.ReadCloser, error) {
	filters, err := getFilters(r, path, x.Dict["Filter"], decodeParmsEntry(x.Dict), canObjStm)
	if err != nil {
		return nil, err
	}

	v := GetVersion(r)

	src := &sourceErrChecker{r: x.NewReader()}
	var out io.ReadCloser = io.NopCloser(src)

	// per-decode working-memory budget, sized to the raw stream length
	budget := membudget.New(limits.StreamBudget(x.length))

	// A /Crypt entry at position 0 of the filter chain selects the crypt
	// filter, overriding the document default.  In an unencrypted
	// document, or for a stream exempt from encryption, it has no effect.
	var leadingCrypt CryptFilter
	if len(filters) > 0 {
		if cf, ok := filters[0].(CryptFilter); ok {
			leadingCrypt = cf
			filters = filters[1:]
			n-- // the crypt filter counts, but is honoured for every n
		}
	}
	filters = filters[:max(0, min(n, len(filters)))]
	if x.crypt != nil {
		// The per-object key is used for streams with their own Crypt
		// filter as well, see Writer.openStream.
		cf := x.crypt.enc.streamCF(x.embeddedFile)
		if leadingCrypt != nil {
			cf, err = x.crypt.enc.namedCF(cryptFilterName(leadingCrypt))
			if err != nil {
				return nil, err
			}
		}
		out, err = x.crypt.decrypt(cf, out)
		if err != nil {
			return nil, src.promote(err)
		}
	}

	for _, fi := range filters {
		out, err = fi.Decode(v, out, budget)
		if err != nil {
			return nil, src.promote(err)
		}
	}
	return &sourceAwareReader{inner: out, src: src}, nil
}

// sourceErrChecker wraps the raw byte source underlying a decoded PDF
// stream. It is sticky: once a non-EOF error is observed, it is recorded
// and returned by Err() for the rest of the reader's lifetime. The filter
// chain above reads through this wrapper transparently; [sourceAwareReader]
// uses the recorded error to recover source failures that filter layers
// may have replaced with their own error (e.g. flate returning
// [io.ErrUnexpectedEOF] when the source truncates unexpectedly).
type sourceErrChecker struct {
	r      io.Reader
	srcErr error
}

func (s *sourceErrChecker) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && s.srcErr == nil {
		s.srcErr = err
	}
	return n, err
}

// Err returns the sticky non-EOF source error, or nil.
func (s *sourceErrChecker) Err() error { return s.srcErr }

// promote returns the sticky source error if one has been recorded,
// otherwise the supplied err. It is used while the filter chain is
// being constructed, so that a source-level IO failure observed during
// a filter's header read is surfaced to the caller instead of the
// (content-classified) error the filter returns.
func (s *sourceErrChecker) promote(err error) error {
	if s.srcErr != nil {
		return s.srcErr
	}
	return err
}

// sourceAwareReader is the outermost wrapper returned by [DecodeStream].
// When the filter chain produces a non-nil error, it checks whether the
// underlying byte source has recorded an error of its own; if so, the
// source error wins, so real IO failures surface to the caller even when
// an intermediate filter layer has substituted its own content error.
type sourceAwareReader struct {
	inner io.ReadCloser
	src   *sourceErrChecker
}

func (s *sourceAwareReader) Read(p []byte) (int, error) {
	n, err := s.inner.Read(p)
	if err != nil && s.src.srcErr != nil {
		err = s.src.srcErr
	}
	return n, err
}

func (s *sourceAwareReader) Close() error { return s.inner.Close() }

// alignDecodeParms returns the /DecodeParms entries which belong to the
// filters named by filter, one per filter, with nil where the file gives
// none.  The /DecodeParms entry is optional, so a wrongly shaped value is
// dropped rather than failing the read.  A one-element array next to a
// single filter name, or a single dict next to a one-element filter array,
// is used as if it had the correct shape.  Array elements are returned
// unresolved.  The result is empty when filter is neither a name nor an
// array.
func alignDecodeParms(filter, parms Object) Array {
	var n int
	f, filterIsArray := filter.(Array)
	_, filterIsName := filter.(Name)
	switch {
	case filterIsArray:
		n = len(f)
	case filterIsName:
		n = 1
	}
	res := make(Array, n)
	switch p := parms.(type) {
	case Dict:
		if n == 1 {
			res[0] = p
		}
	case Array:
		if filterIsArray || len(p) == 1 {
			copy(res, p)
		}
	}
	return res
}

// GetFilters returns the filters which [DecodeStream] applies to the data of
// a stream with the dictionary dict.
//
// For data stored in the PDF file, these are the filters given by the /Filter
// and /DecodeParms entries.  The abbreviated filter names and the abbreviated
// key /DP, defined for inline images, are accepted, too.  If the dictionary
// has an /F entry, the data is stored elsewhere and the result describes
// that data: the filters are given by /FFilter and /FDecodeParms for an
// external file, and by the dictionary of the embedded file stream where the
// file specification has one.
func GetFilters(r Getter, path *CycleCheck, dict Dict) ([]Filter, error) {
	return dataFilters(r, path, dict, true)
}

// dataFilters implements [GetFilters].  The argument canObjStm is passed on
// to every reference resolved, see [decodeStream].
func dataFilters(r Getter, path *CycleCheck, dict Dict, canObjStm bool) ([]Filter, error) {
	dict, path, external, err := dataDict(r, path, dict, canObjStm)
	if err != nil {
		return nil, err
	}
	if external {
		return externalFilters(r, path, dict, canObjStm)
	}
	return getFilters(r, path, dict["Filter"], decodeParmsEntry(dict), canObjStm)
}

// getFilters converts the values of a filter entry (/Filter or
// /FFilter) and of the matching decode parameters entry into a filter chain.
// The argument canObjStm is passed on to every reference resolved.
func getFilters(r Getter, path *CycleCheck, filterObj, parmsObj Object, canObjStm bool) ([]Filter, error) {
	decodeParams, err := resolve(r, parmsObj, canObjStm)
	if err != nil {
		return nil, err
	}
	filter, err := resolve(r, filterObj, canObjStm)
	if err != nil {
		return nil, err
	}

	var res []Filter
	switch f := filter.(type) {
	case nil:
		// pass
	case Name:
		pa := alignDecodeParms(filter, decodeParams)
		p0, err := resolve(r, pa[0], canObjStm)
		if err != nil {
			return nil, err
		}
		pDict, _ := p0.(Dict)
		filter, err := MakeFilter(f, pDict)
		if err != nil {
			return nil, err
		}
		res = append(res, filter)
	case Array:
		pa := alignDecodeParms(filter, decodeParams)
		for i, fi := range f {
			fi, err := resolve(r, fi, canObjStm)
			if err != nil {
				return nil, err
			}
			name, ok := fi.(Name)
			if !ok {
				return nil, Errorf("wrong type, expected Name but got %T", fi)
			}
			pai, err := resolve(r, pa[i], canObjStm)
			if err != nil {
				return nil, err
			}
			pDict, _ := pai.(Dict)
			filter, err := MakeFilter(name, pDict)
			if err != nil {
				return nil, err
			}
			res = append(res, filter)
		}
	default:
		return nil, Error("invalid /Filter field")
	}

	// Per PDF spec §7.4.10, a Crypt filter must be the first entry in
	// the /Filter array.  Reject malformed input where it appears at
	// any other position: there is no recoverable interpretation of an
	// out-of-position Crypt filter.
	for i, f := range res {
		if _, ok := f.(CryptFilter); ok && i != 0 {
			return nil, &MalformedFileError{
				Err: errors.New("crypt filter must be at position 0 in /Filter"),
			}
		}
	}

	// resolve JBIG2Globals for any JBIG2Decode filters
	for _, f := range res {
		if jf, ok := f.(*FilterJBIG2); ok {
			if err := resolveJBIG2Globals(r, path, jf); err != nil {
				return nil, err
			}
		}
	}

	return res, nil
}

// resolveJBIG2Globals reads the JBIG2Globals stream from the filter's
// DecodeParms dictionary and stores the bytes in the filter.
//
// f.GlobalsRef is preserved after resolution so that callers writing
// the stream back out (without going through [Copier]) can decide
// whether to keep, remap, or drop the reference.
func resolveJBIG2Globals(r Getter, path *CycleCheck, f *FilterJBIG2) error {
	if f.GlobalsRef == nil {
		return nil
	}

	// detect cycles in chains of /JBIG2Globals references
	if ref, isRef := f.GlobalsRef.(Reference); isRef {
		if path.Seen(ref) {
			return &MalformedFileError{
				Err: ErrCycle,
				Loc: []string{"JBIG2Globals " + ref.String()},
			}
		}
		path = &CycleCheck{Ref: ref, Parent: path}
	}

	// resolve the reference to get the stream
	obj, err := resolve(r, f.GlobalsRef, false)
	if err != nil {
		return err
	}
	if obj == nil {
		return nil
	}

	// the globals object should be a stream; read its contents
	stream, ok := obj.(*Stream)
	if !ok {
		return nil
	}
	data, err := ReadAll(r, path, stream, limits.MaxJBIG2GlobalsBytes)
	if err != nil {
		return fmt.Errorf("reading JBIG2Globals: %w", err)
	}
	f.Globals = data
	return nil
}

// GetVersion returns the PDF version used in a PDF file.
func GetVersion(pdf interface{ GetMeta() *MetaInfo }) Version {
	return pdf.GetMeta().Version
}
