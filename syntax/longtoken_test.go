package syntax

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/mgilbir/pdf0/internal/hostile"
	"github.com/mgilbir/pdf0/object"
)

// The scanners as they were before long tokens went through the memo: the
// oracle the new ones must agree with, byte for byte.

func oldScanName(data []byte, pos int64) (Token, int64, error) {
	offset := pos
	pos++
	start := pos
	for pos < int64(len(data)) && IsRegular(data[pos]) {
		pos++
	}
	raw := data[start:pos]
	value, err := DecodeName(raw)
	if err != nil {
		return Token{}, pos, fmt.Errorf("%w at offset %d", err, offset)
	}
	if len(value) > 0 && &value[0] == &raw[0] {
		value = append([]byte(nil), raw...)
	}
	return Token{Type: TokenName, Value: value, Offset: offset}, pos, nil
}

func oldScanNumber(data []byte, pos int64) (Token, int64, error) {
	offset, start := pos, pos
	isReal := false
	if data[pos] == '+' || data[pos] == '-' {
		pos++
	}
	for pos < int64(len(data)) {
		b := data[pos]
		if b == '.' {
			if isReal {
				return Token{}, pos, fmt.Errorf("malformed number with multiple '.' at offset %d", offset)
			}
			isReal = true
			pos++
			continue
		}
		if b >= '0' && b <= '9' {
			pos++
			continue
		}
		break
	}
	typ := TokenInteger
	if isReal {
		typ = TokenReal
	}
	return Token{Type: typ, Value: data[start:pos], Offset: offset}, pos, nil
}

var oldKeywords = map[string]TokenType{
	"true": TokenBoolean, "false": TokenBoolean, "null": TokenNull, "obj": TokenObj,
	"endobj": TokenEndObj, "stream": TokenStream, "endstream": TokenEndStream, "R": TokenRef,
	"xref": TokenXref, "trailer": TokenTrailer, "startxref": TokenStartXref,
}

func oldScanKeyword(data []byte, pos int64) (Token, int64, error) {
	offset, start := pos, pos
	for pos < int64(len(data)) && IsRegular(data[pos]) {
		pos++
	}
	word := string(data[start:pos])
	if typ, ok := oldKeywords[word]; ok {
		return Token{Type: typ, Value: data[start:pos], Offset: offset}, pos, nil
	}
	return Token{}, pos, fmt.Errorf("unknown keyword %q at offset %d", word, offset)
}

// oldScan dispatches as scanToken does, for the token kinds this file
// changed; ok is false for the others.
func oldScan(data []byte, pos int64) (tok Token, end int64, err error, ok bool) {
	switch b := data[pos]; {
	case b == '/':
		tok, end, err = oldScanName(data, pos)
	case b == '+' || b == '-' || b == '.' || b >= '0' && b <= '9':
		tok, end, err = oldScanNumber(data, pos)
	case b == '<' && (pos+1 >= int64(len(data)) || data[pos+1] != '<'):
		l := NewLexer(data)
		l.pos = pos
		tok, err = l.readHexString(pos)
		end = l.pos
	case IsRegular(b):
		tok, end, err = oldScanKeyword(data, pos)
	default:
		return Token{}, 0, nil, false
	}
	return tok, end, err, true
}

// longTokenSoup is a buffer of runs, many of them longer than longToken, of
// the bytes that make names, keywords, numbers and hex strings, with the
// bytes that end them.
func longTokenSoup(r *rand.Rand) []byte {
	var b []byte
	for len(b) < 3000 {
		n := 1 + r.IntN(200)
		switch r.IntN(9) {
		case 0:
			b = append(b, '/')
			fallthrough
		case 1:
			for range n {
				b = append(b, "ab#2Gz09"[r.IntN(8)])
			}
		case 2:
			b = append(b, "+-"[r.IntN(2)])
			fallthrough
		case 3:
			for range n {
				if r.IntN(60) == 0 {
					b = append(b, '.')
				} else {
					b = append(b, "0123456789"[r.IntN(10)])
				}
			}
		case 4:
			b = append(b, '<')
			for range n {
				b = append(b, "0aF9 \n"[r.IntN(6)])
			}
			if r.IntN(4) != 0 {
				b = append(b, '>')
			} else {
				b = append(b, 'q')
			}
		case 5:
			b = append(b, []string{"trailer", "obj", "endstream", "R", "true"}[r.IntN(5)]...)
		default:
			b = append(b, " \n/<>[]()%"[r.IntN(10)])
		}
	}
	return b
}

