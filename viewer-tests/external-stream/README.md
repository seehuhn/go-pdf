The code in this directory creates a test page for stream data which is
stored in an external file.  The page shows four boxes, each with the
same image of a tick.  The images differ only in where their data is
stored, so that a ticked box means that the viewer supports that way of
storing it:

1. in the PDF file, as a reference;
2. in the external file `image.bin`, named by the `/F` entry of the
   stream dictionary;
3. in the external file `image-flate.bin`, which is Flate-compressed and
   has a matching `/FFilter` entry;
4. in an embedded file stream (`/EF`) of the file specification given
   as `/F`, so that the data is inside the PDF file.

Pages 2 to 4 repeat boxes 2 to 4 one at a time.  A viewer may stop
drawing a page at the first error, in which case an empty box on page 1
can be caused by an earlier box.

Running the program writes `image.bin` and `image-flate.bin` next to
`test.pdf`.  The three files must stay in the same directory.

The PDF specification requires a reader to ignore the bytes between
`stream` and `endstream` when the stream dictionary has an `/F` entry
(7.3.8.2, Table 5).  It does not describe what a viewer does when it
cannot or will not open the external file.  A viewer may refuse to open
external files as a security policy, so empty boxes 2 and 3 are not
necessarily a defect.
