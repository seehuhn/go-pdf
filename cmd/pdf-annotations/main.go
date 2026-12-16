// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/annotation"
	"seehuhn.de/go/pdf/annotation/decode"
	"seehuhn.de/go/pdf/cmd/internal/buildinfo"
	"seehuhn.de/go/pdf/pagetree"
)

var (
	passwdArg = flag.String("p", "", "PDF password")
)

func main() {
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "pdf-annotations — list markup annotations in a PDF file\n")
		fmt.Fprintf(os.Stderr, "%s\n\n", buildinfo.Short("pdf-annotations"))
		fmt.Fprintf(os.Stderr, "Usage:\n")
		fmt.Fprintf(os.Stderr, "  pdf-annotations [options] <file.pdf>...\n\n")
		fmt.Fprintf(os.Stderr, "Arguments:\n")
		fmt.Fprintf(os.Stderr, "  file.pdf   one or more PDF files to inspect\n\n")
		fmt.Fprintf(os.Stderr, "Options:\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if flag.NArg() < 1 {
		flag.Usage()
		os.Exit(1)
	}

	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	for _, fname := range flag.Args() {
		if err := processFile(os.Stdout, fname); err != nil {
			return err
		}
	}
	return nil
}

// annotEntry holds a decoded markup annotation together with its PDF reference.
type annotEntry struct {
	ref    pdf.Reference
	annot  annotation.Annotation
	common *annotation.Common
	markup *annotation.Markup
}

// processFile lists the markup annotations of a PDF file, page by page.
func processFile(out io.Writer, fname string) error {
	var opt *pdf.ReaderOptions
	if *passwdArg != "" {
		opt = &pdf.ReaderOptions{
			Password: *passwdArg,
		}
	}

	r, err := pdf.Open(fname, opt)
	if err != nil {
		return err
	}
	defer r.Close()

	numPages, err := pagetree.NumPages(r)
	if err != nil {
		return err
	}

	x := pdf.NewExtractor(r)
	first := true

	for pageNo := range numPages {
		_, pageDict, err := pagetree.GetPage(r, pageNo)
		if err != nil {
			return err
		}

		refs, annots, err := decode.PageAnnotations(pdf.CursorAt(x, nil), pageDict["Annots"])
		if err != nil {
			return err
		}

		// keep only markup annotations, each listed once
		var entries []annotEntry
		seen := make(map[pdf.Reference]bool)
		for i, a := range annots {
			m, isMarkup := a.(annotation.MarkupAnnotation)
			if !isMarkup || seen[refs[i]] {
				continue
			}
			seen[refs[i]] = true

			entries = append(entries, annotEntry{
				ref:    refs[i],
				annot:  a,
				common: a.GetCommon(),
				markup: m.GetMarkup(),
			})
		}

		if len(entries) == 0 {
			continue
		}

		if !first {
			fmt.Fprintln(out)
		}
		first = false
		fmt.Fprintf(out, "Page %d:\n", pageNo+1)

		printAnnotationTree(out, entries)
	}

	return nil
}

// maxIndentLevel is the number of levels of replies shown by indentation.
// Deeper replies are printed at the last level, so that the length of a line
// stays bounded and some room for the text remains.
const maxIndentLevel = 18

// printAnnotationTree builds the reply tree and prints it.
func printAnnotationTree(out io.Writer, entries []annotEntry) {
	// build index from reference to entry
	byRef := make(map[pdf.Reference]*annotEntry)
	for i := range entries {
		if entries[i].ref != 0 {
			byRef[entries[i].ref] = &entries[i]
		}
	}

	// build parent→children map
	children := make(map[pdf.Reference][]*annotEntry)
	var roots []*annotEntry
	for i := range entries {
		e := &entries[i]
		irt := e.markup.InReplyTo
		if irt != 0 {
			if _, ok := byRef[irt]; ok {
				children[irt] = append(children[irt], e)
				continue
			}
		}
		roots = append(roots, e)
	}

	// sort by creation date (dateless first)
	sortByDate(roots)
	for ref := range children {
		sortByDate(children[ref])
	}

	// print tree
	for i, root := range roots {
		if i > 0 {
			fmt.Fprintln(out)
		}
		printThread(out, root, children)
	}
}

