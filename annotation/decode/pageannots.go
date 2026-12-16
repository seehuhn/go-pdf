// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package decode

import (
	"slices"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/annotation"
)

// PageAnnotations reads a page's /Annots array, applying the repairs that
// need the whole page rather than a single annotation.  An IRT entry whose
// target is not an annotation on the same page is cleared, since both
// annotations must be on the same page.  Where IRT entries form a cycle, the
// one of the annotation earliest in the array is cleared.  Without these
// repairs, no comment thread would include the annotations concerned, and
// replies among them would not be drawn either.  An annotation whose IRT entry
// is cleared becomes an ordinary annotation: its RT entry and, for a text
// annotation, its state are cleared as well, since both describe the relation
// to the IRT target.
//
// Array entries that are not indirect references are skipped, as are entries
// that are malformed.  Other errors, such as I/O errors, are returned.  The
// two slices are aligned: refs[i] is the reference annots[i] was read from.
//
// Every consumer of a page's annotations should obtain them through this
// function (or through the page decoder, which does).  An annotation decoded
// on its own misses the repairs, and since all consumers sharing an extractor
// see one Go value per annotation, a consumer skipping the repairs would
// disagree with the others about the same annotation.
//
// The IRT repairs write to those shared annotation values without
// synchronization.  The page decoder is safe because [pdf.Cursor.DecodeExclusive]
// single-flights it, but callers invoking this function directly must not run
// it concurrently with other users of the same extractor.
func PageAnnotations(c pdf.Cursor, obj pdf.Object) (refs []pdf.Reference, annots []annotation.Annotation, err error) {
	arr, err := pdf.Optional(c.Array(obj))
	if err != nil {
		return nil, nil, err
	}

	// the first position of each annotation in the returned slices
	index := make(map[pdf.Reference]int)
	for _, item := range arr {
		ref, ok := item.(pdf.Reference)
		if !ok {
			continue
		}
		a, err := c.Decode(item, Annotation)
		if pdf.IsReadError(err) {
			return nil, nil, err
		} else if err != nil {
			// permissive: skip malformed annotations
			continue
		}
		if _, seen := index[ref]; !seen {
			index[ref] = len(refs)
		}
		refs = append(refs, ref)
		annots = append(annots, a)
	}

	// clear InReplyTo entries whose target is not on this page (table 172)
	for _, a := range annots {
		if m, ok := a.(annotation.MarkupAnnotation); ok {
			irt := m.GetMarkup().InReplyTo
			if _, onPage := index[irt]; irt != 0 && !onPage {
				clearInReplyTo(m)
			}
		}
	}

	breakReplyCycles(refs, annots, index)

	return refs, annots, nil
}

// breakReplyCycles clears one IRT entry in each cycle the annotations of a
// page form, so that every chain of replies ends.  The index gives the first
// position of each reference in refs.
func breakReplyCycles(refs []pdf.Reference, annots []annotation.Annotation, index map[pdf.Reference]int) {
	// visited[i] is 1 plus the start of the walk which reached annotation i
	visited := make([]int, len(annots))
	var path []int
	for start := range annots {
		path = path[:0]
		i, ok := index[refs[start]], true
		for ok && visited[i] == 0 {
			visited[i] = start + 1
			path = append(path, i)
			m, isMarkup := annots[i].(annotation.MarkupAnnotation)
			if !isMarkup {
				ok = false
				break
			}
			i, ok = index[m.GetMarkup().InReplyTo]
		}
		if ok && len(path) > 0 && visited[i] == start+1 {
			// the walk came back to i, so the path from there is a cycle
			cycle := path[slices.Index(path, i):]
			clearInReplyTo(annots[slices.Min(cycle)].(annotation.MarkupAnnotation))
		}
	}
}

// clearInReplyTo removes the link from an annotation to the one it replies
// to, together with the fields which are only valid where there is a link.
func clearInReplyTo(a annotation.MarkupAnnotation) {
	m := a.GetMarkup()
	m.InReplyTo = 0
	m.RT = ""
	if text, ok := a.(*annotation.Text); ok {
		text.State = annotation.TextStateUnknown
	}
}
