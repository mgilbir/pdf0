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
// Questions asked in ascending order, as the loops that parse a file object by
// object ask them, append to the span list; one asked out of order inserts,
// moving the spans after it.
type nextMemo struct {
	spans []nextSpan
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
		// i is the first span starting after y; the one before it may hold y.
		i, _ := slices.BinarySearchFunc(m.spans, y, func(s nextSpan, y int64) int {
			if s.lo <= y {
				return -1
			}
			return 1
		})
		if i > 0 {
			s := m.spans[i-1]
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
		if i < len(m.spans) && m.spans[i].lo < limit {
			limit = m.spans[i].lo
		}
		if r := search(y, limit); r >= 0 {
			m.add(i, nextSpan{lo: y, hi: r, match: true})
			return r
		}
		m.add(i, nextSpan{lo: y, hi: limit})
		y = limit
	}
	return -1
}

// add inserts s at index i, where it belongs in order, merging it into the
// span before it when that one is empty and ends where s begins, and with the
// span after it when s is empty and ends where that one begins.
func (m *nextMemo) add(i int, s nextSpan) {
	if i > 0 {
		if p := &m.spans[i-1]; !p.match && p.hi == s.lo {
			p.hi, p.match = s.hi, s.match
			if !s.match && i < len(m.spans) && m.spans[i].lo == s.hi {
				m.spans[i].lo = p.lo
				m.spans = slices.Delete(m.spans, i-1, i)
			}
			return
		}
	}
	if !s.match && i < len(m.spans) && m.spans[i].lo == s.hi {
		m.spans[i].lo = s.lo
		return
	}
	m.spans = slices.Insert(m.spans, i, s)
}
