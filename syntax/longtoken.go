package syntax

import (
	"fmt"
	"math"
	"strconv"

	"github.com/mgilbir/pdf0/internal/checked"
)

// Long tokens: a name, keyword, number or hexadecimal string far longer than
// any real file has.
//
// A parse that starts at each of many candidate offsets reaches the same long
// token from every one of them — a megabyte name after a dictionary key that
// two thousand "trailer" keywords inside a comment all lead to — or reaches
// many suffixes of one long run, when the offsets of a broken cross-reference
// table point inside it. Scanning to the token's end, copying it, converting it
// and quoting it in an error each cost its length, once per parse: a 3 MB file
// took 12 to 43 seconds.
//
// So the end of a run is found through the memo the other searches use
// (nextMemo), which scans each byte once; a token read again at the same
// offset is the same token, and its value is kept rather than rebuilt; a
// number is converted from its significant digits; and an error quotes a
// bounded prefix of the token. A token of at most longToken bytes takes the
// plain path, which costs at most that, so ordinary input is read exactly as
// before.
const longToken = 64

// Character classes for the run searches, one bit each.
const (
	classRegular = 1 << iota // not white space and not a delimiter
	classNumber              // a decimal digit or '.'
	classNonzero             // a decimal digit other than '0'
)

var byteClass = func() (t [256]uint8) {
	for c := range 256 {
		b := byte(c)
		if IsRegular(b) {
			t[c] |= classRegular
		}
		if b >= '0' && b <= '9' || b == '.' {
			t[c] |= classNumber
		}
		if b >= '1' && b <= '9' {
			t[c] |= classNonzero
		}
	}
	return t
}()

// searchClass returns the offset of the first byte in [from, limit) whose
// class bits include want (or, when invert, exclude it), or -1.
func (l *Lexer) searchClass(from, limit int64, want uint8, invert bool) int64 {
	for i := from; i < limit; i++ {
		if (byteClass[l.data[i]]&want != 0) != invert {
			l.searched += i - from
			return i
		}
	}
	l.searched += limit - from
	return -1
}

func (l *Lexer) searchNonRegular(from, limit int64) int64 {
	return l.searchClass(from, limit, classRegular, true)
}

func (l *Lexer) searchNonNumber(from, limit int64) int64 {
	return l.searchClass(from, limit, classNumber, true)
}

func (l *Lexer) searchNonzero(from, limit int64) int64 {
	return l.searchClass(from, limit, classNonzero, false)
}

func (l *Lexer) searchDot(from, limit int64) int64 {
	for i := from; i < limit; i++ {
		if l.data[i] == '.' {
			l.searched += i - from
			return i
		}
	}
	l.searched += limit - from
	return -1
}

// runEnd returns the end of the run of bytes of class c that starts at from:
// the first byte at or after it that is not one, or the end of the data. The
// first longToken bytes are read directly; a run longer than that is finished
// through the memo.
func (l *Lexer) runEnd(from int64, c uint8) int64 {
	i, lim := from, min(from+longToken, l.size)
	for i < lim && byteClass[l.data[i]]&c != 0 {
		i++
	}
	if i < lim || i == l.size || byteClass[l.data[i]]&c == 0 {
		return i
	}
	var e int64
	if c == classRegular {
		e = l.memos().regular.find(i, l.size, l.searchNonRegular)
	} else {
		e = l.memos().number.find(i, l.size, l.searchNonNumber)
	}
	if e < 0 {
		return l.size
	}
	return e
}

// dotIn returns the first '.' in [from, to), or -1.
func (l *Lexer) dotIn(from, to int64) int64 {
	if to-from <= longToken {
		for i := from; i < to; i++ {
			if l.data[i] == '.' {
				return i
			}
		}
		return -1
	}
	return l.memos().dot.find(from, to, l.searchDot)
}

// longTok is what reading a long name or hexadecimal string at one offset
// produced: the token or the error, and where the lexer was left.
type longTok struct {
	tok  Token
	err  error
	pos  int64
	name string // the name's value as a string, once the parser has asked
}

// cached returns what reading the token at offset produced before, if it was
// long enough to be kept, and leaves the lexer where that read left it.
func (l *Lexer) cached(offset int64) (Token, error, bool) {
	if l.long == nil {
		return Token{}, nil, false
	}
	c, ok := l.long[offset]
	if !ok {
		return Token{}, nil, false
	}
	l.pos = c.pos
	return c.tok, c.err, true
}

// keep records the result of reading the token at offset when the read
// covered more than longToken bytes.
func (l *Lexer) keep(offset int64, tok Token, err error) {
	if l.pos-offset <= longToken {
		return
	}
	if l.long == nil {
		l.long = make(map[int64]*longTok)
	}
	l.long[offset] = &longTok{tok: tok, err: err, pos: l.pos}
}

// nameString returns tok's value as a string, converting a long name once.
func (l *Lexer) nameString(tok Token) string {
	if len(tok.Value) > longToken && l.long != nil {
		if c, ok := l.long[tok.Offset]; ok && c.tok.Type == TokenName {
			if c.name == "" {
				c.name = string(c.tok.Value)
			}
			return c.name
		}
	}
	return string(tok.Value)
}

