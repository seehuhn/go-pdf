// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"seehuhn.de/go/membudget"
	"seehuhn.de/go/pdf/internal/limits"
)

// PDF 2.0 sections: 7.3.8.2 7.11

// ExternalFiles gives access to files which a PDF file refers to but does
// not contain.
//
// File names in a PDF file are relative to the location of the PDF file
// itself.  Only the caller knows this location, so the implementation
// resolves relative names.  An implementation may refuse a request for any
// reason by returning an error.  Where applicable, the error should wrap
// [fs.ErrNotExist] or [fs.ErrPermission].
//
// A [Reader] may be used from several goroutines at the same time, so an
// implementation must be safe for concurrent use.
type ExternalFiles interface {
	// OpenExternal opens the file described by ref.  The returned file is a
	// regular file, and the caller closes it.  Only as many bytes as the
	// file's Stat method reports are read.
	OpenExternal(ref *ExternalRef) (fs.File, error)
}

// ExternalRef describes a file which a PDF file refers to.
type ExternalRef struct {
	// Name is the name of the file, in the syntax of PDF file specifications:
	// components are separated by "/", and a name starting with "/" is
	// absolute.  A relative name is relative to the location of the
	// referring file.  If IsURL is set, Name is a URL.
	Name string

	// IsURL indicates that Name is a URL (file system /URL).
	IsURL bool

	// ID is the file identifier, a pair of byte strings, or nil if the file
	// specification gives none.
	ID []String

	// Volatile indicates that the file changes frequently and must not
	// be cached.
	Volatile bool

	// Use describes what the data is used for.
	Use ExternalUse
}

// ExternalUse describes what the data of an external file is used for.
// The zero value is not a valid use.
type ExternalUse int

const (
	// ExternalStreamData is the data of a stream which is stored
	// in an external file.
	ExternalStreamData ExternalUse = iota + 1

	// ExternalMedia is media content, for example the clip of a rendition.
	ExternalMedia
)

// ErrExternalUnavailable is returned (wrapped) when the data of an external
// file cannot be obtained, for example because no [ExternalFiles] was given,
// because it refused the request or failed to read the file, or because the
// file specification cannot be used.
//
// The error returned also wraps a [*MalformedFileError]: the file refers to
// data which it does not provide, so that a permissive reader treats the
// data as absent, see [Optional].
var ErrExternalUnavailable = errors.New("external file not available")

// externalUnavailable returns the error for external data which cannot be
// obtained.  The arguments describe the cause, as for [fmt.Errorf].
func externalUnavailable(format string, args ...any) error {
	args = append([]any{ErrExternalUnavailable}, args...)
	return &MalformedFileError{Err: fmt.Errorf("%w: "+format, args...)}
}

// OpenExternal opens the file which ref describes, using ext, and returns a
// reader for its contents.  The reader yields as many bytes as the Stat
// method of the opened file reports, and the caller closes it.
//
// If ext is nil, or if the file cannot be opened or read, the error wraps
// [ErrExternalUnavailable].  This includes the errors returned by Read.
func OpenExternal(ext ExternalFiles, ref *ExternalRef) (io.ReadCloser, error) {
	file, err := openExternal(ext, ref)
	if err != nil {
		return nil, err
	}
	return file, nil
}

// externalReader reads the contents of an external file, see [OpenExternal].
type externalReader struct {
	file fs.File
	r    io.Reader
	size int64
}

// openExternal implements [OpenExternal].  The size of the file is recorded,
// so that resource limits can be set in proportion to it.
func openExternal(ext ExternalFiles, ref *ExternalRef) (*externalReader, error) {
	if ext == nil {
		return nil, externalUnavailable("%q", ref.Name)
	}
	file, err := ext.OpenExternal(ref)
	if err != nil {
		return nil, externalUnavailable("%w", err)
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, externalUnavailable("%w", err)
	}
	size := info.Size()
	// a file which grows while it is read yields only its original size
	return &externalReader{file: file, r: io.LimitReader(file, size), size: size}, nil
}

func (e *externalReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil && err != io.EOF {
		err = externalUnavailable("%w", err)
	}
	return n, err
}

func (e *externalReader) Close() error {
	return e.file.Close()
}

type fsExternalFiles struct {
	fsys fs.FS
}

