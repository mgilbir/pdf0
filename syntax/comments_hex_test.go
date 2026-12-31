package syntax

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"
)

// TestNextMemoMatchesPlainSearch: whatever windows and order the questions
// come in, the memo answers each as a search of [y, w) does, and searches no
// byte twice. The predicate is "the byte is 'x'".
func TestNextMemoMatchesPlainSearch(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for trial := range 500 {
		n, every := int64(1+r.IntN(300)), 12
		if trial%50 == 7 {
			// Enough spans to split chunks and merge across them.
			n, every = int64(10*spanChunk+r.IntN(20*spanChunk)), 2
		}
		data := make([]byte, n)
		for i := range data {
			if r.IntN(every) == 0 {
				data[i] = 'x'
			} else {
				data[i] = '.'
			}
		}
		plain := func(y, w int64) int64 {
			if i := bytes.IndexByte(data[y:w], 'x'); i >= 0 {
				return y + int64(i)
			}
			return -1
		}
		var m nextMemo
		var searched int64
		search := func(from, limit int64) int64 {
			if from >= limit {
				t.Fatalf("trial %d: search of an empty range [%d, %d)", trial, from, limit)
			}
			got := plain(from, limit)
			if got >= 0 {
				searched += got - from
			} else {
				searched += limit - from
			}
			return got
		}
		for range 4 * n {
			y := r.Int64N(n + 1)
			w := y + r.Int64N(n-y+1)
			if trial%2 == 0 {
				w = n // no window, as the endstream search asks
			}
			if trial%50 == 7 {
				w = min(n, y+r.Int64N(24)) // small windows leave many spans
			}
			if got, want := m.find(y, w, search), plain(y, w); got != want {
				t.Fatalf("trial %d (%q): find(%d, %d) = %d, the plain search %d", trial, data, y, w, got, want)
			}
		}
		if searched > n {
			t.Fatalf("trial %d: the searches covered %d bytes of a %d-byte buffer", trial, searched, n)
		}
		if trial%50 == 7 && len(m.spans.chunks) < 2 {
			t.Fatalf("trial %d: %d chunks; the trial is meant to split them", trial, len(m.spans.chunks))
		}
		for _, ch := range m.spans.chunks {
			if len(ch) == 0 || len(ch) > 2*spanChunk {
				t.Fatalf("trial %d: a chunk of %d spans", trial, len(ch))
			}
		}
		spans := m.spans.all()
		for i := 1; i < len(spans); i++ {
			if p, s := spans[i-1], spans[i]; s.lo <= p.hi || !p.match && p.hi == s.lo {
				t.Fatalf("trial %d: spans %v and %v overlap or were not merged", trial, p, s)
			}
		}
	}
}

// oldSkipWhitespaceAndComments is skipWhitespaceAndComments as it was before
// the comment's end came from the memo: byte by byte, checking the gap bound
// before every byte. It is the oracle the memo version must agree with.
func oldSkipWhitespaceAndComments(l *Lexer) bool {
	start := l.pos
	for !l.atEnd() {
		if l.pos-start > maxTokenGap {
			return false
		}
		b := l.peek()
		if IsWhitespace(b) {
			l.advance()
			continue
		}
		if b == '%' {
			for !l.atEnd() {
				if l.pos-start > maxTokenGap {
					return false
				}
				c := l.advance()
				if c == '\r' || c == '\n' {
					break
				}
			}
			continue
		}
		break
	}
	return true
}