// TestLongTokensMatchPlainScan: through one lexer, in any order and asked any
// number of times, names, keywords, numbers and hex strings scan as the plain
// scanners did: the same token, the same error, the lexer left in the same
// place. Errors quote a bounded prefix of a long token, so their text is
// compared only for short ones.
func TestLongTokensMatchPlainScan(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	for trial := range 60 {
		data := longTokenSoup(r)
		l := NewLexer(data)
		for range 3 * len(data) {
			pos := r.Int64N(int64(len(data)))
			want, wantEnd, wantErr, ok := oldScan(data, pos)
			if !ok {
				continue
			}
			l.SetPosition(pos)
			got, gotErr := l.scanToken()
			if (gotErr != nil) != (wantErr != nil) || l.pos != wantEnd {
				t.Fatalf("trial %d at %d: got (%v, %v) ending at %d, want (%v, %v) ending at %d", trial, pos, got, gotErr, l.pos, want, wantErr, wantEnd)
			}
			if wantErr != nil {
				if wantEnd-pos <= longToken && gotErr.Error() != wantErr.Error() {
					t.Fatalf("trial %d at %d: error %q, want %q", trial, pos, gotErr, wantErr)
				}
				if len(gotErr.Error()) > 4*longToken {
					t.Fatalf("trial %d at %d: a %d-byte error message", trial, pos, len(gotErr.Error()))
				}
				continue
			}
			if got.Type != want.Type || got.Offset != want.Offset || !bytes.Equal(got.Value, want.Value) {
				t.Fatalf("trial %d at %d: got %v, want %v", trial, pos, got, want)
			}
		}
	}
}

// TestLongTokensAreScannedOnce: a parse from each of many offsets inside one
// long run reaches the run's end from every one of them, and converts what it
// read. Through one lexer, the run is searched once, whatever order the
// offsets come in. A scan or a conversion that cost the run's length each time
// would make the hundred thousand questions here cost 10^11 steps, far past
// the time limit; the counter checks the memo's own searches.
func TestLongTokensAreScannedOnce(t *testing.T) {
	const n = 1 << 20
	runs := map[string][]byte{
		"keyword": bytes.Repeat([]byte("a"), n),
		"integer": bytes.Repeat([]byte("1"), n),
		"real":    append(append(bytes.Repeat([]byte("7"), n/2), '.'), bytes.Repeat([]byte("3"), n/2)...),
		"zeros":   append(bytes.Repeat([]byte("0"), n), '5'),
	}
	for name, run := range runs {
		t.Run(name, func(t *testing.T) {
			hostile.Run(t, hostile.Limits{MaxRSS: 256 << 20, Timeout: 20 * time.Second}, func(t *testing.T) {
				data := append(append([]byte{}, run...), " 0 obj"...)
				l := NewLexer(data)
				p := NewParserFromLexer(l)
				r := rand.New(rand.NewPCG(7, 8))
				for range 100000 {
					off := r.IntN(n)
					l.SetPosition(int64(off))
					tok, err := l.NextToken()
					if name == "keyword" {
						if err == nil {
							t.Fatalf("offset %d: keyword %v, want an error", off, tok)
						}
						continue
					}
					if err != nil {
						t.Fatalf("offset %d: %v", off, err)
					}
					if tok.Type == TokenInteger {
						p.toInteger(tok)
						p.toObjectNumber(tok, math.MaxInt, "object")
					} else {
						p.toReal(tok)
					}
				}
				if l.searched > 4*int64(len(data)) {
					t.Fatalf("the searches covered %d bytes of a %d-byte buffer", l.searched, len(data))
				}
			})
		})
	}
}

