package syntax

import (
	"bytes"
	"math/bits"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgilbir/pdf0/internal/hostile"
)

// oldScanLiteral is scanLiteral as it was before literalChar was split out of
// it: the oracle for the character syntax.
func oldScanLiteral(data []byte, i int) ([]byte, int, bool) {
	out := make([]byte, 0, 16)
	n := len(data)
	i++
	depth := 1
	for i < n {
		c := data[i]
		i++
		switch c {
		case '(':
			depth++
			out = append(out, '(')
		case ')':
			depth--
			if depth == 0 {
				return out, i, true
			}
			out = append(out, ')')
		case '\r':
			if i < n && data[i] == '\n' {
				i++
			}
			out = append(out, '\n')
		case '\\':
			if i >= n {
				return out, n, false
			}
			e := data[i]
			i++
			switch e {
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case '\r':
				if i < n && data[i] == '\n' {
					i++
				}
			case '\n':
			default:
				if e >= '0' && e <= '7' {
					v := int(e - '0')
					for k := 0; k < 2 && i < n && data[i] >= '0' && data[i] <= '7'; k++ {
						v = v<<3 | int(data[i]-'0')
						i++
					}
					out = append(out, byte(v))
				} else {
					out = append(out, e)
				}
			}
		default:
			out = append(out, c)
		}
	}
	return out, n, false
}

// stringSoup is a buffer dense in the bytes literal strings treat specially:
// parentheses, backslashes, octal digits and line ends, with runs of plain
// bytes.
func stringSoup(r *rand.Rand, n int) []byte {
	b := make([]byte, 0, n)
	for len(b) < n {
		switch k := r.IntN(20); {
		case k < 5:
			b = append(b, '(')
		case k < 9:
			b = append(b, ')')
		case k < 12:
			b = append(b, '\\')
		case k < 14:
			b = append(b, "01234567"[r.IntN(8)])
		case k < 16:
			b = append(b, "\r\nnrtbf"[r.IntN(7)])
		default:
			b = append(b, strings.Repeat("a", 1+r.IntN(30))...)
		}
	}
	return b[:n]
}

// TestDecodeLiteralStringMatchesOldScan: decoding through literalChar is the
// walk it replaced, at every '(' of buffers dense in what makes strings hard.
func TestDecodeLiteralStringMatchesOldScan(t *testing.T) {
	r := rand.New(rand.NewPCG(11, 12))
	for trial := range 300 {
		data := stringSoup(r, 1+r.IntN(400))
		for i, c := range data {
			if c != '(' {
				continue
			}
			wv, we, wt := oldScanLiteral(data, i)
			gv, ge, gt := DecodeLiteralString(data, i)
			if !bytes.Equal(gv, wv) || ge != we || gt != wt {
				t.Fatalf("trial %d at %d of %q: got %q %d %v, want %q %d %v", trial, i, data, gv, ge, gt, wv, we, wt)
			}
			if e, term := LiteralStringEnd(data, i); e != we || term != wt {
				t.Fatalf("trial %d at %d: LiteralStringEnd %d %v, want %d %v", trial, i, e, term, we, wt)
			}
		}
	}
}

// withLitSizes runs f with the index's sizes set to direct, block, fan and
// pages of 1<<page bytes.
func withLitSizes(t *testing.T, direct, block, fan int64, page uint, f func()) {
	t.Helper()
	od, ob, of, op := litDirect, litBlock, litFan, litPageShift
	litDirect, litBlock, litFan, litPageShift = direct, block, fan, page
	defer func() { litDirect, litBlock, litFan, litPageShift = od, ob, of, op }()
	f()
}

// readAll asks the lexer for the string at each offset in order, checks each
// answer against DecodeLiteralString, appends to each value as a caller may,
// and returns the values it got.
func readAll(t *testing.T, data []byte, l *Lexer, order []int) [][]byte {
	t.Helper()
	var got [][]byte
	for _, i := range order {
		wv, we, wt := DecodeLiteralString(data, i)
		l.SetPosition(int64(i))
		tok, err := l.scanToken()
		if !wt {
			if err == nil || l.pos != int64(len(data)) {
				t.Fatalf("at %d: got %v, %v ending at %d; want the unterminated error", i, tok, err, l.pos)
			}
			continue
		}
		if err != nil || !bytes.Equal(tok.Value, wv) || l.pos != int64(we) {
			t.Fatalf("at %d: got %q, %v ending at %d; want %q ending at %d", i, tok.Value, err, l.pos, wv, we)
		}
		// A caller may append to a value: that must not write over another.
		_ = append(tok.Value, 'X', 'Y', 'Z')
		got = append(got, tok.Value)
	}
	return got
}