// quoteToken is %q of a token's bytes, bounded: an error message about a
// megabyte token, built once per candidate parse, would cost a megabyte each
// time.
func quoteToken(b []byte) string {
	if len(b) <= longToken {
		return fmt.Sprintf("%q", b)
	}
	return fmt.Sprintf("%q… (%d bytes)", b[:longToken], len(b))
}

// numErr is the strconv error for a long token, quoting only its start.
func numErr(fn string, b []byte, err error) error {
	return &strconv.NumError{Func: fn, Num: string(b[:longToken]) + "…", Err: err}
}

// source returns the range of the input that tok's value is, when its value
// is the input's own bytes (an integer or real token), so that the memo
// searches can answer questions about it.
func (l *Lexer) source(tok Token) (from, to int64, ok bool) {
	n := int64(len(tok.Value))
	if n == 0 || tok.Offset < 0 || tok.Offset+n > l.size || &tok.Value[0] != &l.data[tok.Offset] {
		return 0, 0, false
	}
	return tok.Offset, tok.Offset + n, true
}

// parseInt is strconv.ParseInt(string(tok.Value), 10, 64) for a number token,
// with the same value and the same class of error (strconv.ErrRange or
// strconv.ErrSyntax), at a cost that, for an integer token, does not grow with
// the token beyond longToken bytes: whether a long run of digits fits in an
// int64 depends only on where its first significant digit is. Only its
// message differs, quoting a bounded prefix of a long token.
func (l *Lexer) parseInt(tok Token) (int64, error) {
	from, to, ok := l.source(tok)
	if !ok || to-from <= longToken {
		return strconv.ParseInt(string(tok.Value), 10, 64)
	}
	i := from
	sign := ""
	if c := l.data[i]; c == '+' || c == '-' {
		sign = string(c)
		i++
	}
	if l.runEnd(i, classNumber) != to || l.dotIn(i, to) >= 0 {
		// Not all digits, which no integer token is: whether strconv calls it
		// out of range or malformed depends on which it meets first, so it
		// is asked.
		return strconv.ParseInt(string(tok.Value), 10, 64)
	}
	f := l.memos().nonzero.find(i, to, l.searchNonzero)
	if f < 0 {
		return 0, nil // all zeros
	}
	if to-f > 19 {
		// At least 10^19, beyond MaxInt64 and below MinInt64; strconv
		// returns the bound with the error.
		if sign == "-" {
			return math.MinInt64, numErr("ParseInt", tok.Value, strconv.ErrRange)
		}
		return math.MaxInt64, numErr("ParseInt", tok.Value, strconv.ErrRange)
	}
	v, err := strconv.ParseInt(sign+string(l.data[f:to]), 10, 64)
	if err != nil {
		return v, numErr("ParseInt", tok.Value, err.(*strconv.NumError).Err)
	}
	return v, nil
}

// longNumberDigits is how many significant digits a long number keeps when
// converted. strconv.ParseFloat itself reads at most 800 into its decimal and
// remembers only whether any digit after them is nonzero (the "truncated"
// flag), which is all that correct rounding needs: no number halfway between
// two float64 values has more than 767 significant digits. A long number is
// rewritten as those digits, a 1 standing for every nonzero digit after them,
// and a decimal exponent, which has the same correctly rounded value.
const longNumberDigits = 800

// parseNumber is ParseNumber(tok.Value) for a number token, at a cost that
// does not grow with the token beyond longNumberDigits.
func (l *Lexer) parseNumber(tok Token) (float64, bool) {
	from, to, ok := l.source(tok)
	if !ok || to-from <= longNumberDigits {
		v, _, ok := ParseNumber(tok.Value)
		return v, ok
	}
	i := from
	neg := false
	if c := l.data[i]; c == '+' || c == '-' {
		neg = c == '-'
		i++
	}
	if l.runEnd(i, classNumber) != to {
		return 0, false
	}
	dot := l.dotIn(i, to)
	if dot >= 0 && l.dotIn(dot+1, to) >= 0 {
		return 0, false // a second period
	}
	// At least longNumberDigits-1 digits remain, so the number has one.
	f := l.memos().nonzero.find(i, to, l.searchNonzero)
	if f < 0 {
		if dot < 0 {
			return 0, true // ParseNumber's integer path: +0 even for "-000"
		}
		if neg {
			return math.Copysign(0, -1), true // strconv keeps the sign of "-0.0"
		}
		return 0, true
	}
	if dot < 0 && to-f <= 18 {
		// ParseNumber's integer path, which converts an int64 exactly rounded.
		n, _, _ := checked.Decimal(l.data[f:to])
		if neg {
			n = -n
		}
		return float64(n), true
	}
	// The value is 0.d1d2d3... × 10^exp, d1 the first significant digit.
	var exp int64
	switch {
	case dot < 0:
		exp = to - f
	case dot > f:
		exp = dot - f
	default:
		exp = -(f - dot - 1)
	}
	digits := make([]byte, 0, longNumberDigits+1)
	j := f
	for ; j < to && len(digits) < longNumberDigits; j++ {
		if c := l.data[j]; c != '.' {
			digits = append(digits, c)
		}
	}
	if j < to && l.memos().nonzero.find(j, to, l.searchNonzero) >= 0 {
		digits = append(digits, '1')
	}
	return scaledDecimal(neg, digits, exp)
}