// printThread prints an annotation, followed by all direct and indirect
// replies to it.
func printThread(out io.Writer, root *annotEntry, children map[pdf.Reference][]*annotEntry) {
	type item struct {
		entry              *annotEntry
		prefix, contPrefix string
		level              int
	}

	// the entries still to be printed, the next one last
	todo := []item{{entry: root, prefix: "  ", contPrefix: "  "}}
	for len(todo) > 0 {
		it := todo[len(todo)-1]
		todo = todo[:len(todo)-1]

		printEntry(out, it.entry, it.prefix, it.contPrefix)

		kids := children[it.entry.ref]
		for i, child := range slices.Backward(kids) {
			next := item{entry: child, prefix: it.prefix, contPrefix: it.contPrefix, level: it.level}
			if it.level < maxIndentLevel {
				next.level++
				if i == len(kids)-1 {
					next.prefix = it.contPrefix + "└─ "
					next.contPrefix = it.contPrefix + "   "
				} else {
					next.prefix = it.contPrefix + "├─ "
					next.contPrefix = it.contPrefix + "│  "
				}
			}
			todo = append(todo, next)
		}
	}
}

func sortByDate(entries []*annotEntry) {
	slices.SortStableFunc(entries, func(a, b *annotEntry) int {
		aDate := a.markup.CreationDate
		bDate := b.markup.CreationDate
		aZero := aDate.IsZero()
		bZero := bDate.IsZero()
		if aZero != bZero {
			if aZero {
				return -1
			}
			return 1
		}
		return aDate.Compare(bDate)
	})
}

// printEntry prints a single annotation.
// prefix is the indentation for the first line.
// contPrefix is the indentation for continuation lines.
func printEntry(out io.Writer, e *annotEntry, prefix, contPrefix string) {
	typeName := string(e.annot.AnnotationType())
	rect := formatRect(e.common.Rect)

	rt := e.markup.RT
	var label string
	if rt == "Group" {
		label = "Group: "
	} else if e.markup.InReplyTo != 0 {
		label = "Reply: "
	}

	// line 1: type, contents summary, rect
	contents := e.common.Contents.String()
	fmt.Fprintf(out, "%s%s%s %s\n", prefix, label, typeName, rect)

	// line 2: date and user
	var meta []string
	if !e.markup.CreationDate.IsZero() {
		meta = append(meta, e.markup.CreationDate.Format(time.DateOnly))
	}
	if !e.markup.User.IsZero() {
		meta = append(meta, e.markup.User.String())
	}
	if !e.markup.Subject.IsZero() {
		meta = append(meta, fmt.Sprintf("[%s]", e.markup.Subject))
	}
	if len(meta) > 0 {
		fmt.Fprintf(out, "%s  %s\n", contPrefix, strings.Join(meta, "  "))
	}

	// contents text, wrapped
	if contents != "" {
		printWrapped(out, contents, contPrefix+"  ", 78)
	}
}

func formatRect(r pdf.Rectangle) string {
	w := max(r.URx-r.LLx, r.LLx-r.URx)
	h := max(r.URy-r.LLy, r.LLy-r.URy)
	x := min(r.LLx, r.URx)
	y := min(r.LLy, r.URy)
	return fmt.Sprintf("(%.0fx%.0f+%.0f+%.0f)", w, h, x, y)
}

// printWrapped prints text word-wrapped at maxWidth, preserving paragraph
// breaks.  Per PDF spec 12.5.6.2, paragraphs in Contents are separated by
// carriage return (0x0D).  We also accept \n and \r\n.
func printWrapped(out io.Writer, text, indent string, maxWidth int) {
	// normalize line endings to \n
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")

	paragraphs := strings.Split(text, "\n")
	width := maxWidth - utf8.RuneCountInString(indent)
	width = max(width, 20)

	for i, para := range paragraphs {
		if i > 0 {
			fmt.Fprintf(out, "%s\n", indent)
		}
		if para == "" {
			continue
		}
		lines := wrapLine(para, width)
		for _, line := range lines {
			fmt.Fprintf(out, "%s%s\n", indent, line)
		}
	}
}

// wrapLine breaks a single paragraph into lines of at most width characters.
func wrapLine(text string, width int) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}

	var lines []string
	current := words[0]
	currentWidth := utf8.RuneCountInString(current)
	for _, word := range words[1:] {
		wordWidth := utf8.RuneCountInString(word)
		if currentWidth+1+wordWidth <= width {
			current += " " + word
			currentWidth += 1 + wordWidth
		} else {
			lines = append(lines, current)
			current = word
			currentWidth = wordWidth
		}
	}
	lines = append(lines, current)
	return lines
}