// checkIndex checks the index's invariants: live regions are disjoint, each
// is registered in every page it overlaps and no other, and every block of a
// region has its checkpoint.
func checkIndex(t *testing.T, x *litIndex) {
	t.Helper()
	if x == nil {
		return
	}
	live := map[*litRegion]bool{}
	for p, rs := range x.pages {
		for _, r := range rs {
			if r.dead {
				t.Fatalf("page %d holds a dead region", p)
			}
			if p < r.lo>>litPageShift || p > (r.end-1)>>litPageShift {
				t.Fatalf("page %d holds region [%d, %d), which does not reach it", p, r.lo, r.end)
			}
			live[r] = true
		}
	}
	var rs []*litRegion
	for r := range live {
		rs = append(rs, r)
		for p := r.lo >> litPageShift; p <= (r.end-1)>>litPageShift; p++ {
			if !slices.Contains(x.pages[p], r) {
				t.Fatalf("region [%d, %d) is missing from page %d", r.lo, r.end, p)
			}
		}
		for j := r.cps.lo; j < r.cps.hi; j++ {
			if r.cps.at(j).pos < 0 {
				t.Fatalf("region [%d, %d): block %d has no checkpoint", r.lo, r.end, j)
			}
		}
	}
	slices.SortFunc(rs, func(a, b *litRegion) int { return int(a.lo - b.lo) })
	for i := 1; i < len(rs); i++ {
		if rs[i].lo < rs[i-1].end {
			t.Fatalf("regions [%d, %d) and [%d, %d) overlap", rs[i-1].lo, rs[i-1].end, rs[i].lo, rs[i].end)
		}
	}
}

// TestLongStringsMatchDecode: through one lexer, with an index small enough
// that strings of a few bytes are regions, merge, and need the tree, every
// string reads as DecodeLiteralString reads it, in ascending, descending,
// random and repeated order; the values handed out never change afterwards;
// and the index stays consistent.
func TestLongStringsMatchDecode(t *testing.T) {
	sizes := []struct {
		direct, block, fan int64
		page               uint
	}{{0, 4, 2, 4}, {8, 4, 2, 6}, {3, 8, 3, 3}, {256, 128, 16, 12}}
	for _, sz := range sizes {
		withLitSizes(t, sz.direct, sz.block, sz.fan, sz.page, func() {
			r := rand.New(rand.NewPCG(13, uint64(sz.direct)))
			for trial := range 200 {
				data := stringSoup(r, 1+r.IntN(3000))
				var opens []int
				for i, c := range data {
					if c == '(' {
						opens = append(opens, i)
					}
				}
				order := slices.Clone(opens)
				switch trial % 4 {
				case 1:
					slices.Reverse(order)
				case 2:
					r.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
				case 3:
					for range len(opens) {
						order = append(order, opens[r.IntN(len(opens)+1)%max(len(opens), 1)])
					}
					r.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
				}
				l := NewLexer(data)
				got := readAll(t, data, l, order)
				checkIndex(t, l.lits)
				// Read everything again: answers from the index as it ended.
				got = append(got, readAll(t, data, l, opens)...)
				// No value changed after it was handed out.
				k := 0
				for _, pass := range [][]int{order, opens} {
					for _, i := range pass {
						wv, _, wt := DecodeLiteralString(data, i)
						if !wt {
							continue
						}
						if !bytes.Equal(got[k], wv) {
							t.Fatalf("sizes %v trial %d: the value read at %d changed to %q, want %q", sz, trial, i, got[k], wv)
						}
						k++
					}
				}
			}
		})
	}
}

