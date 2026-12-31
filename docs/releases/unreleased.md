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
