package syntax

import "math"

// Literal strings that many parses read.
//
// A parse from each of many candidate offsets reaches literal strings that
// other parses have read: two hundred thousand "trailer(" lines, each opening
// a string that runs to the end of the file, or nested strings that each close
// far away. Each read decoded its string to its end, so the work, and the
// memory the values held, was the square of the file.
//
// Two facts make the reads shareable. Every scan that passes a '(' at b — a
// scan from any earlier position, whatever it made of the bytes before — is
// at a character boundary at b+1, since a '(' is either a character of its own
// or the second byte of the escape \(. So the scan of a string that starts at
// b agrees, from b+1 on, with the scan of any string that contains b: the same
// characters, the same bytes contributed, and depths that differ by a
// constant. The string from b therefore ends at the first boundary after b+1
// where the containing scan's depth falls below its depth at b+1, and its
// value is a stretch of the containing string's decoded bytes. And so strings
// nest or are disjoint: one that starts inside another ends inside it, or
// where it ends.
//
// So a string longer than litDirect bytes is read once into a region: its
// decoded bytes, with a checkpoint every litBlock bytes (position, depth,
// decoded length) and a tree of the least depth in each block. A string that
// starts inside a region is answered from it: its start's depth from the
// nearest checkpoint, its end from the tree, its value a slice of the region's
// bytes. Values share the region's buffer, capped so that an append to one
// copies rather than writing over its neighbours.
//
// Regions are disjoint. A string read from before a region that runs into it
// contains it, and the two become one: the smaller is read again into the
// larger, its bytes put before or after the larger's. Each byte is read again
// only when its region at least doubles, so whatever order the strings are
// asked in, the reading is O(n log n) and the memory O(n); in the order the
// parses ask, which is mostly the file's, nothing is read twice.

// The sizes of the index; variables so that tests can shrink them.
var (
	litDirect    int64 = 256 // a string is decoded directly while it is no longer than this
	litBlock     int64 = 128 // raw bytes between checkpoints; at least 4, the longest character
	litFan       int64 = 16  // children of a node of the tree of least depths
	litPageShift uint  = 12  // the index finds regions by page of 4 KiB
)

// litIndex is a Lexer's index of the long literal strings it has read.
type litIndex struct {
	data   []byte
	pages  map[int64][]*litRegion // the regions that overlap each page
	levels int                    // of every region's tree
	// scanned counts the bytes the region scans covered, so that tests can hold
	// the total to a bound.
	scanned int64
}

// litRegion is one long string as read, with every string inside it.
type litRegion struct {
	lo, end    int64 // its '(' is at lo; end is just past its ')', or the end of the data
	terminated bool
	// Positions are raw offsets; depths and decoded lengths are in a frame of
	// the region's own, which a merge keeps for the larger region.
	hStart, dStart int64 // depth and decoded length at lo+1
	hEnd, dEnd     int64 // at end
	anchor         int64 // block j holds the boundaries in [anchor+j·litBlock, anchor+(j+1)·litBlock)
	cps            deque[litCkpt]
	mins           minTree
	dec            byteDeque
	pLo, pHi       int64 // the pages it is registered in
	dead           bool
}

// litCkpt is a block's first boundary: its position, and the depth and
// decoded length there. pos is -1 for none yet.
type litCkpt struct{ pos, h, d int64 }

func newLitIndex(data []byte) *litIndex {
	blocks := int64(len(data))/litBlock + 4
	levels := 1
	for span := int64(1); span < 2*blocks; span *= litFan {
		levels++
	}
	return &litIndex{data: data, pages: map[int64][]*litRegion{}, levels: levels}
}

// region returns the region that holds b, or nil; x may be nil.
func (x *litIndex) region(b int64) *litRegion {
	if x == nil {
		return nil
	}
	return x.containing(b)
}

// containing returns the region whose range holds b, or nil.
func (x *litIndex) containing(b int64) *litRegion {
	for _, r := range x.pages[b>>litPageShift] {
		if r.lo <= b && b < r.end {
			return r
		}
	}
	return nil
}

// startingAt returns the region whose '(' is at q, or nil.
func (x *litIndex) startingAt(q int64) *litRegion {
	for _, r := range x.pages[q>>litPageShift] {
		if r.lo == q {
			return r
		}
	}
	return nil
}

