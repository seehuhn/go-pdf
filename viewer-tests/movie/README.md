# Movie annotations

Two `go run .` programs write a `test.pdf` playing a 30-second 320x240
timestamp-counter clip (with a per-second audio tick) through the deprecated
Movie annotation (§13.4.5, removed in PDF 2.0), using the default
activation parameters: clicking the annotation rectangle plays the movie in
place.  Both pages, and the two in `../media/`, share one A5 landscape
layout from `../internal/moviepage`, so that what a viewer does with any of
the four can be compared against the others without allowing for a change
of page geometry.

## The variants

- **embedded/** — the movie is embedded in the PDF as an `/EF` file
  specification; every conformant viewer has the bytes.
- **external/** — the file specification names `movie.mp4` relative to the
  PDF, with no embedded data.  Running the program also writes
  `movie.mp4` next to `test.pdf`, as a copy of the shared clip in
  `../internal/testmovie`.  It is a regular file rather than a symbolic
  link, because a viewer may refuse to follow a link which leads out of
  the PDF's directory.

Movie support is rare outside Adobe's viewers; the point of the survey is
to record which viewers still honour the annotation at all, and whether
they resolve the **external/** variant.  The sibling `../media/` tests
probe the same two delivery modes through Screen annotations and Rendition
actions, which give finer control over playback.

The clip itself lives once in `../internal/testmovie`; regenerate it there
with `go generate` (needs ffmpeg).
