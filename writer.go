// Copyright 2021 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
)

// WriterOptions allows to influence the way a PDF file is generated.
type WriterOptions struct {
	// ID (optional) is the file identifier, written as the /ID entry of the
	// trailer.  It has at most two elements, the permanent and the changing
	// identifier.  A single element is used for both, as for a newly
	// created file.  Two different elements suit a complete rewrite of an
	// edited document, which keeps the permanent identifier.
	//
	// If ID is nil, a random identifier is generated where one is needed,
	// namely for encrypted files and for PDF 2.0; a non-nil empty slice
	// requests a random identifier in all cases.  In PDF 2.0, each
	// identifier must be at least 16 bytes long.  ID must be nil for PDF 1.0.
	ID [][]byte

	UserPassword    string
	OwnerPassword   string
	UserPermissions Perm

	// EncryptStreams, EncryptStrings and EncryptEmbeddedFiles select the
	// encryption method for streams, for strings, and for embedded file
	// streams.  The zero value, CryptDefault, encrypts the data with the
	// strongest cipher the PDF version allows.  Any other value requires a
	// password and PDF 1.6 or later, and at least one of the three fields
	// must differ from CryptIdentity.  CryptRC4 is not available in
	// PDF 2.0.
	//
	// If streams and strings use different methods, object streams are not
	// used, since strings inside an object stream are encrypted only as part
	// of the stream.
	//
	// Some readers cannot open files in which streams and strings use
	// different methods.
	EncryptStreams       CryptMethod
	EncryptStrings       CryptMethod
	EncryptEmbeddedFiles CryptMethod

	// DocumentMetadata (optional) is the document-level XMP metadata stream
	// embedded in the document catalog.  If DocumentMetadata.Plaintext is
	// true, the stream is embedded in the PDF file without any encryption or
	// compression.  The MetadataStream must not be modified after NewWriter
	// has been called.
	DocumentMetadata *MetadataStream

	// If this flag is true, the writer tries to generate a PDF file which is
	// more human-readable, at the expense of increased file size.
	HumanReadable bool

	// ExternalFiles loads files which the PDF file refers to but does not
	// contain.  It is used for objects which are read back from the file
	// being written, for example the data of a stream written with
	// [PutExternalStream].  If ExternalFiles is nil, external files are
	// unavailable.
	ExternalFiles ExternalFiles

	// If InlineExternal is set, a [Copier] into this file copies a stream
	// whose dictionary has an /F entry together with its data: the copy
	// holds the data itself and has no /F entry.  This applies both to data
	// in an external file and to data in an embedded file stream.
	//
	// The data is read through the source file of the copier, as by
	// [DecodeStream].  For a [Reader], external files are opened with its
	// [ReaderOptions.ExternalFiles], not with the ExternalFiles field above.
	// Where the data cannot be read, the stream is copied with its /F
	// entry, so that a reader with access to the data can still use it.
	//
	// The /F entry of a sound object is always kept, since the data of such
	// a stream is a sound file and not samples.
	InlineExternal bool
}

// Writer represents a PDF file open for writing.
// Use [Create] or [NewWriter] to create a new Writer.
type Writer struct {
	meta MetaInfo

	w          *posWriter
	origW      io.Writer
	closeOrigW bool

	xref    map[uint32]*xRefEntry
	nextRef uint32

	// objects records how a value is represented in the file: a Reference
	// for indirect objects, or an inline Native for values embedded
	// directly.  Entries come from Decode, for values read from the file,
	// and from the resource managers, for values written to it.
	objects map[any]Native

	// reserved marks values whose reference has been allocated by
	// GetReference but whose object has not yet been written, mapped to
	// the ResourceManager that made the reservation.  Kept on the Writer,
	// not the ResourceManager, so a reservation made through one manager
	// on a Writer is honoured when a different manager on the same Writer
	// stores the value.
	reserved map[any]*ResourceManager

	// base is the original file when the Writer appends an incremental
	// update, and nil when it writes a new file.  In update mode xref holds
	// only the entries written in this session.
	base *Reader

	// fullXRef is set for an update of a file whose cross-reference table
	// the base Reader rebuilt by scanning.  The update's section then lists
	// every object of the file and has no /Prev.
	fullXRef bool

	// headerOffset is the byte position of '%' in '%PDF-'.  Positions in
	// xref are absolute; offsets written to the file subtract this value.
	headerOffset int64

	// baseCatalog and baseInfo are the original's catalog and Info in
	// update mode.  Close compares the pointers in meta against them to
	// see whether the caller replaced either value.
	baseCatalog *Catalog
	baseInfo    *Info

	// objstms caches decoded object streams, mirroring the Reader field of
	// the same name; see objstm.go.
	objstms *objstmCache

	inStream    bool
	afterStream []allocatedObject

	outputOptions OutputOptions

	// ext loads external files for the streams read back from the file,
	// as given by WriterOptions.ExternalFiles or UpdateOptions.ExternalFiles.
	ext ExternalFiles

	// inlineExternal is the value of WriterOptions.InlineExternal.
	inlineExternal bool

	// documentMetadata captures the *MetadataStream pointer supplied
	// via WriterOptions.DocumentMetadata at NewWriter time.  The
	// stream's bytes are committed to the file during NewWriter, and
	// the resulting reference is cached on w.rm.  Close enforces that
	// w.meta.Catalog.Metadata still equals this pointer (or is nil if
	// none was supplied) — replacing or clearing the field after
	// NewWriter is rejected, since the file already references the
	// committed stream.
	documentMetadata *MetadataStream

	// unencrypted lists references whose objects are stored outside
	// document encryption: the catalog metadata stream when
	// /EncryptMetadata is false.
	unencrypted map[Reference]bool

	// rm is the Writer-owned ResourceManager used for any embedding
	// driven by the Writer itself: the eager NewWriter-time embed of
	// Catalog.Metadata (so the encryption key derivation sees the
	// plaintext policy) and the Close-time embed of Info.  At Close,
	// Catalog.Metadata is re-embedded as a cache hit to recover the
	// reference for the catalog dict.  Created at NewWriter and closed
	// during Writer.Close so callers cannot accidentally close it
	// early.  Callers that need their own embedding scope still
	// construct their own ResourceManager via NewResourceManager.
	rm *ResourceManager
}