// TestSkipCommentsMatchesByteScan: from every position of inputs built from
// comments, line ends and white space, the skip stops where the byte-by-byte
// scan stopped and reports what it reported, with one lexer — one memo — for
// all of them, asked in random order. Some inputs are longer than the gap
// bound, so that both ways the bound ends a skip are compared.
func TestSkipCommentsMatchesByteScan(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	pieces := []string{"%", "% c", "\n", "\r", "\r\n", " ", "\t", "x", "%%", "/N"}
	for trial := range 60 {
		var b []byte
		for len(b) < 200 {
			b = append(b, pieces[r.IntN(len(pieces))]...)
		}
		if trial%4 == 0 {
			// A comment run longer than the gap bound, with and without an
			// end of line after it.
			b = append(b, '%')
			b = append(b, bytes.Repeat([]byte("y"), maxTokenGap+r.IntN(40)-20)...)
			if trial%8 == 0 {
				b = append(b, '\n', '1')
			}
		}
		starts := r.Perm(len(b) + 1)
		if len(starts) > 300 {
			starts = starts[:300]
		}
		l := NewLexer(b)
		for _, s := range starts {
			l.SetPosition(int64(s))
			ok := l.skipWhitespaceAndComments()
			o := NewLexer(b)
			o.SetPosition(int64(s))
			wantOK := oldSkipWhitespaceAndComments(o)
			if ok != wantOK || l.pos != o.pos {
				t.Fatalf("trial %d, from %d: skip = (%v, %d), byte scan (%v, %d)", trial, s, ok, l.pos, wantOK, o.pos)
			}
		}
		if l.searched > int64(len(b)) {
			t.Fatalf("trial %d: the end-of-line searches covered %d bytes of %d", trial, l.searched, len(b))
		}
	}

	// The bound itself, which random starts rarely land on: a comment whose
	// end of line falls on every offset around it, after white space or not,
	// followed by a token, by more input, or by nothing.
	for _, lead := range []string{"", "  ", "\n\n\n"} {
		for d := -3; d <= 3; d++ {
			for _, after := range []string{"", "\n", "\n1", "y"} {
				b := []byte(lead + "%")
				b = append(b, bytes.Repeat([]byte("y"), maxTokenGap-len(b)+d)...)
				b = append(b, after...)
				l, o := NewLexer(b), NewLexer(b)
				ok, wantOK := l.skipWhitespaceAndComments(), oldSkipWhitespaceAndComments(o)
				if ok != wantOK || l.pos != o.pos {
					t.Fatalf("lead %q, %+d, then %q: skip = (%v, %d), byte scan (%v, %d)", lead, d, after, ok, l.pos, wantOK, o.pos)
				}
			}
		}
	}
}

// oldScanHexString is the hex string scan as it was: find the '>' first, then
// decode and refuse a byte that is neither a digit nor white space.
func oldScanHexString(data []byte, at int) (value []byte, ok bool) {
	start := at + 1
	rel := bytes.IndexByte(data[start:], '>')
	if rel < 0 {
		return nil, false
	}
	return DecodeHexString(data[start : start+rel])
}

// TestScanHexMatchesFindThenDecode: a hex string the old scan read, the new
// one reads to the same value and end; one it refused, it refuses.
func TestScanHexMatchesFindThenDecode(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 8))
	alphabet := []byte("0123456789abcdefABCDEF \n\t>g<z")
	for trial := range 3000 {
		b := []byte{'<'}
		for range r.IntN(30) {
			b = append(b, alphabet[r.IntN(len(alphabet))])
		}
		l := NewLexer(b)
		tok, err := l.scanHexString(0)
		want, wantOK := oldScanHexString(b, 0)
		if (err == nil) != wantOK {
			t.Fatalf("trial %d (%q): err = %v, the old scan ok = %v", trial, b, err, wantOK)
		}
		if err == nil {
			if !bytes.Equal(tok.Value, want) {
				t.Fatalf("trial %d (%q): value %x, the old scan %x", trial, b, tok.Value, want)
			}
			if end := int64(bytes.IndexByte(b, '>') + 1); l.pos != end {
				t.Fatalf("trial %d (%q): stopped at %d, want %d", trial, b, l.pos, end)
			}
		}
	}
}

// TestCommentsAndHexAreScannedOnceAcrossObjects: parsing many objects of one
// buffer with one lexer, as Read does, a line of "%" text and a '<' with no
// '>' are each scanned once, not once per object that reaches them. Scanning
// from every object to the end of the line, or to the end of the file, was
// quadratic.
func TestCommentsAndHexAreScannedOnceAcrossObjects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		object string
	}{
		{"comment", "%d 0 obj %%"},     // every header on one line of comment
		{"hex", "%d 0 obj <\n"},        // a '<' that never closes
		{"hex closed", "%d 0 obj <\n"}, // ... and one '>' at the very end
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			var offsets []int64
			for k := range 5000 {
				offsets = append(offsets, int64(b.Len()))
				fmt.Fprintf(&b, tc.object, k+1)
			}
			if tc.name == "hex closed" {
				b.WriteString(">")
			}
			data := b.Bytes()
			l := NewLexer(data)
			for _, off := range offsets {
				l.SetPosition(off)
				if _, err := NewParserFromLexer(l).ParseIndirectObject(); err == nil {
					t.Fatalf("object at %d parsed; none of these is an object", off)
				}
			}
			if l.searched > 2*int64(len(data)) {
				t.Fatalf("the scans covered %d bytes of a %d-byte buffer", l.searched, len(data))
			}
		})
	}
}