// sync registers r in the pages its range reaches that it is not yet in.
func (x *litIndex) sync(r *litRegion) {
	lo, hi := r.lo>>litPageShift, (r.end-1)>>litPageShift+1
	if r.pLo == r.pHi {
		r.pLo, r.pHi = lo, lo
	}
	for p := lo; p < r.pLo; p++ {
		x.pages[p] = append(x.pages[p], r)
	}
	for p := r.pHi; p < hi; p++ {
		x.pages[p] = append(x.pages[p], r)
	}
	r.pLo, r.pHi = lo, hi
}

// kill removes r from the index: it has been merged into another region.
// Values already taken from it keep its bytes.
func (x *litIndex) kill(r *litRegion) {
	r.dead = true
	for p := r.pLo; p < r.pHi; p++ {
		rs := x.pages[p]
		for i, o := range rs {
			if o == r {
				rs = append(rs[:i], rs[i+1:]...)
				break
			}
		}
		if len(rs) == 0 {
			delete(x.pages, p)
		} else {
			x.pages[p] = rs
		}
	}
	r.pLo, r.pHi = 0, 0
}

// build reads the string whose '(' is at b, which no region holds, into a
// region, and returns the region that holds it after any merge.
func (x *litIndex) build(b int64) *litRegion {
	r := &litRegion{lo: b, anchor: b + 1, mins: minTree{lv: make([]deque[int64], x.levels)}}
	r.record(b+1, 0, 0)
	return x.extend(r, b+1, 0, 0)
}

// extend reads on from position pos, where cur's scan has depth h and
// decoded length d, until cur's own string closes or the data ends, merging
// each region it runs into. It returns the region that holds the whole.
func (x *litIndex) extend(cur *litRegion, pos, h, d int64) *litRegion {
	data, n := x.data, int64(len(x.data))
	for pos < n {
		j := pos
		for j < n && !literalSpecial[data[j]] {
			j++
		}
		if j > pos {
			cur.dec.appendBytes(data[pos:j])
			cur.recordRun(pos, h, d, j-pos)
			x.scanned += j - pos
			d += j - pos
			pos = j
			continue
		}
		next, b, emits, dd := literalChar(data, int(pos))
		x.scanned += int64(next) - pos
		pos = int64(next)
		h += int64(dd)
		if emits {
			cur.dec.appendByte(b)
			d++
		}
		cur.record(pos, h, d)
		if h < cur.hStart {
			break
		}
		if data[pos-1] != '(' {
			continue
		}
		r := x.startingAt(pos - 1)
		if r == nil || r == cur {
			continue
		}
		// cur has reached the string of region r, and contains it.
		if pos-cur.lo >= r.end-r.lo {
			x.kill(r) // r is the smaller: cur reads its bytes again
			continue
		}
		// cur is the smaller: its bytes go in front of r's.
		x.prepend(r, cur, h, d)
		cur = r
		pos, h, d = r.end, r.hEnd, r.dEnd
		if h < cur.hStart {
			break // the whole closes where r closed
		}
	}
	cur.end, cur.hEnd, cur.dEnd = pos, h, d
	cur.terminated = h < cur.hStart
	x.sync(cur)
	return cur
}

// prepend puts cur, whose scan is at r.lo+1 with depth h and decoded length
// d, in front of r, which it contains, and removes cur from the index. cur's
// decoded bytes are copied, and its bytes read again for r's checkpoints,
// in r's frame.
func (x *litIndex) prepend(r, cur *litRegion, h, d int64) {
	shiftH, shiftD := r.hStart-h, r.dStart-d
	r.dec.prependBytes(cur.dec.bytes(cur.dStart, d))
	data, end := x.data, r.lo+1
	pos, hh, dd := cur.lo+1, cur.hStart+shiftH, cur.dStart+shiftD
	r.record(pos, hh, dd)
	for pos < end {
		j := pos
		for j < end && !literalSpecial[data[j]] {
			j++
		}
		if j > pos {
			r.recordRun(pos, hh, dd, j-pos)
			x.scanned += j - pos
			dd += j - pos
			pos = j
			continue
		}
		next, _, emits, dl := literalChar(data, int(pos))
		x.scanned += int64(next) - pos
		pos = int64(next)
		hh += int64(dl)
		if emits {
			dd++
		}
		r.record(pos, hh, dd)
	}
	r.lo, r.hStart, r.dStart = cur.lo, cur.hStart+shiftH, cur.dStart+shiftD
	x.kill(cur)
}