// isEncrypted reports whether the file being written has document-level
// encryption configured.
func (w *Writer) isEncrypted() bool {
	return w.w.enc != nil
}

type allocatedObject struct {
	ref Reference
	obj Object
}

// Create creates a PDF file with the given name and opens it for output. If a
// file with the same name already exists, it will be overwritten.
//
// The valid versions and options are the same as for [NewWriter].  If v or
// opt is invalid, an error is returned and the file is neither created nor
// changed.
//
// After writing the content to the file, [Writer.Close] must be called to
// write the PDF trailer and close the underlying file.
func Create(name string, v Version, opt *WriterOptions) (*Writer, error) {
	if err := checkWriterOptions(v, opt); err != nil {
		return nil, err
	}
	fd, err := os.Create(name)
	if err != nil {
		return nil, err
	}
	pdf, err := NewWriter(fd, v, opt)
	if err != nil {
		fd.Close()
		return nil, err
	}
	pdf.closeOrigW = true
	return pdf, nil
}

// checkWriterOptions returns an error if a file with version v cannot be
// written with the options opt.  A nil opt stands for the default options.
// NewWriter fails after this check only if the output cannot be written or
// no random numbers are available.
//
// Some of the checks repeat those of [MetadataStream.Embed] and of the
// security handler, so that invalid options are found before anything is
// written.
func checkWriterOptions(v Version, opt *WriterOptions) error {
	if _, err := v.ToString(); err != nil {
		return err
	}
	if opt == nil {
		return nil
	}

	useEncryption := opt.UserPassword != "" || opt.OwnerPassword != ""
	if useEncryption {
		if v == V1_0 {
			return &VersionError{Operation: "PDF encryption", Earliest: V1_1}
		}
		// PDF 2.0 files use security handler revision 6, which takes
		// UTF-8 passwords; earlier revisions take PDFDocEncoding
		for _, pwd := range []string{opt.UserPassword, opt.OwnerPassword} {
			var err error
			if v >= V2_0 {
				_, err = utf8Passwd(pwd)
			} else {
				_, err = padPasswd(pwd)
			}
			if err != nil {
				return err
			}
		}
	}

	methods := []CryptMethod{opt.EncryptStreams, opt.EncryptStrings, opt.EncryptEmbeddedFiles}
	if slices.ContainsFunc(methods, func(m CryptMethod) bool { return m != CryptDefault }) {
		if !useEncryption {
			return errors.New("encryption method set without a password")
		}
		if v < V1_6 {
			return &VersionError{Operation: "per-class encryption methods", Earliest: V1_6}
		}
		if !slices.ContainsFunc(methods, func(m CryptMethod) bool { return m != CryptIdentity }) {
			return errors.New("encryption enabled but all data stored as plaintext")
		}
		if v >= V2_0 && slices.Contains(methods, CryptRC4) {
			return errors.New("RC4 encryption not available in PDF 2.0")
		}
	}

	if m := opt.DocumentMetadata; m != nil {
		if v < V1_4 {
			return &VersionError{Operation: "XMP metadata stream", Earliest: V1_4}
		}
		if m.Data.PadToLength > 0 && !m.Plaintext {
			return errors.New("MetadataStream: PadToLength requires Plaintext")
		}
		if m.Plaintext && useEncryption && v < V1_6 {
			return &VersionError{Operation: "plaintext document metadata", Earliest: V1_6}
		}
		// the packet may not fit into PadToLength bytes
		if err := m.Data.Write(io.Discard, nil); err != nil {
			return err
		}
	}

	if opt.ID != nil {
		if v == V1_0 {
			return &VersionError{Operation: "PDF file identifiers", Earliest: V1_1}
		}
		if len(opt.ID) > 2 {
			return errors.New("file identifier has more than two elements")
		}
		if v >= V2_0 {
			for _, id := range opt.ID {
				if len(id) < 16 {
					return errInvalidID
				}
			}
		}
	}

	return nil
}

// outputOptionsFor returns the default output options for version v,
// adjusted for human-readable output.
func outputOptionsFor(v Version, humanReadable bool) OutputOptions {
	outOpt := defaultOutputOptions(v)
	if humanReadable {
		outOpt &= ^(optObjStm | optXRefStream)
		outOpt |= OptPretty | OptDictTypes
	}
	if v < V2_0 {
		outOpt |= OptTrimStandardFonts
	}
	return outOpt
}

