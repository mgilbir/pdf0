package syntax

import "slices"

// nextMemo answers "where is the first match at or after y, if there is one
// before w?" over one fixed buffer, for a match predicate that depends only
// on the buffer and the match position, such as "a valid endstream keyword
// starts here" or "an end-of-line byte is here". It exists because such a
// search, asked once per object, is quadratic when the answer is far: sixty
// thousand streams that each lack an endstream make sixty thousand searches to
// the end of the file. The memo makes the total work linear in the buffer
// whatever the order of the questions, and its answers are exactly the plain
// search's.
//
// What it remembers is a set of disjoint spans, sorted by lo. A span [lo, hi]
// that ends in a match says the first match at or after any position in it is
// at hi; a span [lo, hi) that does not says there is no match in it, and that
// hi has not been searched (or is the end of the buffer). Both follow from one
// search: a search from lo that first matches at r has proved that nothing in
// [lo, r) matches, and one that stops at w without a match has proved it of
// [lo, w).
//
// A new search stops where the next known span begins, since from there on the
// answer is known, and a question whose start is in an empty span continues
// from the span's end. So each byte is searched at most once over the memo's
// lifetime: the spans never overlap, and a search covers only bytes no span
// covers. Adjacent spans are merged, so a question crosses at most one empty
// span before it reaches a match, the window's end, or unsearched bytes.
//
// The spans are kept in a list of sorted chunks (spanList), so that a question
// asked out of order — an object stream's index lists its offsets in whatever
// order the file chose — inserts at the cost of one chunk, not of every span
// after it.
type nextMemo struct {
	spans spanList
}

type nextSpan struct {
	lo, hi int64
	match  bool // hi is a match; otherwise nothing in [lo, hi) is and hi is unknown
}

// find returns the first match in [y, w), or -1 when there is none
// (0 <= y <= w <= n, n the buffer's length). search(from, limit) must return
// the first match whose position is in [from, limit), or -1; it may read past
// limit to decide whether a match starting before limit is one.
func (m *nextMemo) find(y, w int64, search func(from, limit int64) int64) int64 {
	for y < w {
		// at is the first span starting after y; the one before it may hold y.
		at := m.spans.upper(y)
		if s := m.spans.before(at); s != nil {
			if s.match && y <= s.hi {
				if s.hi < w {
					return s.hi
				}
				return -1
			}
			if !s.match && y < s.hi {
				y = s.hi // nothing until hi: continue from there
				continue
			}
		}
		// y is unsearched: search up to the window or the next span.
		limit := w
		if s := m.spans.after(at); s != nil && s.lo < limit {
			limit = s.lo
		}
		if r := search(y, limit); r >= 0 {
			m.add(at, nextSpan{lo: y, hi: r, match: true})
			return r
		}
		m.add(at, nextSpan{lo: y, hi: limit})
		y = limit
	}
	return -1
}

// add inserts s at cursor at, where it belongs in order, merging it into the
// span before it when that one is empty and ends where s begins, and with the
// span after it when s is empty and ends where that one begins.
func (m *nextMemo) add(at spanCursor, s nextSpan) {
	next := m.spans.after(at)
	if p := m.spans.before(at); p != nil && !p.match && p.hi == s.lo {
		p.hi, p.match = s.hi, s.match
		if !s.match && next != nil && next.lo == s.hi {
			p.hi, p.match = next.hi, next.match
			m.spans.removeAfter(at)
		}
		return
	}
	if !s.match && next != nil && next.lo == s.hi {
		next.lo = s.lo
		return
	}
	m.spans.insert(at, s)
}

// spanList is a sorted sequence of disjoint spans, stored as sorted chunks of
// at most 2·spanChunk spans each, every chunk non-empty. A cursor names the
// gap before the span at chunk c, index i; a gap at the end of a chunk is
// always the end of the last chunk, so the span after a cursor is found in at
// most one step.
type spanList struct {
	chunks [][]nextSpan
}

const spanChunk = 512

type spanCursor struct{ c, i int }

// upper returns the cursor before the first span whose lo is greater than y.
func (l *spanList) upper(y int64) spanCursor {
	if len(l.chunks) == 0 {
		return spanCursor{}
	}
	// The first chunk whose last span starts after y holds that span; when
	// none does, the cursor is the end.
	c, _ := slices.BinarySearchFunc(l.chunks, y, func(ch []nextSpan, y int64) int {
		if ch[len(ch)-1].lo <= y {
			return -1
		}
		return 1
	})
	if c == len(l.chunks) {
		last := len(l.chunks) - 1
		return spanCursor{last, len(l.chunks[last])}
	}
	i, _ := slices.BinarySearchFunc(l.chunks[c], y, func(s nextSpan, y int64) int {
		if s.lo <= y {
			return -1
		}
		return 1
	})
	return spanCursor{c, i}
}

// before returns the span just before cursor at, or nil.
func (l *spanList) before(at spanCursor) *nextSpan {
	switch {
	case at.i > 0:
		return &l.chunks[at.c][at.i-1]
	case at.c > 0:
		ch := l.chunks[at.c-1]
		return &ch[len(ch)-1]
	}
	return nil
}

// after returns the span just after cursor at, or nil.
func (l *spanList) after(at spanCursor) *nextSpan {
	if at.c < len(l.chunks) && at.i < len(l.chunks[at.c]) {
		return &l.chunks[at.c][at.i]
	}
	return nil
}

// insert puts s at cursor at, splitting the chunk when it has grown too long.
func (l *spanList) insert(at spanCursor, s nextSpan) {
	if len(l.chunks) == 0 {
		l.chunks = [][]nextSpan{{s}}
		return
	}
	ch := slices.Insert(l.chunks[at.c], at.i, s)
	if len(ch) <= 2*spanChunk {
		l.chunks[at.c] = ch
		return
	}
	rest := slices.Clone(ch[spanChunk:])
	l.chunks[at.c] = ch[:spanChunk:spanChunk]
	l.chunks = slices.Insert(l.chunks, at.c+1, rest)
}

// removeAfter deletes the span just after cursor at, which exists.
func (l *spanList) removeAfter(at spanCursor) {
	l.chunks[at.c] = slices.Delete(l.chunks[at.c], at.i, at.i+1)
	if len(l.chunks[at.c]) == 0 {
		l.chunks = slices.Delete(l.chunks, at.c, at.c+1)
	}
}

// all returns the spans in order, for tests.
func (l *spanList) all() []nextSpan {
	var out []nextSpan
	for _, ch := range l.chunks {
		out = append(out, ch...)
	}
	return out
}