// TestLongNameAndHexStringAreDecodedOnce: parses from many offsets that reach
// one long name or hex string share its value rather than each building it.
func TestLongNameAndHexStringAreDecodedOnce(t *testing.T) {
	for _, tc := range []struct{ name, token string }{
		{"name", "/" + strings.Repeat("a", 100000)},
		{"hex string", "<" + strings.Repeat("ab", 50000) + ">"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(strings.Repeat("%\n", 1000) + tc.token)
			l := NewLexer(data)
			var first *byte
			for i := range 1000 {
				l.SetPosition(int64(2 * i))
				o, err := NewParserFromLexer(l).ParseObject()
				if err != nil {
					t.Fatal(err)
				}
				var at *byte
				switch v := o.(type) {
				case object.Name:
					at = unsafe.StringData(string(v))
				case object.String:
					at = &v.Value[0]
				default:
					t.Fatalf("parsed %T", o)
				}
				if i == 0 {
					first = at
				} else if at != first {
					t.Fatalf("parse %d built its own value", i)
				}
			}
		})
	}
}

// TestLongNumbersConvertAsStrconv: a long number converts to the same value,
// bit for bit, and fails with the same class of error, as strconv on the whole
// token. The cases include the values where rounding is hardest: exact
// midpoints between adjacent float64 values, written out in full, with and
// without a nonzero digit far past the 800 that strconv keeps; the overflow
// threshold; and half the smallest subnormal.
func TestLongNumbersConvertAsStrconv(t *testing.T) {
	var cases []string
	exact := func(f *big.Float) string { return f.Text('f', 1200) }
	mid := func(a, b float64) string {
		x := new(big.Float).SetPrec(4000).SetFloat64(a)
		y := new(big.Float).SetPrec(4000).SetFloat64(b)
		return exact(x.Add(x, y).Quo(x, big.NewFloat(2)))
	}
	r := rand.New(rand.NewPCG(9, 10))
	pairs := [][2]float64{
		// The midpoints with the most significant digits, 767, lie just
		// below the smallest normal number.
		{math.Float64frombits(0x000FFFFFFFFFFFFF), math.Float64frombits(0x0010000000000000)},
		{math.Float64frombits(0x000FFFFFFFFFFFFE), math.Float64frombits(0x000FFFFFFFFFFFFF)},
		{math.Float64frombits(0x0010000000000001), math.Float64frombits(0x0010000000000002)},
		{math.MaxFloat64, math.Inf(1)},
		{0, math.SmallestNonzeroFloat64},
		{1, math.Nextafter(1, 2)},
		{0.1, math.Nextafter(0.1, 1)},
	}
	for range 40 {
		f := math.Float64frombits(r.Uint64() &^ (1 << 63))
		if math.IsInf(f, 0) || math.IsNaN(f) {
			continue
		}
		pairs = append(pairs, [2]float64{f, math.Nextafter(f, math.Inf(1))})
	}
	for _, p := range pairs {
		var m string
		if math.IsInf(p[1], 1) {
			// The overflow threshold: MaxFloat64 plus half an ulp, 2^1024 - 2^970.
			x := new(big.Float).SetPrec(4000).SetMantExp(big.NewFloat(1), 1024)
			x.Sub(x, new(big.Float).SetMantExp(big.NewFloat(1), 970))
			m = exact(x)
		} else {
			m = mid(p[0], p[1])
		}
		m = strings.TrimRight(m, "0")
		cases = append(cases, m, m+strings.Repeat("0", 2000), m+strings.Repeat("0", 2000)+"1", "-"+m+strings.Repeat("0", 900)+"3")
	}
	for range 300 {
		var b strings.Builder
		switch r.IntN(3) {
		case 1:
			b.WriteByte('-')
		case 2:
			b.WriteByte('+')
		}
		b.WriteString(strings.Repeat("0", r.IntN(1500)))
		digits := 1 + r.IntN(1500)
		dot := -1
		if r.IntN(2) == 0 {
			dot = r.IntN(digits + 1)
		}
		for i := range digits {
			if i == dot {
				b.WriteByte('.')
			}
			switch r.IntN(4) {
			case 0:
				b.WriteByte('0')
			case 1:
				b.WriteByte('9')
			default:
				b.WriteByte("0123456789"[r.IntN(10)])
			}
		}
		if dot == digits {
			b.WriteByte('.')
		}
		cases = append(cases, b.String())
	}
	cases = append(cases,
		strings.Repeat("0", 100)+"9223372036854775807",
		"-"+strings.Repeat("0", 100)+"9223372036854775808",
		strings.Repeat("0", 100)+"9223372036854775808",
		"-"+strings.Repeat("0", 2000),
		"-"+strings.Repeat("0", 1000)+"."+strings.Repeat("0", 1000),
		strings.Repeat("9", 309)+"."+strings.Repeat("9", 1000),
		strings.Repeat("1", 310)+strings.Repeat("0", 1000),
		"."+strings.Repeat("0", 400)+strings.Repeat("7", 1000),
		"-."+strings.Repeat("0", 330)+"5"+strings.Repeat("0", 1000),
	)
	for _, c := range cases {
		data := []byte(c + " ")
		l := NewLexer(data)
		tok, err := l.NextToken()
		if err != nil {
			t.Fatalf("%.80s: %v", c, err)
		}
		gotN, gotErr := l.parseInt(tok)
		wantN, wantErr := strconv.ParseInt(c, 10, 64)
		if gotN != wantN || (gotErr == nil) != (wantErr == nil) ||
			wantErr != nil && errors.Is(gotErr, strconv.ErrRange) != errors.Is(wantErr, strconv.ErrRange) {
			t.Fatalf("%.80s… (%d bytes): parseInt = %d, %v; strconv %d, %v", c, len(c), gotN, gotErr, wantN, wantErr)
		}
		gotF, gotOK := l.parseNumber(tok)
		wantF, _, wantOK := ParseNumber([]byte(c))
		if gotOK != wantOK || math.Float64bits(gotF) != math.Float64bits(wantF) {
			t.Fatalf("%.80s… (%d bytes): parseNumber = %v (%x), %v; ParseNumber %v (%x), %v", c, len(c), gotF, math.Float64bits(gotF), gotOK, wantF, math.Float64bits(wantF), wantOK)
		}
	}
}