// NewWriter prepares a PDF file for writing, using the provided io.Writer.
//
// The valid versions are 1.0 to 1.9 and 2.0 to 2.9.  The file header
// carries the given version.  For versions newer than the ones the library
// knows, the file is laid out as for the newest known version below it.
// If v or opt is invalid, an error is returned and nothing is written to w.
//
// After writing the content to the file, [Writer.Close] must be called to
// write the PDF trailer.
func NewWriter(w io.Writer, v Version, opt *WriterOptions) (*Writer, error) {
	if err := checkWriterOptions(v, opt); err != nil {
		return nil, err
	}
	if opt == nil {
		opt = &WriterOptions{}
	}

	useEncryption := opt.UserPassword != "" || opt.OwnerPassword != ""
	unencryptedMetadata := opt.DocumentMetadata != nil && opt.DocumentMetadata.Plaintext
	needID := opt.ID != nil || useEncryption || v >= V2_0

	trailer := Dict{}

	var ID [][]byte
	if needID {
		switch len(opt.ID) {
		case 0:
			id := make([]byte, 16)
			_, err := io.ReadFull(rand.Reader, id)
			if err != nil {
				return nil, err
			}
			ID = [][]byte{id, id}
		case 1:
			ID = [][]byte{opt.ID[0], opt.ID[0]}
		default:
			ID = opt.ID
		}
		trailer["ID"] = Array{String(ID[0]), String(ID[1])}
	}

	var enc *encryptInfo
	if useEncryption {
		var V, length int
		switch {
		case v >= V2_0:
			V, length = 5, 256
		case v >= V1_6:
			V, length = 4, 128
		case v >= V1_4:
			V, length = 2, 128
		default:
			V, length = 1, 40
		}
		sec, err := createStdSecHandler(ID[0], opt.UserPassword,
			opt.OwnerPassword, opt.UserPermissions, length, V,
			unencryptedMetadata)
		if err != nil {
			return nil, err
		}
		enc = &encryptInfo{sec: sec}
		if V >= 4 {
			// one /CF entry per cipher, named in the order streams,
			// strings, embedded files
			enc.cf = make(map[Name]*cryptFilter)
			byCipher := make(map[cipherType]*cryptFilter)
			resolve := func(m CryptMethod) *cryptFilter {
				var cipher cipherType
				switch m {
				case CryptIdentity:
					return nil
				case CryptRC4:
					cipher = cipherRC4
				default:
					cipher = cipherAES
				}
				if cf, ok := byCipher[cipher]; ok {
					return cf
				}
				name := Name("StdCF")
				if len(enc.cf) > 0 {
					name = "StdCF2"
				}
				cf := &cryptFilter{
					Name:      name,
					Cipher:    cipher,
					Length:    length,
					AuthEvent: "DocOpen",
				}
				byCipher[cipher] = cf
				enc.cf[name] = cf
				return cf
			}
			enc.stmF = resolve(opt.EncryptStreams)
			enc.strF = resolve(opt.EncryptStrings)
			enc.efF = resolve(opt.EncryptEmbeddedFiles)
			if enc.efF != nil && enc.efF != enc.stmF && enc.efF != enc.strF {
				// a filter used only for embedded files needs the
				// password only when an embedded file is opened
				enc.efF.AuthEvent = "EFOpen"
			}
		} else {
			cf := &cryptFilter{Cipher: cipherRC4, Length: length}
			enc.stmF = cf
			enc.strF = cf
			enc.efF = cf
		}

		encryptDict, err := enc.AsDict(v)
		if err != nil {
			return nil, err
		}
		trailer["Encrypt"] = encryptDict
	}

	bufferedW, ok := w.(writeFlusher)
	if !ok {
		bufferedW = bufio.NewWriter(w)
	}

	xref := make(map[uint32]*xRefEntry)
	xref[0] = &xRefEntry{
		Pos:        -1,
		Generation: maxGeneration,
	}

	outOpt := outputOptionsFor(v, opt.HumanReadable)
	if !enc.objStmSafe() {
		outOpt &= ^optObjStm
	}

	pdf := &Writer{
		meta: MetaInfo{
			Version:    v,
			Catalog:    &Catalog{Metadata: opt.DocumentMetadata},
			Info:       &Info{},
			ID:         ID,
			Trailer:    trailer,
			Encryption: enc.publicInfo(),
		},

		w: &posWriter{
			w:   bufferedW,
			enc: enc,
		},
		origW: w,

		nextRef:  1,
		xref:     xref,
		objects:  make(map[any]Native),
		reserved: make(map[any]*ResourceManager),
		objstms:  newObjstmCache(),

		outputOptions:  outOpt,
		ext:            opt.ExternalFiles,
		inlineExternal: opt.InlineExternal,

		documentMetadata: opt.DocumentMetadata,
		unencrypted:      map[Reference]bool{},
	}
	pdf.rm = NewResourceManager(pdf)

	_, err := fmt.Fprintf(pdf.w, "%%PDF-%s\n%%\x80\x80\x80\x80\n", v.String())
	if err != nil {
		return nil, err
	}

	if outOpt.HasAny(OptPretty) {
		_, err := pdf.w.Write([]byte("\n"))
		if err != nil {
			return nil, err
		}
	}

	// commit the document-level metadata stream now, while opt is still
	// in scope and Plaintext is the value the user signed up for.  The
	// reference is cached on pdf.rm and re-used in Close to wire the
	// catalog dict.
	if opt.DocumentMetadata != nil {
		metaRef := pdf.Alloc()
		if unencryptedMetadata {
			pdf.unencrypted[metaRef] = true
		}
		e := &EmbedHelper{rm: pdf.rm}
		if _, err := e.EmbedAt(metaRef, opt.DocumentMetadata); err != nil {
			return nil, err
		}
	}

	return pdf, nil
}

