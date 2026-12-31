# Unreleased

The running draft of the next release's notes. The pull request that changes
the API or a behaviour a caller could notice adds its entry here, in the
section it belongs to, as it should read to a user. When a tag is cut, this
file is emptied into the GitHub release notes (summary and what changed are
written then, from these entries) and starts again empty.

A removed or renamed identifier is written in **bold**, not in backticks: the
docs lint resolves every backticked name against the tree as it is, and a
removed one is no longer in it. Before tagging, check the Breaking section
against what gorelease reports, run from a clean checkout of the commit to be
tagged (it refuses a tree with untracked files):

```sh
go run golang.org/x/exp/cmd/gorelease@latest -base=v0.9.1
```

## Breaking changes

## Behaviour changes

- An error about a name, keyword, number or hex string longer than 64 bytes
  quotes its first 64 bytes and gives its length, rather than quoting all of
  it: an error built once per candidate parse cost the token's length each
  time.
- A `syntax.Lexer` that reads a name or hex string longer than 64 bytes at an
  offset it has read before returns the same `Token.Value` slice as the first
  time, and the value of a literal string that starts inside a longer one it
  has read is a stretch of that one's decoded bytes. Such a value's capacity
  ends with it, so an append to it copies, but a token's value, never meant to
  be modified, now must not be. The `object.String` values `Read` builds
  share bytes in the same way.
- Text in a Type 0 font whose embedded CMap declares more than 256 codespace
  ranges is cut into two-byte codes, as for a font whose CMap declares none.
  Such a CMap was already refused for its code-to-CID mapping; the code
  cutter that text extraction falls back to now refuses it too.

## Added

- `syntax.StreamCopier`, set as `Parser.Streams`, defers the copy of the
  stream data a parser reads, so that streams whose data overlaps in the
  source share one copy. `Read` uses it for every object it loads.

## Fixed

- `Read` no longer takes time or memory in the square of the file when many
  streams have a wrong `/Length` and no `endstream` of their own. Each such
  stream searched to the end of the file, or to a distant `endstream` it then
  copied everything up to: 100,000 streams without one took 108 s,
  and 50,000 that all read to one `endstream` at the end of a 2 MB file needed
  tens of gigabytes. The search now remembers what it found, so the file is
  searched once, and streams whose data overlaps share one copy of it. What
  each stream holds is unchanged. Objects are also read in file order, so a
  broken cross-reference table reports the same error on every read.
- `Read` no longer takes time in the square of the file to rebuild a damaged
  cross-reference table when the "trailer" keywords or object headers it
  parses from all run into one line of comment, or into a `<` that never
  meets its `>`: every parse scanned it again. On inputs of 100,000 or
  200,000 such keywords this took between 84 s and 170 s. The end of a
  comment's line is now remembered, and a hex string is scanned only up to
  the first byte it cannot hold, so each is scanned once. Comments, hex
  strings and the 1 MiB bound on the space between tokens read exactly as
  before.
- `Read` no longer takes time or memory in the square of the file when the
  parses it makes from many offsets all reach one long name, keyword, number or
  hex string, or many points inside one: each scanned the token to its end,
  copied and converted it, and quoted it whole in its error. Two thousand
  "trailer" keywords before a 1 MB keyword took 43 s; an object stream whose
  index points 20,000 objects into one 1 MB number ran past 30 s, and one
  whose objects are all one 1 MB name past 512 MiB. The end of a long token is
  now found once, a long name or hex string read again at the same offset is
  not rebuilt, a long number is converted from its significant digits with
  the same result to the bit, and an object stream's objects are parsed
  through one lexer. Indirect `/Length` values are also resolved once per
  length object.
- `Read` no longer takes time and memory in the square of the file when the
  parses it makes from many offsets each open a literal string that runs on
  over the ones after it: one that never closes, as after every "trailer" of
  a file of "trailer(" lines, or nested ones that each close far away. Each
  parse decoded its string to its end and kept it when its object parsed:
  8,000 such objects took 1.2 GB, and 200,000 ran past 30 s. A literal string
  longer than 256 bytes is now read once, and a string that starts inside it
  is answered from that reading, its value a stretch of the same decoded
  bytes; strings are decoded exactly as before.
- Extracting a JBIG2 image no longer hangs when a symbol dictionary or text
  region loops without progress: zero-length export runs, height classes
  with no symbols, or symbol instances placed outside the region, all of
  which the decoders go on yielding past the end of the coded data. The
  integer decoding of these loops is now charged to the stream's work budget,
  so the image fails with the budget error (as an `ExtractedImage.Note`)
  after work bounded like its pixel work. Images within the budget decode
  as before.
- Extracting text no longer takes time in the product of a string's length
  and its font's codespace ranges when the font's embedded CMap declares
  tens of thousands of them: every code was cut through all of them, and a
  page of 100,000 codes under 65,536 ranges took 40 s. The code cutter text
  extraction falls back to for a refused CMap now holds the same bound of 256
  ranges that refused it, and every cutter charges the run's work meter for
  what it cuts.
- Extracting text no longer spends its work budget, and seconds, on form
  XObjects that show no text but are drawn many times: fifteen levels of
  forms each drawing the next ten times ran a page out of its budget, and a
  form of 17 MB of white space drawn 500 times took 6 s. A form proven to add
  nothing to the text, itself and every form it can reach, is skipped when it
  is drawn again; the proof reads each form once, and a form drawn once is
  not read for it at all. Forms that show text are extracted each time they
  are drawn, as before, and the text extracted is unchanged.
- Extracting images no longer walks the same /XObject dictionary over and
  over: forms that share one resource dictionary each walked it again, and
  12,000 forms sharing a dictionary of 12,000 more took 6 s to find no image.
  A dictionary walked to the end is not walked again; the images found, and
  their order, are unchanged.
