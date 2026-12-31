package syntax

import (
	"bytes"
	"errors"
	"fmt"
)

// The decoders for the three token forms whose bytes are not their value:
// literal strings (escapes, line continuations, end-of-line normalisation),
// hexadecimal strings, and names (#xx escapes). ISO 32000-2 7.3.4 and 7.3.5.
//
// They are the one definition of that syntax in the module. The object lexer
// here uses them, and so does the content-stream lexer in internal/core: a
// content stream's strings are the same PDF strings, and when the two lexers
// carried their own copies they drifted — one honoured backslash-newline line
// continuation and the other did not, one skipped a non-hex byte and the
// other read it as a zero nibble — so PDF/A and PDF/UA saw different glyph
// codes in the same Identity-H string (audit 2026-09-22 C150).

// LiteralStringEnd returns the index just past the ')' that closes the literal
// string whose '(' is at data[i], and whether one was found. An unterminated
// string ends at len(data).
func LiteralStringEnd(data []byte, i int) (end int, terminated bool) {
	end, terminated, _ = scanLiteral(data, i, nil, len(data))
	return end, terminated
}

// DecodeLiteralString decodes the literal string whose '(' is at data[i],
// returning its value, the index just past the closing ')' (len(data) when
// unterminated), and whether it was terminated.
//
// Escapes are those of Table 3: \n \r \t \b \f \( \) \\, one to three octal
// digits (the high-order overflow of \777 is ignored), and a backslash before
// an end-of-line marker, which continues the line and contributes nothing. An
// unescaped end-of-line marker — CR, LF or CR LF — is a single LF. A backslash
// before any other byte is dropped and the byte kept. Balanced parentheses need
// no escape.
func DecodeLiteralString(data []byte, i int) (value []byte, end int, terminated bool) {
	out := make([]byte, 0, 16)
	end, terminated, _ = scanLiteral(data, i, &out, len(data))
	return out, end, terminated
}

// literalSpecial marks the bytes that literalChar does more with than stand
// for themselves; every other byte of a literal string's body is a character
// of its own that contributes itself and leaves the depth alone.
var literalSpecial = [256]bool{'(': true, ')': true, '\\': true, '\r': true}

// literalChar reads the character of a literal string's body that starts at
// data[i], i < len(data): next is the index after it, it contributes the byte
// b when emits, and depth is +1 for an unescaped '(' and -1 for an unescaped
// ')'. It is the one definition of literal-string syntax: scanLiteral decodes
// with it, and so does the index of the strings a Lexer has read
// (litregion.go), so that the two can never disagree.
//
// The ')' that closes the string is a character like any other here: whether
// it closes the string depends on the depth, which is the caller's.
func literalChar(data []byte, i int) (next int, b byte, emits bool, depth int) {
	n := len(data)
	c := data[i]
	i++
	switch c {
	case '(':
		return i, '(', true, 1
	case ')':
		return i, ')', true, -1
	case '\r':
		if i < n && data[i] == '\n' {
			i++
		}
		return i, '\n', true, 0
	case '\\':
		if i >= n {
			return n, 0, false, 0
		}
		e := data[i]
		i++
		switch e {
		case 'n':
			return i, '\n', true, 0
		case 'r':
			return i, '\r', true, 0
		case 't':
			return i, '\t', true, 0
		case 'b':
			return i, '\b', true, 0
		case 'f':
			return i, '\f', true, 0
		case '\r': // line continuation: \<CR> or \<CR><LF>
			if i < n && data[i] == '\n' {
				i++
			}
			return i, 0, false, 0
		case '\n': // line continuation: \<LF>
			return i, 0, false, 0
		}
		if e >= '0' && e <= '7' {
			v := int(e - '0')
			for k := 0; k < 2 && i < n && data[i] >= '0' && data[i] <= '7'; k++ {
				v = v<<3 | int(data[i]-'0')
				i++
			}
			return i, byte(v), true, 0
		}
		return i, e, true, 0 // \( \) \\ and any unknown escape: the byte itself
	}
	return i, c, true, 0
}

// scanLiteral is LiteralStringEnd and DecodeLiteralString: the one walk over a
// literal string, collecting its value into *out when out is non-nil, so that
// finding where a string ends and decoding it can never disagree. It gives up
// once it has read more than limit bytes past the '(' without the string
// ending, reporting within false; the Lexer reads a long string through its
// index instead (litregion.go).
func scanLiteral(data []byte, i int, out *[]byte, limit int) (end int, terminated, within bool) {
	n := len(data)
	stop := n
	if limit < n-i {
		stop = i + 1 + limit
	}
	i++ // '('
	depth := 1
	for i < n {
		if i >= stop {
			return i, false, false
		}
		// A run of bytes that each stand for themselves.
		j := i
		for j < stop && !literalSpecial[data[j]] {
			j++
		}
		if j > i {
			if out != nil {
				*out = append(*out, data[i:j]...)
			}
			i = j
			continue
		}
		next, b, emits, d := literalChar(data, i)
		depth += d
		if depth == 0 {
			return next, true, true
		}
		if emits && out != nil {
			*out = append(*out, b)
		}
		i = next
	}
	return n, false, true
}

// DecodeHexString decodes the body of a hexadecimal string — the bytes between
// '<' and '>' — ignoring white space and padding an odd final digit with 0.
// A byte that is neither a hex digit nor white space is skipped, and ok
// reports whether there was none: a lenient reader keeps the digits it can
// read, and a strict one refuses on !ok.
func DecodeHexString(body []byte) (value []byte, ok bool) {
	ok = true
	out := make([]byte, 0, len(body)/2)
	var hi byte
	half := false
	for _, c := range body {
		v, isHex := hexDigitValue(c)
		if !isHex {
			if !IsWhitespace(c) {
				ok = false
			}
			continue
		}
		if half {
			out = append(out, hi<<4|v)
		} else {
			hi = v
		}
		half = !half
	}
	if half {
		out = append(out, hi<<4)
	}
	return out, ok
}

func hexDigitValue(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// ErrNameNUL is returned by DecodeName for a #00 escape. The specification
// forbids NUL in a name (7.3.5), and it is a common smuggling vector.
var ErrNameNUL = errors.New("name contains #00 (NUL)")

// DecodeName decodes the bytes of a name after its '/', expanding #xx escapes.
// A name without '#' is returned as is, without copying. A '#' not followed by
// two hex digits is an error, as is #00; the bytes decoded so far are returned
// with it, for a lenient caller.
func DecodeName(raw []byte) ([]byte, error) {
	if bytes.IndexByte(raw, '#') < 0 {
		return raw, nil
	}
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c != '#' {
			out = append(out, c)
			continue
		}
		if i+2 >= len(raw) {
			return out, fmt.Errorf("incomplete #xx escape in name")
		}
		hi, ok1 := hexDigitValue(raw[i+1])
		lo, ok2 := hexDigitValue(raw[i+2])
		if !ok1 || !ok2 {
			return out, fmt.Errorf("invalid #xx escape in name")
		}
		if hi<<4|lo == 0 {
			return out, ErrNameNUL
		}
		out = append(out, hi<<4|lo)
		i += 2
	}
	return out, nil
}