// Close closes the Writer, flushing any unwritten data to the underlying
// io.Writer.
func (w *Writer) Close() error {
	if w.inStream {
		return errors.New("Close() while stream is open")
	}

	var trailer Dict
	var err error
	if w.base != nil {
		trailer, err = w.closeUpdate()
	} else {
		trailer, err = w.closeNew()
	}
	if err != nil {
		return err
	}
	return w.writeXRefSection(trailer)
}

// closeNew writes the catalog and Info dictionary of a new file and
// returns the trailer dictionary.
func (w *Writer) closeNew() (Dict, error) {
	trailer := w.meta.Trailer.Clone()

	// the document metadata stream was committed during NewWriter and its
	// reference cached on w.rm; Catalog.Encode picks it up via rm.Embed()
	// dedup.  Replacing or clearing Metadata after NewWriter is invalid
	// because the file already references the committed stream.
	if w.meta.Catalog.Metadata != w.documentMetadata {
		return nil, errors.New("Catalog.Metadata changed after NewWriter")
	}

	catRef, err := w.rm.Store(w.meta.Catalog)
	if err != nil {
		return nil, fmt.Errorf("failed to write document catalog: %w", err)
	}
	trailer["Root"] = catRef

	if w.meta.Info != nil {
		infoRef, err := w.rm.Embed(w.meta.Info)
		if err != nil {
			return nil, err
		}
		if infoRef != nil {
			trailer["Info"] = infoRef
		} else {
			delete(trailer, "Info")
		}
	} else {
		delete(trailer, "Info")
	}

	if err := w.rm.Close(); err != nil {
		return nil, err
	}

	if w.meta.ID != nil {
		trailer["ID"] = Array{String(w.meta.ID[0]), String(w.meta.ID[1])}
	} else {
		delete(trailer, "ID")
	}
	return trailer, nil
}