// FSExternalFiles returns an [ExternalFiles] which serves files from fsys.
//
// Only relative names are served.  Empty and "." components are ignored.
// URLs, absolute names, empty names, names with a ".." component and names
// containing a backslash are refused with a [*fs.PathError] wrapping
// [fs.ErrPermission].  In PDF, a backslash escapes a "/" inside a name
// component, which has no counterpart in [fs.FS].  Names of directories and
// of other files which are not regular files are refused with a
// [*fs.PathError] wrapping [fs.ErrInvalid].
//
// To confine access to a directory tree, including symbolic links, use
//
//	root, err := os.OpenRoot(dir)
//	...
//	ext := pdf.FSExternalFiles(root.FS())
func FSExternalFiles(fsys fs.FS) ExternalFiles {
	return &fsExternalFiles{fsys: fsys}
}

func (e *fsExternalFiles) OpenExternal(ref *ExternalRef) (fs.File, error) {
	name := ref.Name
	if ref.IsURL || name == "" || strings.HasPrefix(name, "/") ||
		strings.Contains(name, `\`) || slices.Contains(strings.Split(name, "/"), "..") {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	// the result is valid in the sense of fs.ValidPath
	name = path.Clean(name)

	// Checking before opening avoids blocking on a named pipe.  The opened
	// file is checked again, in case the name was replaced in between.
	notRegular := &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	if info, err := fs.Stat(e.fsys, name); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, notRegular
	}
	file, err := e.fsys.Open(name)
	if err != nil {
		return nil, err
	}
	if info, err := file.Stat(); err != nil {
		file.Close()
		return nil, err
	} else if !info.Mode().IsRegular() {
		file.Close()
		return nil, notRegular
	}
	return file, nil
}

// streamFileSpec reads the /F entry of a stream dictionary.  If present is
// false, the stream has no /F entry, or a null one, and the data of the
// stream is stored in the PDF file.  Otherwise spec is the resolved entry.
// A reference to a malformed or undefined object counts as null, as it does
// for [Copier].  Only errors which are not malformed-file errors are
// returned.
//
// An /F entry whose resolved value is present but unusable is not dropped.
// Whenever /F is present, the bytes in the PDF file must be ignored, and
// these bytes are normally empty, so that dropping the entry would
// substitute data which the file never gave.  The stream data is
// unavailable instead.
//
// The argument canObjStm is passed on to every reference resolved, see
// [decodeStream].
func streamFileSpec(r Getter, path *CycleCheck, dict Dict, canObjStm bool) (spec Native, present bool, err error) {
	spec, _, err = resolvePath(r, path, dict["F"], canObjStm)
	if err != nil && !IsMalformed(err) {
		return nil, false, err
	}
	return spec, spec != nil, nil
}

// externalRefFromSpec reads a file specification, given as a string or as a
// dictionary.
//
// If the specification has an embedded file stream (/EF), the stream is
// returned in embedded, together with the path extended by the references
// followed to reach it.  Otherwise ref describes the external file.  If the
// specification is valid but describes the file in a form which cannot be
// interpreted, by a legacy file name only or for an unknown file system, ref
// and embedded are both nil.  A specification without any file name, and a
// value which is neither a string nor a dictionary, are malformed.
// The argument canObjStm is passed on to every reference resolved, see
// [decodeStream].
func externalRefFromSpec(r Getter, path *CycleCheck, spec Native, canObjStm bool) (ref *ExternalRef, embedded *Stream, embPath *CycleCheck, err error) {
	var dict Dict
	switch spec := spec.(type) {
	case String:
		dict = Dict{"F": spec}
	case Dict:
		dict = spec
	default:
		return nil, nil, nil, Error("not a file specification")
	}

	// embedded file stream, /UF preferred and the legacy keys last
	ef, _, err := resolvePath(r, path, dict["EF"], canObjStm)
	if err = efError(err); err != nil {
		return nil, nil, nil, err
	}
	if efDict, ok := ef.(Dict); ok {
		for _, key := range []Name{"UF", "F", "Unix", "Mac", "DOS"} {
			obj, p, err := resolvePath(r, path, efDict[key], canObjStm)
			if err = efError(err); err != nil {
				return nil, nil, nil, err
			}
			if stm, ok := obj.(*Stream); ok {
				return nil, stm.AsEmbeddedFile(), p, nil
			}
		}
	}

	ref = &ExternalRef{}
	for _, key := range []Name{"UF", "F"} {
		s, _, err := resolvePath(r, path, dict[key], canObjStm)
		if err != nil {
			if !IsMalformed(err) {
				return nil, nil, nil, err
			}
			continue
		}
		if s, ok := s.(String); ok {
			if name := s.AsTextString().String(); name != "" {
				ref.Name = name
				break
			}
		}
	}
	if ref.Name == "" {
		// a legacy, platform-specific name alone is valid
		for _, key := range []Name{"Unix", "Mac", "DOS"} {
			s, _, err := resolvePath(r, path, dict[key], canObjStm)
			if err != nil {
				if !IsMalformed(err) {
					return nil, nil, nil, err
				}
				continue
			}
			if s, ok := s.(String); ok && len(s) > 0 {
				return nil, nil, nil, nil
			}
		}
		return nil, nil, nil, Error("file specification without file name")
	}

	// Only the URL file system is defined.  The entries of a specification
	// for any other file system cannot be interpreted.
	if fsName, _, err := resolvePath(r, path, dict["FS"], canObjStm); err == nil {
		switch fsName {
		case nil:
			// pass
		case Name("URL"):
			ref.IsURL = true
		default:
			if _, ok := fsName.(Name); ok {
				return nil, nil, nil, nil
			}
		}
	} else if !IsMalformed(err) {
		return nil, nil, nil, err
	}

	if idObj, _, err := resolvePath(r, path, dict["ID"], canObjStm); err == nil {
		if a, ok := idObj.(Array); ok && len(a) >= 2 {
			var id []String
			for _, e := range a[:2] {
				o, _, err := resolvePath(r, path, e, canObjStm)
				if err != nil && !IsMalformed(err) {
					return nil, nil, nil, err
				}
				s, ok := o.(String)
				if !ok {
					break
				}
				id = append(id, s)
			}
			if len(id) == 2 {
				ref.ID = id
			}
		}
	} else if !IsMalformed(err) {
		return nil, nil, nil, err
	}

	if v, _, err := resolvePath(r, path, dict["V"], canObjStm); err == nil {
		b, _ := v.(Boolean)
		ref.Volatile = bool(b)
	} else if !IsMalformed(err) {
		return nil, nil, nil, err
	}

	return ref, nil, nil, nil
}

// efError filters the errors from resolving an /EF entry.  Malformed entries
// are dropped, but reference cycles are reported, since they would otherwise
// make a stream refer to itself.
func efError(err error) error {
	if errors.Is(err, ErrCycle) || errors.Is(err, ErrDepth) || !IsMalformed(err) {
		return err
	}
	return nil
}

// dataDict follows the /F entries which lead from a stream dictionary to the
// place where the data of the stream is stored.  If external is false, the
// data is the in-file data of a stream with the dictionary returned, encoded
// as its /Filter and /DecodeParms entries describe.  Otherwise the data is
// stored in the external file which the /F entry of the dictionary returned
// names, encoded as its /FFilter and /FDecodeParms entries describe.
//
// The path returned is path, extended by the references followed.
// The argument canObjStm is passed on to every reference resolved, see
// [decodeStream].
func dataDict(r Getter, path *CycleCheck, dict Dict, canObjStm bool) (res Dict, resPath *CycleCheck, external bool, err error) {
	for {
		spec, present, err := streamFileSpec(r, path, dict, canObjStm)
		if err != nil {
			return nil, nil, false, err
		}
		if !present {
			return dict, path, false, nil
		}
		// an unusable file specification describes an unavailable file
		_, embedded, embPath, err := externalRefFromSpec(r, path, spec, canObjStm)
		if IsReadError(err) {
			return nil, nil, false, err
		}
		if embedded == nil {
			return dict, path, true, nil
		}
		dict, path = embedded.Dict, embPath
	}
}

// externalFilters returns the filters for the data of an external file, as
// given by the /FFilter and /FDecodeParms entries of a stream dictionary.
// Package internal/extfilter applies the same rules for other packages.
func externalFilters(r Getter, path *CycleCheck, dict Dict, canObjStm bool) ([]Filter, error) {
	filters, err := getFilters(r, path, dict["FFilter"], dict["FDecodeParms"], canObjStm)
	if err != nil {
		return nil, err
	}
	// no decryption applies to external data
	if len(filters) > 0 {
		if _, ok := filters[0].(CryptFilter); ok {
			filters = filters[1:]
		}
	}
	return filters, nil
}

// decodeExternalStream implements [decodeStream] for a stream whose /F entry
// is the file specification spec.
func decodeExternalStream(r Getter, path *CycleCheck, x *Stream, spec Native, n int, canObjStm bool) (io.ReadCloser, error) {
	ref, embedded, embPath, err := externalRefFromSpec(r, path, spec, canObjStm)
	switch {
	case IsReadError(err):
		return nil, err
	case err != nil:
		return nil, externalUnavailable("%w", err)
	case embedded != nil:
		return decodeStream(r, embPath, embedded, n, canObjStm)
	case ref == nil:
		return nil, externalUnavailable("unsupported file specification")
	}

	// The filters are read first, so that a stream which cannot be decoded
	// does not cause a request for the file.
	filters, err := externalFilters(r, path, x.Dict, canObjStm)
	if err != nil {
		return nil, err
	}
	filters = filters[:min(n, len(filters))]

	ref.Use = ExternalStreamData
	file, err := openExternal(x.ext, ref)
	if err != nil {
		return nil, err
	}

	v := GetVersion(r)
	src := &sourceErrChecker{r: file}
	var out io.ReadCloser = io.NopCloser(src)
	budget := membudget.New(limits.StreamBudget(file.size))
	for _, fi := range filters {
		out, err = fi.Decode(v, out, budget)
		if err != nil {
			file.Close()
			return nil, src.promote(err)
		}
	}
	return &sourceAwareReader{inner: &closeBoth{ReadCloser: out, file: file}, src: src}, nil
}

// closeBoth closes the external file in addition to the filter chain.
type closeBoth struct {
	io.ReadCloser
	file io.Closer
}

func (c *closeBoth) Close() error {
	err := c.ReadCloser.Close()
	if err2 := c.file.Close(); err == nil {
		err = err2
	}
	return err
}

// FileSpec is a file specification which is not yet associated with a PDF
// file.  It is implemented by the type Specification in package
// seehuhn.de/go/pdf/file.
type FileSpec interface {
	Embedder

	// ExternalRef returns a description of the external file the
	// specification refers to, or nil if there is no such file.
	ExternalRef(use ExternalUse) *ExternalRef
}

// externalStreamKeys lists the stream dictionary entries which
// [PutExternalStream] sets itself.
var externalStreamKeys = []Name{
	"Length", "Filter", "DecodeParms", "DP", "F", "FFilter", "FDecodeParms",
}

// PutExternalStream writes a stream object whose data is stored outside the
// stream, in the file which spec describes.  The stream written has no data
// of its own.
//
// The argument dict holds the entries of the stream dictionary.  It must not
// contain the entries which describe the stream data: /Length, /Filter,
// /DecodeParms, /DP, /F, /FFilter and /FDecodeParms.  The filters are the
// ones which the data of the external file is encoded with, in the order
// used for [Writer.OpenStream].  Use [NewFilterWriter] with the same filters
// to write the file.  External data is never encrypted, so Crypt filters
// cannot be used.
//
// If spec has an embedded file, a reader takes the stream data from there.
func PutExternalStream(e *EmbedHelper, ref Reference, dict Dict, spec FileSpec, filters ...Filter) error {
	w := e.Out()
	if err := CheckVersion(w, "external stream data", V1_2); err != nil {
		return err
	}
	for _, key := range externalStreamKeys {
		if _, ok := dict[key]; ok {
			return fmt.Errorf("PutExternalStream: dict must not contain %s", key)
		}
	}

	// The chain describes a file which exists already.  Like a chain which
	// Writer.OpenStream finds in dict, it may repeat a filter, so that a
	// chain read from a file can be written back.
	v := GetVersion(w)
	var names []Object
	var allParms []Dict
	for _, filter := range filters {
		if _, isCrypt := filter.(CryptFilter); isCrypt {
			return errors.New("PutExternalStream: crypt filter for external data")
		}
		name, parms, err := filter.Info(v)
		if err != nil {
			return err
		}
		names = append(names, name)
		allParms = append(allParms, parms)
	}

	fileSpec, err := e.Embed(spec)
	if err != nil {
		return err
	}

	streamDict := maps.Clone(dict)
	if streamDict == nil {
		streamDict = Dict{}
	}
	streamDict["F"] = fileSpec
	filter, parms := compactFilterChain(names, allParms)
	if filter != nil {
		streamDict["FFilter"] = filter
	}
	if parms != nil {
		streamDict["FDecodeParms"] = parms
	}
	return w.Put(ref, NewStream(streamDict, nil))
}
