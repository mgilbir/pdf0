package syntax

import "slices"

// nextMemo answers "where is the first match at or after y?" over one fixed
// buffer, for a match predicate that depends only on the buffer and the match
// position, such as "a valid endstream keyword starts here". It exists because
// such a search, asked once per object, is quadratic when the answer is far:
// sixty thousand streams that each lack an endstream make sixty thousand
// searches to the end of the file. The memo makes the total work linear in the
// buffer whatever the order of the questions, and its answers are exactly the
// plain search's.
//
// What it remembers is a set of disjoint spans [lo, hi], sorted by lo. A span
// says that the first match at or after any position in it is at (at == hi),
// or that there is none before the end of the buffer (at == -1, hi == the
// buffer's length). Both follow from one search: a search from lo that first
// matches at r has proved that nothing in [lo, r) matches, so every start in
// [lo, r] has the answer r.
//
// A new search stops where the next known span begins, since from there on the
// answer is already known. So each byte is searched at most once over the
// memo's lifetime: the spans never overlap, and a search covers only bytes no
// span covers.
type nextMemo struct {
	spans []nextSpan
}

type nextSpan struct{ lo, hi, at int64 }

// find returns the first match at or after y (0 <= y <= n), or -1 when there
// is none before n, the buffer's length. search(from, limit) must return the
// first match whose position is in [from, limit), or -1; it may read past
// limit to decide whether a match starting before limit is one.
func (m *nextMemo) find(y, n int64, search func(from, limit int64) int64) int64 {
	// i is the first span starting after y; the one before it may contain y.
	i, _ := slices.BinarySearchFunc(m.spans, y, func(s nextSpan, y int64) int {
		if s.lo <= y {
			return -1
		}
		return 1
	})
	if i > 0 && y <= m.spans[i-1].hi {
		return m.spans[i-1].at
	}
	limit := n
	if i < len(m.spans) {
		limit = m.spans[i].lo
	}
	if r := search(y, limit); r >= 0 {
		m.spans = slices.Insert(m.spans, i, nextSpan{lo: y, hi: r, at: r})
		return r
	}
	if i < len(m.spans) {
		// Nothing in [y, limit): the answer is the next span's, which now
		// starts at y.
		m.spans[i].lo = y
		return m.spans[i].at
	}
	m.spans = slices.Insert(m.spans, i, nextSpan{lo: y, hi: n, at: -1})
	return -1
}