func (r *litRegion) block(pos int64) int64 { return floorDiv(pos-r.anchor, litBlock) }

// record notes the boundary at pos, with depth h and decoded length d.
func (r *litRegion) record(pos, h, d int64) {
	j := r.block(pos)
	r.cps.grow(j, litCkpt{pos: -1})
	if c := r.cps.at(j); c.pos < 0 || pos < c.pos {
		*c = litCkpt{pos, h, d}
	}
	r.mins.lower(j, h)
}

// recordRun notes the boundaries after each of the n bytes from pos, each a
// character that contributes itself, at depth h, the first with decoded
// length d+1.
func (r *litRegion) recordRun(pos, h, d, n int64) {
	for p := pos + 1; p <= pos+n; p = r.anchor + (r.block(p)+1)*litBlock {
		r.record(p, h, d+p-pos)
	}
}

// step reads one character, or one run of characters that contribute
// themselves, from pos but not past limit; pos is a boundary.
func (x *litIndex) step(pos, limit, h, d int64) (int64, int64, int64) {
	data := x.data
	j := pos
	for j < limit && !literalSpecial[data[j]] {
		j++
	}
	if j > pos {
		return j, h, d + j - pos
	}
	next, _, emits, dd := literalChar(data, int(pos))
	if emits {
		d++
	}
	return int64(next), h + int64(dd), d
}

// read answers the string whose '(' is at b, which region r holds: its value,
// the index past its ')' (the end of the data when unterminated), and whether
// it is terminated, as DecodeLiteralString would.
func (x *litIndex) read(r *litRegion, b int64) ([]byte, int64, bool) {
	n := int64(len(x.data))
	p0 := b + 1
	j := r.block(p0)
	c := *r.cps.at(j)
	pos, h, d := c.pos, c.h, c.d
	for pos < p0 {
		pos, h, d = x.step(pos, p0, h, d)
	}
	h0, d0 := h, d
	// The first boundary after p0 whose depth is below h0 is the end. A run
	// does not change the depth, so it is crossed whole.
	stop := min(r.anchor+(j+1)*litBlock, r.end)
	for pos < stop {
		pos, h, d = x.step(pos, stop, h, d)
		if h < h0 {
			return r.dec.slice(d0, d-1), pos, true
		}
	}
	if k, ok := r.mins.firstLess(j+1, h0); ok {
		c := *r.cps.at(k)
		pos, h, d = c.pos, c.h, c.d
		for h >= h0 {
			pos, h, d = x.step(pos, n, h, d)
		}
		return r.dec.slice(d0, d-1), pos, true
	}
	return r.dec.slice(d0, r.dEnd), n, false
}

// floorDiv is a/b rounded down, for b > 0.
func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && a < 0 {
		q--
	}
	return q
}

// deque is a sequence indexed by integers that grows at either end. Slots
// [lo, hi) are present; buf[0] is slot org.
type deque[T any] struct {
	buf         []T
	org, lo, hi int64
}

func (q *deque[T]) at(i int64) *T { return &q.buf[i-q.org] }

// grow makes slot i present, filling the slots it adds with fill. Space is
// added a whole size at a time at the end that needs it, so that growth at
// either end costs O(1) a slot.
func (q *deque[T]) grow(i int64, fill T) {
	if q.lo == q.hi {
		q.buf = make([]T, 8)
		q.org, q.lo, q.hi = i, i, i+1
		q.buf[0] = fill
		return
	}
	if i >= q.lo && i < q.hi {
		return
	}
	size := q.hi - q.lo
	if i < q.lo {
		if i < q.org {
			newOrg := i - size
			nb := make([]T, q.org+int64(len(q.buf))-newOrg)
			copy(nb[q.lo-newOrg:], q.buf[q.lo-q.org:q.hi-q.org])
			q.buf, q.org = nb, newOrg
		}
		for k := i; k < q.lo; k++ {
			*q.at(k) = fill
		}
		q.lo = i
		return
	}
	if i >= q.org+int64(len(q.buf)) {
		nb := make([]T, i+1+size-q.org)
		copy(nb[q.lo-q.org:], q.buf[q.lo-q.org:q.hi-q.org])
		q.buf = nb
	}
	for k := q.hi; k <= i; k++ {
		*q.at(k) = fill
	}
	q.hi = i + 1
}

