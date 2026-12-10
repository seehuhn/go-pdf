// Copyright 2021 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"flag"
	"fmt"
	"os"

	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/cmd/internal/buildinfo"
	"seehuhn.de/go/pdf/cmd/internal/profile"
)

var (
	out        = flag.String("o", "out.pdf", "output file name")
	force      = flag.Bool("f", false, "overwrite output file if it exists")
	cpuprofile = flag.String("cpuprofile", "", "write cpu profile to `file`")
	memprofile = flag.String("memprofile", "", "write memory profile to `file`")
)

func main() {
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "pdf-copy \u2014 copy a PDF file\n")
		fmt.Fprintf(os.Stderr, "%s\n\n", buildinfo.Short("pdf-copy"))
		fmt.Fprintf(os.Stderr, "Usage:\n")
		fmt.Fprintf(os.Stderr, "  pdf-copy [options] <input.pdf>\n\n")
		fmt.Fprintf(os.Stderr, "Arguments:\n")
		fmt.Fprintf(os.Stderr, "  input.pdf   PDF file to copy\n\n")
		fmt.Fprintf(os.Stderr, "Options:\n")
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nExamples:\n")
		fmt.Fprintf(os.Stderr, "  pdf-copy input.pdf\n")
		fmt.Fprintf(os.Stderr, "  pdf-copy -o copy.pdf -f input.pdf\n")
	}
	flag.Parse()

	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(1)
	}

	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	stop, err := profile.Start(*cpuprofile, *memprofile)
	if err != nil {
		return err
	}
	defer stop()

	if !*force {
		if _, err := os.Stat(*out); !os.IsNotExist(err) {
			return fmt.Errorf("output file %q already exists (use -f to overwrite)", *out)
		}
	}

	return copyPDF(flag.Arg(0), *out)
}

func copyPDF(inFile, outFile string) (retErr error) {
	r, err := pdf.Open(inFile, nil)
	if err != nil {
		return err
	}
	defer r.Close()

	if err := checkDistinct(inFile, outFile); err != nil {
		return err
	}

	fd, err := os.Create(outFile)
	if err != nil {
		return err
	}
	defer func() {
		if retErr != nil {
			os.Remove(outFile)
		}
	}()

	err = pdf.Copy(fd, r, nil)
	closeErr := fd.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// checkDistinct returns an error if outFile exists and is the same file as
// inFile, since creating the output would destroy the input.
func checkDistinct(inFile, outFile string) error {
	outInfo, err := os.Stat(outFile)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	inInfo, err := os.Stat(inFile)
	if err != nil {
		return err
	}
	if os.SameFile(inInfo, outInfo) {
		return fmt.Errorf("output file %q is the input file", outFile)
	}
	return nil
}