// writeXRefSection writes the cross-reference section, the trailer and the
// end-of-file marker, then flushes and, for files opened by Create or
// Update, closes the underlying file.
func (w *Writer) writeXRefSection(trailer Dict) error {
	// the encryption dictionary and the xref dict are not encrypted; the
	// encryptor is restored afterwards, since the Writer still serves as a
	// Getter once closed
	enc := w.w.enc
	w.w.enc = nil
	defer func() { w.w.enc = enc }()

	xRefPos := w.w.pos
	trailer["Size"] = Integer(w.nextRef)
	var err error
	if w.outputOptions.HasAny(optXRefStream) {
		err = w.writeXRefStream(trailer)
	} else {
		err = w.writeXRefTable(trailer)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w.w, "startxref\n%d\n%%%%EOF\n", xRefPos-w.headerOffset)
	if err != nil {
		return err
	}

	err = w.w.w.Flush()
	if err != nil {
		return err
	}
	if w.closeOrigW {
		err = w.origW.(io.Closer).Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// GetMeta returns the MetaInfo for the PDF file.
//
// In update mode Catalog and Info are values decoded from the original and
// must not be modified in place; assign a modified copy instead.  Values
// left unchanged are not written again.
func (w *Writer) GetMeta() *MetaInfo {
	return &w.meta
}

func (w *Writer) isUnencrypted(ref Reference) bool {
	if w.base != nil && w.xref[ref.Number()] == nil {
		// not written in this session, so read from the original
		return w.base.isUnencrypted(ref)
	}
	return w.unencrypted[ref]
}

func (w *Writer) GetOptions() OutputOptions {
	return w.outputOptions
}

// Alloc allocates an object number for a new indirect object.  PDF 32000-2
// §7.6.3.2 limits object numbers to 2^24-1; Alloc panics if that ceiling is
// reached, since the writer cannot mint a valid further reference.
func (w *Writer) Alloc() Reference {
	if w.nextRef >= maxXRefSize {
		panic("pdf.Writer: object-number overflow")
	}
	res := NewReference(w.nextRef, 0)
	w.nextRef++
	return res
}

// Get returns the object with the given reference from the PDF file.
//
// If the underlying io.Writer does not support seeking, Get will return an
// error.
func (w *Writer) Get(ref Reference, canObjStm bool) (Native, error) {
	return w.get(ref, canObjStm, false)
}

// get implements [Writer.Get].  If scalarOnly is set, the object is read in
// scalar-only mode, in which composite objects are refused.  This is used to
// resolve an indirect stream /Length, where the value must be a scalar
// integer; refusing composites prevents unbounded recursion on a cyclic
// /Length.
func (w *Writer) get(ref Reference, canObjStm, scalarOnly bool) (obj Native, err error) {
	if w.base != nil {
		return w.getUpdate(ref, canObjStm, scalarOnly)
	}

	r, ok := w.origW.(io.ReadSeeker)
	if !ok {
		return nil, errors.New("Get() not supported by the underlying io.Writer")
	}

	entry := w.xref[ref.Number()]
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
		getInt := safeGetInteger(writerLengthGetter{w}, true)
		return getFromObjStm(w, ref.Number(), entry.InStream, getInt, w.objstms)
	}

	err = w.w.w.Flush()
	if err != nil {
		return nil, err
	}

	savedPos, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, e2 := r.Seek(savedPos, io.SeekStart)
		if err == nil {
			err = e2
		}
	}()

	if _, err := r.Seek(entry.Pos, io.SeekStart); err != nil {
		return nil, err
	}
	s := w.objectScanner(r, entry.Pos, canObjStm)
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

// writerLengthGetter wraps a Writer so that Get reads objects in scalar-only
// mode.  It is used to resolve an indirect stream /Length: the value must be a
// scalar integer, and refusing composite objects prevents a cyclic /Length
// from causing unbounded recursion.
type writerLengthGetter struct{ *Writer }

func (g writerLengthGetter) Get(ref Reference, canObjStm bool) (Native, error) {
	return g.Writer.get(ref, canObjStm, true)
}

// objectScanner returns a scanner which reads from src, an object stored at
// file position pos in the output.
func (w *Writer) objectScanner(src io.Reader, pos int64, canObjStm bool) *scanner {
	getInt := safeGetInteger(writerLengthGetter{w}, canObjStm)
	s := newScanner(src, getInt, w.w.enc)
	s.ext = w.ext
	s.unencrypted = w.unencrypted
	if ra, ok := w.origW.(io.ReaderAt); ok {
		s.fileReader = ra
	}
	s.filePos = pos
	return s
}

// Put writes an indirect object to the PDF file, using the given reference.
//
// A [*Stream] read from an encrypted file can be written only to the same
// file, for example in an incremental update.  Use a [Copier] to transfer
// streams between files.
func (w *Writer) Put(ref Reference, obj Object) error {
	if w.inStream {
		w.afterStream = append(w.afterStream, allocatedObject{ref, obj})
		return nil
	}

	if stm, isStream := obj.(*Stream); isStream {
		// The body of a stream read from an encrypted file is ciphertext.
		// If the stream comes from this file (read through w, or from the
		// base file of an update), it is decrypted here and encrypted again
		// for ref; a leading /Crypt entry stays in the dictionary and
		// selects the same filter on both sides.
		var body io.Reader = stm.NewReader()
		if stm.crypt != nil {
			if stm.crypt.enc != w.w.enc {
				return errors.New("Writer.Put: stream from another encrypted file, use a Copier")
			}
			rc, err := RawStreamReader(w, stm)
			if err != nil {
				return err
			}
			defer rc.Close()
			body = rc
		}

		ws, err := w.openStream(ref, stm.Dict, stm.embeddedFile, nil)
		if err != nil {
			return err
		}
		_, err = io.Copy(ws, body)
		if err != nil {
			return err
		}
		err = ws.Close()
		if err != nil {
			return err
		}
	} else {
		err := w.setXRef(ref, &xRefEntry{Pos: w.w.pos, Generation: ref.Generation()})
		if err != nil {
			return fmt.Errorf("Writer.Put: %w", err)
		}
		w.w.startObject(ref, w.unencrypted[ref])

		_, err = fmt.Fprintf(w.w, "%d %d obj\n", ref.Number(), ref.Generation())
		if err != nil {
			return err
		}
		err = Format(w.w, w.outputOptions, obj)
		if err != nil {
			return err
		}
		_, err = w.w.Write([]byte("\nendobj\n"))
		if err != nil {
			return err
		}

		if w.outputOptions.HasAny(OptPretty) {
			_, err := w.w.Write([]byte("\n"))
			if err != nil {
				return err
			}
		}
	}

	return nil
}

// WriteCompressed writes a number of objects to the file as a compressed
// object stream.
//
// Object streams are only available for PDF version 1.5 and newer; in case
// object streams are not available, the objects are written directly into the
// PDF file, without compression.
func (w *Writer) WriteCompressed(refs []Reference, objects ...Object) error {
	if w.inStream {
		return errors.New("WriteCompressed() while stream is open")
	}
	err := checkCompressed(refs, objects)
	if err != nil {
		return err
	}

	if !w.outputOptions.HasAny(optObjStm) {
		// If object streams are disabled, write the objects directly.
		for i, obj := range objects {
			err := w.Put(refs[i], obj)
			if err != nil {
				return fmt.Errorf("Writer.WriteCompressed (no object streams): %w", err)
			}
		}
		return nil
	}

	sRef := w.Alloc()
	for i, ref := range refs {
		err := w.setXRef(ref, &xRefEntry{InStream: sRef, Pos: int64(i)})
		if err != nil {
			return fmt.Errorf("Writer.WriteCompressed: %w", err)
		}
	}

	// get the offsets
	N := len(objects)
	head := &bytes.Buffer{}
	body := &bytes.Buffer{}
	for i := range N {
		ref := refs[i]
		idx := strconv.Itoa(int(ref.Number())) + " " + strconv.Itoa(body.Len()) + "\n"
		_, err := head.WriteString(idx)
		if err != nil {
			return err
		}

		if i < N-1 {
			// We buffer the first N-1 object to determine the starting offsets
			// within the stream.  To reduce memory use, the last object is
			// written separately at the end without buffering.
			err = Format(body, w.outputOptions, objects[i])
			if err != nil {
				return err
			}
			err = body.WriteByte('\n')
			if err != nil {
				return err
			}
		}
	}

	dict := Dict{
		"Type":  Name("ObjStm"),
		"N":     Integer(N),
		"First": Integer(head.Len()),
	}
	streamBody, err := w.OpenStream(sRef, dict, FilterFlate{})
	if err != nil {
		return err
	}

	_, err = streamBody.Write(head.Bytes())
	if err != nil {
		return err
	}

	_, err = streamBody.Write(body.Bytes())
	if err != nil {
		return err
	}

	// write the last object separately
	err = Format(streamBody, w.outputOptions, objects[N-1])
	if err != nil {
		return err
	}

	err = streamBody.Close()
	if err != nil {
		return err
	}

	return nil
}

func checkCompressed(refs []Reference, objects []Object) error {
	if len(refs) != len(objects) {
		return errors.New("lengths of refs and objects differ")
	}
	for i, ref := range refs {
		if _, isStream := objects[i].(*Stream); isStream {
			return errors.New("cannot store streams in object streams")
		} else if _, isRef := objects[i].(Reference); isRef {
			return errors.New("cannot store references in object streams")
		} else if ref.Generation() > 0 {
			return errors.New("cannot use non-zero generation inside object stream")
		}
	}
	return nil
}

// OpenStream adds a PDF Stream to the file and returns an io.Writer which can
// be used to add the stream's data.  No other objects can be written to the file
// until the stream is closed.
//
// Filters are specified in order from outermost to innermost.
// When reading, filters are applied in the given order.
// When writing, filters are applied in reverse order.
// Filters already named in dict are innermost: the caller supplies data
// encoded with them, and the new filters are placed in front of them in
// /Filter.  A new filter must not repeat a filter already in the chain.
//
// If dict contains a /Length entry, it must be a direct [Integer] giving the
// number of bytes of stream data as they appear in the file.  Supplying the
// value lets the writer emit the stream dictionary ahead of the data, which
// saves an indirect object when the output cannot be seeked.  Closing the
// returned writer reports an error if the value does not match the data
// written; for all but the shortest streams the dictionary has been emitted
// by then, so the output must be discarded if this happens.
//
// If /Length is absent, the writer determines the value itself.
//
// A stream with /Type /EmbeddedFile in dict is treated as an embedded file
// stream, see [Writer.OpenEmbeddedFileStream].
//
// The argument dict must not contain /F, /FFilter or /FDecodeParms.  These
// entries describe stream data stored in an external file; use
// [PutExternalStream] to write such a stream.
func (w *Writer) OpenStream(ref Reference, dict Dict, filters ...Filter) (io.WriteCloser, error) {
	if err := checkNoExternalKeys("OpenStream", dict); err != nil {
		return nil, err
	}
	return w.openStream(ref, dict, false, filters)
}

// OpenEmbeddedFileStream is like [Writer.OpenStream], but marks the stream as
// an embedded file stream.  In an encrypted file, such streams are encrypted
// using the crypt filter for embedded files rather than the one for other
// streams.  Use this method for streams referenced from the /EF or /RF entry
// of a file specification dictionary.
func (w *Writer) OpenEmbeddedFileStream(ref Reference, dict Dict, filters ...Filter) (io.WriteCloser, error) {
	if err := checkNoExternalKeys("OpenEmbeddedFileStream", dict); err != nil {
		return nil, err
	}
	return w.openStream(ref, dict, true, filters)
}

// checkNoExternalKeys returns an error if a stream dictionary has one of the
// entries for stream data stored in an external file.  Data written to such
// a stream would be ignored by readers.
// The argument method names the caller in the error message.
func checkNoExternalKeys(method string, dict Dict) error {
	for _, key := range []Name{"F", "FFilter", "FDecodeParms"} {
		if _, ok := dict[key]; ok {
			return fmt.Errorf("%s: %s in dict, use PutExternalStream", method, key)
		}
	}
	return nil
}

func (w *Writer) openStream(ref Reference, dict Dict, embeddedFile bool, filters []Filter) (io.WriteCloser, error) {
	if w.inStream {
		return nil, errors.New("OpenStream() while stream is open")
	}

	// Per PDF spec §7.4.10, a Crypt filter must be the first entry in
	// the /Filter array.
	var cryptName Name
	for i, f := range filters {
		cf, isCrypt := f.(CryptFilter)
		if !isCrypt {
			continue
		}
		if i != 0 {
			return nil, errors.New("crypt filter must be the first filter in OpenStream")
		}
		cryptName = cryptFilterName(cf)
	}

	// Copy dict so that we don't modify the caller's dict, and inline any
	// indirect /Filter or /DecodeParms entries.  Inlining serves two
	// purposes: it gives insertFilters direct Name/Array values to extend
	// (otherwise a Reference would be mistaken for an empty chain), and it
	// lets leadingCryptName below decide on resolved data.
	streamDict := maps.Clone(dict)
	if streamDict == nil {
		streamDict = Dict{}
	}
	for _, key := range []Name{"Filter", "DecodeParms"} {
		val, ok := streamDict[key]
		if !ok {
			continue
		}
		inlined, err := inlineFilterRefs(w, val)
		if err != nil {
			return nil, err
		}
		streamDict[key] = inlined
	}

	// A Crypt filter may also be present in dict already, e.g. for a
	// copied stream being written through Writer.Put.
	dictCrypt, err := leadingCryptName(streamDict)
	if err != nil {
		return nil, err
	}
	enc := w.w.enc
	if dictCrypt != "" {
		if cryptName != "" {
			return nil, errors.New("OpenStream: duplicate Crypt filter")
		}
		if enc == nil && dictCrypt != "Identity" {
			// An unencrypted file has no named crypt filters.  The reader
			// drops such an entry from a direct filter chain; an indirect
			// chain is only resolved here, so the entry is dropped now.
			stripLeadingCrypt(streamDict)
		} else {
			cryptName = dictCrypt
		}
	}

	// The crypt filter for this stream: an explicit Crypt filter overrides
	// the document default.  Errors are reported before setXRef, so that
	// no xref entry is left pointing at an uncreated stream.
	var cf *cryptFilter
	switch {
	case enc == nil:
		if cryptName != "" && cryptName != "Identity" {
			return nil, fmt.Errorf("OpenStream: crypt filter %s in unencrypted file", cryptName)
		}
	case w.unencrypted[ref]:
		// catalog metadata stream with /EncryptMetadata false
	case cryptName == "Identity":
		// stored as plaintext
	case cryptName != "":
		cf = enc.cf[cryptName]
		if cf == nil {
			return nil, fmt.Errorf("OpenStream: unknown crypt filter %s", cryptName)
		}
	default:
		embeddedFile = embeddedFile || streamDict["Type"] == Name("EmbeddedFile")
		cf = enc.streamCF(embeddedFile)
	}

	// Some viewers show a blank for a stream whose chain repeats a
	// decompression filter, so the chain composed here must not repeat
	// any filter.  A chain already present in dict is kept as it is, so
	// that a stream read from a file can be written back unchanged.
	seen := make(map[Name]bool)
	switch f := streamDict["Filter"].(type) {
	case Name:
		seen[f] = true
	case Array:
		for _, x := range f {
			if n, ok := x.(Name); ok {
				seen[n] = true
			}
		}
	}

	var names []Name
	var allParms []Dict
	for _, filter := range filters {
		name, parms, err := filter.Info(w.meta.Version)
		if err != nil {
			return nil, err
		}
		if seen[name] {
			return nil, fmt.Errorf("OpenStream: filter %s used twice", name)
		}
		seen[name] = true
		names = append(names, name)
		allParms = append(allParms, parms)
	}

	// A caller-supplied /Length must be a value we can check against the data
	// once it has been written.  A [Placeholder] is rejected along with every
	// other type: the writer installs its own below, and one supplied here
	// could do no better.
	var length *Placeholder
	if lengthObj, exists := streamDict["Length"]; !exists {
		length = NewPlaceholder(w, 12)
		streamDict["Length"] = length
	} else if _, isInteger := lengthObj.(Integer); !isInteger {
		return nil, fmt.Errorf("Writer.OpenStream: /Length is %T, want Integer", lengthObj)
	}

	// The encoders are set up before the object is registered, so that a
	// failure leaves the writer as it was.  Setting up may already write
	// to streamWriter (the AES IV), but streamWriter holds back all output
	// until after OpenStream has returned.
	var streamBody io.WriteCloser = &streamWriter{
		parent:     w,
		streamDict: streamDict,
		ref:        ref,
		length:     length,
	}
	if cf != nil {
		// For V 4, PDF spec §7.4.10 asks for the file key as is when a
		// stream has its own Crypt filter.  Files in practice are encrypted
		// with the per-object key of Algorithm 1, and readers expect that,
		// so the per-object key is used here too.  For V 5 the two agree.
		streamBody, err = enc.encryptStream(cf, ref, streamBody)
		if err != nil {
			return nil, err
		}
	}

	// A Crypt filter, which can only come first, is applied by the
	// encryption wrap above; its Encode method refuses to run.
	encoders := filters
	if len(encoders) > 0 {
		if _, isCrypt := encoders[0].(CryptFilter); isCrypt {
			encoders = encoders[1:]
		}
	}
	streamBody, err = encodeFilters(w.meta.Version, streamBody, encoders)
	if err != nil {
		return nil, err
	}

	err = w.setXRef(ref, &xRefEntry{Pos: w.w.pos, Generation: ref.Generation()})
	if err != nil {
		return nil, fmt.Errorf("Writer.OpenStream: %w", err)
	}
	w.w.startObject(ref, w.unencrypted[ref])
	insertFilters(streamDict, names, allParms)

	w.inStream = true
	return streamBody, nil
}

type streamWriter struct {
	parent     *Writer
	streamDict Dict
	ref        Reference
	started    bool
	startPos   int64
	length     *Placeholder
	buf        []byte
}

func (w *streamWriter) Write(p []byte) (int, error) {
	if !w.started {
		if len(w.buf)+len(p) < 1024 {
			w.buf = append(w.buf, p...)
			return len(p), nil
		}

		err := w.startWriting()
		if err != nil {
			return 0, err
		}
	}

	return w.parent.w.Write(p)
}

func (w *streamWriter) startWriting() error {
	_, err := fmt.Fprintf(w.parent.w, "%d %d obj\n",
		w.ref.Number(), w.ref.Generation())
	if err != nil {
		return err
	}
	err = Format(w.parent.w, w.parent.outputOptions, w.streamDict)
	if err != nil {
		return err
	}
	_, err = w.parent.w.Write([]byte("\nstream\n"))
	if err != nil {
		return err
	}
	w.startPos = w.parent.w.pos
	_, err = w.parent.w.Write(w.buf)
	if err != nil {
		return err
	}
	w.buf = nil
	w.started = true
	return nil
}

func (w *streamWriter) Close() error {
	var length Integer
	if w.started {
		length = Integer(w.parent.w.pos - w.startPos)
		err := w.length.Set(length)
		if err != nil {
			return err
		}
	} else {
		length = Integer(len(w.buf))
		err := w.length.Set(length)
		if err != nil {
			return err
		}
		err = w.startWriting()
		if err != nil {
			return err
		}
	}

	if l, isInteger := w.streamDict["Length"].(Integer); isInteger && l != length {
		return fmt.Errorf("stream length mismatch: %d (specified) != %d (actual)",
			l, length)
	}

	_, err := w.Write([]byte("\nendstream\nendobj\n"))
	if err != nil {
		return err
	}

	if w.parent.outputOptions.HasAny(OptPretty) {
		_, err := w.Write([]byte("\n"))
		if err != nil {
			return err
		}
	}

	w.parent.inStream = false
	for _, pair := range w.parent.afterStream {
		err = w.parent.Put(pair.ref, pair.obj)
		if err != nil {
			return err
		}
	}
	w.parent.afterStream = w.parent.afterStream[:0]

	return nil
}

type writeFlusher interface {
	io.Writer
	Flush() error
}

type posWriter struct {
	w   writeFlusher
	pos int64

	// ref is the reference of the top-level object currently being written.
	// This is needed to derive the key when strings or streams are encrypted.
	ref Reference

	// plain is set if the object at ref is stored outside document
	// encryption, so that its strings are written as they are.
	plain bool

	enc *encryptInfo
}

// startObject records the top-level object which is written next.
func (w *posWriter) startObject(ref Reference, plain bool) {
	w.ref = ref
	w.plain = plain
}

func (w *posWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	w.pos += int64(n)
	return n, err
}

func (w *posWriter) Flush() error {
	return w.w.Flush()
}

// Origin returns the reference under which v is represented in the file:
// the object a value decoded through w was read from, or the reference a
// value was stored at or reserved in this session.  It returns 0 for values
// the file knows nothing about, for values embedded inline, and for values
// whose object has been freed in this session.  It also returns 0 if v is nil
// or a nil pointer.
func (w *Writer) Origin(v any) Reference {
	if v == nil {
		return 0
	}
	native, ok := w.lookup(v)
	if !ok {
		return 0
	}
	ref, _ := native.(Reference)
	return ref
}

// lookup returns how v is represented in the file.  A reference to an
// object freed in this session counts as absent.
func (w *Writer) lookup(v any) (Native, bool) {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer && rv.IsNil() {
		return nil, false
	}
	if t := reflect.TypeOf(v); t == nil || !t.Comparable() {
		return nil, false
	}
	native, ok := w.objects[v]
	if !ok {
		return nil, false
	}
	if ref, isRef := native.(Reference); isRef {
		if entry := w.xref[ref.Number()]; entry != nil && entry.Pos < 0 {
			return nil, false
		}
	}
	return native, true
}

// recordOrigin remembers that v was decoded from the object at ref.
// The first record for a value wins.
func (w *Writer) recordOrigin(v any, ref Reference) {
	if v == nil {
		return
	}
	if !reflect.TypeOf(v).Comparable() {
		return
	}
	if _, ok := w.objects[v]; ok {
		return
	}
	w.objects[v] = ref
}

// sameAsStored reports whether native equals the object stored at ref in the
// original file of an incremental update.  Only dictionaries and arrays
// compare; streams always report false.
func (w *Writer) sameAsStored(ref Reference, native Native) bool {
	if w.base == nil {
		return false
	}
	switch native.(type) {
	case Dict, Array:
	default:
		return false
	}
	old, err := w.base.Get(ref, true)
	if err != nil {
		return false
	}
	return Equal(native, old)
}

// leadingCryptName returns the name of the crypt filter selected by a /Crypt
// entry at the start of the direct /Filter chain in streamDict.  The result
// is Identity if the entry has no /Name, and empty if the chain does not
// start with /Crypt.  A /Name which is not a name is an error.
func leadingCryptName(streamDict Dict) (Name, error) {
	names, parms := filterChain(streamDict)
	if len(names) == 0 || names[0] != Name("Crypt") {
		return "", nil
	}
	val := parms[0]["Name"]
	if val == nil {
		return "Identity", nil
	}
	name, ok := val.(Name)
	if !ok {
		return "", fmt.Errorf("crypt filter: /Name is %T, want Name", val)
	}
	if name == "" {
		return "Identity", nil
	}
	return name, nil
}