// byteDeque holds a region's decoded bytes, at logical indexes [lo, hi);
// buf[0] is index org. Growth reallocates rather than moving bytes in place,
// so the values sliced from it before stay as they were.
type byteDeque struct {
	buf         []byte
	org, lo, hi int64
}

func (q *byteDeque) appendByte(b byte) {
	if q.hi-q.org == int64(len(q.buf)) {
		q.room(0, 1)
	}
	q.buf[q.hi-q.org] = b
	q.hi++
}

func (q *byteDeque) appendBytes(p []byte) {
	if q.hi-q.org+int64(len(p)) > int64(len(q.buf)) {
		q.room(0, int64(len(p)))
	}
	copy(q.buf[q.hi-q.org:], p)
	q.hi += int64(len(p))
}

func (q *byteDeque) prependBytes(p []byte) {
	if q.lo-q.org < int64(len(p)) {
		q.room(int64(len(p)), 0)
	}
	copy(q.buf[q.lo-q.org-int64(len(p)):], p)
	q.lo -= int64(len(p))
}

// room reallocates with at least front free bytes before lo and back after
// hi, adding as much again as is held, at the end that needs it.
func (q *byteDeque) room(front, back int64) {
	size := q.hi - q.lo
	f, b := q.lo-q.org, int64(len(q.buf))-(q.hi-q.org)
	if front > 0 {
		f = front + size
	}
	if back > 0 {
		b = back + size
	}
	nb := make([]byte, f+size+b)
	copy(nb[f:], q.buf[q.lo-q.org:q.hi-q.org])
	q.buf, q.org = nb, q.lo-f
}

// bytes returns indexes [a, b) for reading now.
func (q *byteDeque) bytes(a, b int64) []byte { return q.buf[a-q.org : b-q.org] }

// slice returns indexes [a, b) as a value: its capacity ends at b, so an
// append to it copies.
func (q *byteDeque) slice(a, b int64) []byte { return q.buf[a-q.org : b-q.org : b-q.org] }

// minTree holds the least depth of each block, and of each group of litFan
// nodes of the level below, so that the first block after a given one whose
// least depth is below a given depth is found in O(litFan · levels). Depths
// only fall as boundaries are recorded, and blocks are added at either end.
type minTree struct {
	lv []deque[int64]
}

// lower records depth v in block j.
func (t *minTree) lower(j, v int64) {
	g := j
	for l := range t.lv {
		d := &t.lv[l]
		d.grow(g, math.MaxInt64)
		p := d.at(g)
		if *p <= v {
			return // and so is every node above it
		}
		*p = v
		g = floorDiv(g, litFan)
	}
}

// firstLess returns the first block at or after j whose least depth is below
// x, if there is one.
func (t *minTree) firstLess(j, x int64) (int64, bool) {
	g := j
	for l := range t.lv {
		d := &t.lv[l]
		end := d.hi
		if l+1 < len(t.lv) {
			end = min(end, (floorDiv(g, litFan)+1)*litFan)
		}
		for k := max(g, d.lo); k < end; k++ {
			if *d.at(k) < x {
				return t.descend(l, k, x), true
			}
		}
		if end >= d.hi {
			return 0, false
		}
		g = floorDiv(g, litFan) + 1
	}
	return 0, false
}

// descend returns the first block under node k of level l whose least depth
// is below x; there is one. firstLess descends only into nodes after the
// query's own group, all of whose children are present.
func (t *minTree) descend(l int, k, x int64) int64 {
	for ; l > 0; l-- {
		d := &t.lv[l-1]
		c := k * litFan
		for *d.at(c) >= x {
			c++
		}
		k = c
	}
	return k
}