// TestSpanListKeepsChunksNonEmpty: removing every span of a chunk removes the
// chunk, and the list stays ordered and searchable.
func TestSpanListKeepsChunksNonEmpty(t *testing.T) {
	var l spanList
	const n = 3 * spanChunk
	for k := range n {
		l.insert(l.upper(int64(10*k)), nextSpan{lo: int64(10 * k), hi: int64(10*k + 5), match: true})
	}
	if len(l.chunks) < 2 {
		t.Fatalf("%d chunks; want the inserts to have split one", len(l.chunks))
	}
	first := len(l.chunks[0])
	for range first {
		l.removeAfter(spanCursor{0, 0})
	}
	for i, ch := range l.chunks {
		if len(ch) == 0 {
			t.Fatalf("chunk %d is empty", i)
		}
	}
	all := l.all()
	if len(all) != n-first || all[0].lo != int64(10*first) {
		t.Fatalf("after removing the first chunk: %d spans starting at %d, want %d starting at %d", len(all), all[0].lo, n-first, 10*first)
	}
	for k := first; k < n; k++ {
		y := int64(10*k + 3)
		if s := l.before(l.upper(y)); s == nil || s.lo != int64(10*k) {
			t.Fatalf("the span before %d is %v, want the one at %d", y, s, 10*k)
		}
	}
}
