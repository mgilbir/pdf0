package syntax

import (
	"cmp"
	"slices"

	"github.com/mgilbir/pdf0/object"
)

// StreamCopier defers the copy of the stream data a Parser reads, so that
// streams whose data overlaps in the source share one copy instead of each
// holding its own.
//
// Overlap is what a damaged file does. A stream whose /Length is wrong and that
// has no endstream of its own is read up to the next endstream in the file: the
// next stream's. Sixty thousand such streams in a row each read to the same
// distant keyword, and copying each one's data on its own costs the square of
// the file — a 9 MB file needed more than 3 GB. The copy each stream would make
// is the same bytes, so one copy of their union serves every one of them.
//
// While a copier is set on a Parser, each stream it returns has Data pointing
// into the source rather than into a copy. Copy then gives every such stream
// its own bytes: a single copy of each cluster of overlapping data, with every
// stream in the cluster holding its part of it. Streams whose data does not
// overlap never share an array, so they are as independent of each other as
// streams parsed without a copier. Until Copy runs, writing to a stream's Data
// writes to the source: nothing may modify a stream from the parse, and no
// stream may leave the code that set the copier.
//
// A StreamCopier serves parses of a single source buffer.
type StreamCopier struct {
	src   []byte
	spans []streamSpan
}

type streamSpan struct {
	s      *object.Stream
	lo, hi int64
}

// add records that s.Data is src[lo:hi].
func (c *StreamCopier) add(src []byte, s *object.Stream, lo, hi int64) {
	if c.src == nil {
		c.src = src
	} else if len(src) != len(c.src) || len(src) > 0 && &src[0] != &c.src[0] {
		panic("syntax: a StreamCopier was used with two different sources")
	}
	c.spans = append(c.spans, streamSpan{s, lo, hi})
}

// Copy gives every stream parsed since the last Copy its own copy of its data,
// shared only with the streams whose data overlaps it in the source. A stream
// whose Data was since replaced — decrypted, say — is left as it is.
func (c *StreamCopier) Copy() {
	spans := c.spans[:0]
	for _, sp := range c.spans {
		if sp.hi == sp.lo {
			if len(sp.s.Data) == 0 {
				sp.s.Data = []byte{}
			}
			continue
		}
		if int64(len(sp.s.Data)) == sp.hi-sp.lo && &sp.s.Data[0] == &c.src[sp.lo] {
			spans = append(spans, sp)
		}
	}
	slices.SortFunc(spans, func(a, b streamSpan) int { return cmp.Compare(a.lo, b.lo) })
	for i := 0; i < len(spans); {
		// A cluster is a maximal run of spans each of which starts before the
		// run so far ends. Spans that only touch do not overlap: their streams
		// get separate copies.
		lo, hi := spans[i].lo, spans[i].hi
		j := i + 1
		for j < len(spans) && spans[j].lo < hi {
			hi = max(hi, spans[j].hi)
			j++
		}
		buf := make([]byte, hi-lo)
		copy(buf, c.src[lo:hi])
		for _, sp := range spans[i:j] {
			sp.s.Data = buf[sp.lo-lo : sp.hi-lo : sp.hi-lo]
		}
		i = j
	}
	clear(c.spans)
	c.spans = c.spans[:0]
}