// TestLongStringsAreReadOnce bounds the reading the index does over a file of
// nested strings that each run far: in the order a file is parsed nothing is
// read twice, and in any order a byte is read again only when its region at
// least doubles.
func TestLongStringsAreReadOnce(t *testing.T) {
	var data []byte
	for k := range 20000 {
		data = append(data, "trailer("...)
		if k%3 == 0 {
			data = append(data, ")\\("...)
		}
	}
	data = append(data, strings.Repeat(")", 10000)...)
	var opens []int
	for i, c := range data {
		if c == '(' {
			opens = append(opens, i)
		}
	}
	n := int64(len(data))
	logN := int64(bits.Len64(uint64(n)))
	r := rand.New(rand.NewPCG(15, 16))
	for _, tc := range []struct {
		name  string
		order func([]int)
		bound int64
	}{
		{"ascending", func([]int) {}, 2 * n},
		{"descending", slices.Reverse[[]int], 4 * n * logN},
		{"random", func(o []int) { r.Shuffle(len(o), func(i, j int) { o[i], o[j] = o[j], o[i] }) }, 4 * n * logN},
	} {
		t.Run(tc.name, func(t *testing.T) {
			order := slices.Clone(opens)
			tc.order(order)
			// Only the reading is measured here; the answers are checked
			// by TestLongStringsMatchDecode, against a decoder that would
			// itself take the square of this buffer.
			l := NewLexer(data)
			for _, i := range order {
				l.SetPosition(int64(i))
				l.scanToken()
			}
			if l.lits.scanned > tc.bound {
				t.Fatalf("the index read %d bytes of a %d-byte buffer; the bound is %d", l.lits.scanned, n, tc.bound)
			}
		})
	}
}

// TestLongStringsMergeIntoTheLarger: two thousand long strings read first,
// then the one that contains them all. Each it reaches is the smaller, so it
// reads each again rather than being read again itself into each: twice the
// buffer, not the square of the count.
func TestLongStringsMergeIntoTheLarger(t *testing.T) {
	data := []byte("(" + strings.Repeat("("+strings.Repeat("x", 300)+")", 2000) + ")")
	l := NewLexer(data)
	for i := 1; i < len(data)-1; i += 302 {
		l.SetPosition(int64(i))
		if _, err := l.scanToken(); err != nil {
			t.Fatal(err)
		}
	}
	l.SetPosition(0)
	tok, err := l.scanToken()
	if err != nil || len(tok.Value) != len(data)-2 {
		t.Fatalf("the outer string: %d bytes, %v; want %d", len(tok.Value), err, len(data)-2)
	}
	if n := int64(len(data)); l.lits.scanned > 2*n {
		t.Fatalf("the index read %d bytes of a %d-byte buffer; the bound is %d", l.lits.scanned, n, 2*n)
	}
}

// TestLongStringsInAnyOrderAreFast: a hundred thousand strings that each run
// to the end of a megabyte, asked from the last to the first, as no parse asks
// but a file could arrange. Each new string contains every one asked before
// it, so reading each again took 10^11 steps.
func TestLongStringsInAnyOrderAreFast(t *testing.T) {
	hostile.Run(t, hostile.Limits{MaxRSS: 512 << 20, Timeout: 20 * time.Second}, func(t *testing.T) {
		data := bytes.Repeat([]byte("(abcdefghi"), 100000)
		l := NewLexer(data)
		var vals [][]byte
		for i := len(data) - 10; i >= 0; i -= 10 {
			l.SetPosition(int64(i))
			if _, err := l.scanToken(); err == nil {
				t.Fatalf("at %d: a string that never closes read as closed", i)
			}
		}
		// And closed, so that every value is kept: still one copy.
		data = append(data, bytes.Repeat([]byte(")"), 100000)...)
		l = NewLexer(data)
		for i := 1000000 - 10; i >= 0; i -= 10 {
			l.SetPosition(int64(i))
			tok, err := l.scanToken()
			if err != nil {
				t.Fatalf("at %d: %v", i, err)
			}
			vals = append(vals, tok.Value)
		}
		if want := 1000000 - 1 + 99999; len(vals[len(vals)-1]) != want {
			t.Fatalf("the outermost value has %d bytes, want %d", len(vals[len(vals)-1]), want)
		}
	})
}
