// Copyright 2023 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package pdf

import (
	"fmt"
	"strconv"
)

// MetaInfo represents the meta information of a PDF file.
type MetaInfo struct {
	// Version is the PDF version used in this file.
	Version Version

	// The ID of the file.  This is either a slice of two byte slices (the
	// original ID of the file, and the ID of the current version), or nil if
	// the file does not specify an ID.
	ID [][]byte

	// Catalog is the document catalog for this file.
	Catalog *Catalog

	// Info is the document information dictionary for this file.
	// This is nil if the file does not contain a document information
	// dictionary.
	Info *Info

	// Trailer holds the entries of the trailer dictionary which describe the
	// document: Root, Info, ID and Encrypt as stored in the file, and the
	// entries with second-class or third-class (private) names.  Entries
	// relating to the cross-reference table are omitted.  For a file being
	// written, ID and Encrypt are set by NewWriter; the new Root and Info
	// entries are written when the file is closed and do not appear here.
	// For a file being updated, the entries are those of the base file.
	//
	// The Catalog, Info and ID fields above give the decoded values of the
	// Root, Info and ID entries.
	Trailer Dict

	// Permissions records the access permissions granted when the file
	// was opened.  For unencrypted files this is PermAll.
	Permissions Perm

	// Encryption describes the encryption configuration of the file, or
	// nil if the file is unencrypted.
	Encryption *Encryption
}

// Encryption describes the encryption configuration of a PDF file.
type Encryption struct {
	// Streams, Strings and EmbeddedFiles give the encryption method used
	// for streams, for strings, and for embedded file streams.  These
	// fields are never CryptDefault.
	Streams, Strings, EmbeddedFiles CryptMethod

	// KeyLength is the length of the file encryption key in bits.  For RC4
	// it is a multiple of 8 between 40 and 128; for AES it is 128 or 256.
	// It is 0 if all three classes of data are stored as plaintext.
	KeyLength int
}

// String returns a short, human-readable label for the encryption
// configuration, for example "RC4 (40-bit)", "AES-256" or "plaintext".  If
// the three classes of data use different methods, the label lists them per
// class, for example "AES-128 streams, RC4 (128-bit) strings, plaintext
// embedded files".
// A nil receiver returns "None" so callers can format the unencrypted case
// without an explicit nil check.
func (e *Encryption) String() string {
	if e == nil {
		return "None"
	}

	label := func(m CryptMethod) string {
		switch m {
		case CryptIdentity:
			return "plaintext"
		case CryptRC4:
			return fmt.Sprintf("RC4 (%d-bit)", e.KeyLength)
		case CryptAES:
			return fmt.Sprintf("AES-%d", e.KeyLength)
		default:
			return "Unknown"
		}
	}
	if e.Streams == e.Strings && e.Streams == e.EmbeddedFiles {
		return label(e.Streams)
	}
	return label(e.Streams) + " streams, " +
		label(e.Strings) + " strings, " +
		label(e.EmbeddedFiles) + " embedded files"
}

// Version represents a version of the PDF standard.
//
// Versions are encoded as 100*major+minor.  The zero value means "no version
// set".  Reading a file can yield any version which the file header allows.
// Use [Version.IsWritable] to test whether files can be written with a
// version, and [Version.IsSupported] to test whether the library knows the
// rules of a version.
type Version int

// PDF versions supported by this library.
const (
	V1_0 Version = 100 + iota
	V1_1
	V1_2
	V1_3
	V1_4
	V1_5
	V1_6
	V1_7

	V2_0 Version = 200

	MaxVersion = V2_0
)

// ParseVersion parses a PDF version string such as "1.7" or "2.0".
// Any well-formed version string parses successfully, including versions
// the library has no rules for, so that files written against another
// version of the standard can still be read.
func ParseVersion(verString string) (Version, error) {
	if len(verString) != 3 || verString[1] != '.' {
		return 0, errVersion
	}
	major := verString[0]
	minor := verString[2]
	if major < '1' || major > '9' || minor < '0' || minor > '9' {
		return 0, errVersion
	}
	return Version(100*int(major-'0') + int(minor-'0')), nil
}

// IsSupported reports whether ver is one of the PDF versions the library
// knows, namely 1.0 to 1.7 and 2.0.
func (ver Version) IsSupported() bool {
	return ver >= V1_0 && ver <= V1_7 || ver == V2_0
}

// IsWritable reports whether files can be written with version ver, namely
// 1.0 to 1.9 and 2.0 to 2.9.
func (ver Version) IsWritable() bool {
	return ver >= V1_0 && ver <= 109 || ver >= V2_0 && ver <= 209
}

// ToString returns the string representation of ver, e.g. "1.7".
// The valid versions are those for which [Version.IsWritable] reports true;
// for other values an error is returned.  Use [Version.String] to format any
// version.
func (ver Version) ToString() (string, error) {
	if !ver.IsWritable() {
		return "", errVersion
	}
	return ver.String(), nil
}

func (ver Version) String() string {
	major := int(ver) / 100
	minor := int(ver) % 100
	if major >= 1 && major <= 9 && minor <= 9 {
		return strconv.Itoa(major) + "." + strconv.Itoa(minor)
	}
	return "pdf.Version(" + strconv.Itoa(int(ver)) + ")"
}
