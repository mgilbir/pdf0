package syntax

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"unsafe"

	"github.com/mgilbir/pdf0/object"
)

// plainFindEndstream is the search findEndstream answers through its memo,
// written as it was before the memo: from start to the end of the data, every
// time. It is the oracle the memo must agree with.
func plainFindEndstream(data []byte, start int64) int64 {
	marker := []byte(endstreamKeyword)
	for from := start; from >= 0 && from < int64(len(data)); {
		idx := bytes.Index(data[from:], marker)
		if idx < 0 {
			return -1
		}
		at := from + int64(idx)
		if isEndstreamAt(data, at) {
			return at
		}
		from = at + 1
	}
	return -1
}

// randomStreamSoup is bytes that hold the keyword, the keyword in every form
// isEndstreamAt refuses or accepts, and pieces of it, at random places.
func randomStreamSoup(r *rand.Rand, n int) []byte {
	pieces := []string{
		"endstream", "endstream\n", "endstreamendobj", "endstreamX", "xendstream ",
		"endstrea", "ndstream ", "endstream)", "\nendstream", "abc ", "\r\n", "stream",
	}
	var b []byte
	for len(b) < n {
		if r.IntN(3) == 0 {
			b = append(b, pieces[r.IntN(len(pieces))]...)
		} else {
			b = append(b, byte(r.IntN(256)))
		}
	}
	return b
}

// TestFindEndstreamMatchesPlainSearch: the memo answers every question as the
// plain search does, asked in any order and any number of times, and searches
// no byte twice doing it.
func TestFindEndstreamMatchesPlainSearch(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for trial := range 300 {
		data := randomStreamSoup(r, 1+r.IntN(400))
		n := int64(len(data))
		starts := make([]int64, 0, 3*n)
		for y := range n {
			starts = append(starts, y)
		}
		switch trial % 3 {
		case 0: // ascending, the order Read asks in
		case 1:
			r.Shuffle(len(starts), func(i, j int) { starts[i], starts[j] = starts[j], starts[i] })
		case 2:
			slices.Reverse(starts)
		}
		starts = append(starts, starts...) // every question asked twice
		l := NewLexer(data)
		for _, y := range starts {
			if got, want := l.findEndstream(y), plainFindEndstream(data, y); got != want {
				t.Fatalf("trial %d (%q): findEndstream(%d) = %d, the plain search %d", trial, data, y, got, want)
			}
		}
		if s := l.searched; s > n {
			t.Fatalf("trial %d: the searches covered %d bytes of a %d-byte buffer; each byte must be searched at most once", trial, s, n)
		}
	}
}

// streamsWithoutEnd is n stream objects whose /Length is wrong and that have
// no endstream of their own; with far set, one endstream follows them all, so
// that every one of them reads up to it.
func streamsWithoutEnd(n int, far bool) (data []byte, offsets []int64) {
	var b bytes.Buffer
	for k := range n {
		offsets = append(offsets, int64(b.Len()))
		fmt.Fprintf(&b, "%d 0 obj << /Length 9 >> stream\nabc\nendobj\n", k+1)
	}
	if far {
		b.WriteString("endstream\nendobj\n")
	}
	return b.Bytes(), offsets
}

// TestStreamSearchIsLinearAcrossObjects: a loop that parses many objects of one
// buffer with one lexer, as Read does, searches each byte for endstream at most
// once. Searching afresh per stream covered the rest of the file for every one
// of them, which was quadratic.
func TestStreamSearchIsLinearAcrossObjects(t *testing.T) {
	for _, far := range []bool{false, true} {
		t.Run(fmt.Sprintf("far=%v", far), func(t *testing.T) {
			data, offsets := streamsWithoutEnd(2000, far)
			l := NewLexer(data)
			copier := &StreamCopier{}
			parsed := 0
			for _, off := range offsets {
				l.SetPosition(off)
				p := NewParserFromLexer(l)
				p.Streams = copier
				iobj, err := p.ParseIndirectObject()
				if far != (err == nil) {
					t.Fatalf("object at %d: err = %v, want an error only when there is no endstream", off, err)
				}
				if err == nil {
					parsed++
					if st, ok := iobj.Value.(*object.Stream); !ok || !bytes.HasPrefix(st.Data, []byte("abc\nendobj")) {
						t.Fatalf("object at %d: value %v, want a stream reading to the shared endstream", off, iobj.Value)
					}
				}
			}
			copier.Copy()
			if s := l.searched; s > int64(len(data)) {
				t.Fatalf("the endstream searches covered %d bytes of a %d-byte buffer", s, len(data))
			}
			if far && parsed != len(offsets) {
				t.Fatalf("parsed %d of %d streams", parsed, len(offsets))
			}
		})
	}
}

// TestStreamCopier: Copy gives each stream exactly the bytes a plain parse
// copies, none of them in the source; streams whose data overlaps share one
// array, and streams whose data does not — touching ones included — share
// nothing. A stream whose Data was replaced before Copy is left alone.
func TestStreamCopier(t *testing.T) {
	src := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	c := &StreamCopier{}
	mk := func(lo, hi int64) *object.Stream {
		s := object.NewStream(nil, src[lo:hi:hi])
		c.add(src, s, lo, hi)
		return s
	}
	a := mk(0, 10) // overlaps b
	b := mk(5, 15) // overlaps a; c starts where b ends
	cc := mk(15, 20)
	d := mk(17, 19) // inside cc
	e := mk(25, 25) // empty
	f := mk(30, 36)
	f.Data = []byte("decrypted") // replaced before Copy: not the copier's any more
	c.Copy()

	for _, tc := range []struct {
		s      *object.Stream
		lo, hi int
	}{{a, 0, 10}, {b, 5, 15}, {cc, 15, 20}, {d, 17, 19}, {e, 25, 25}} {
		if !bytes.Equal(tc.s.Data, src[tc.lo:tc.hi]) {
			t.Fatalf("stream [%d,%d) = %q, want %q", tc.lo, tc.hi, tc.s.Data, src[tc.lo:tc.hi])
		}
		if tc.s.Data == nil {
			t.Fatalf("stream [%d,%d): nil Data, want an empty slice as a plain parse gives", tc.lo, tc.hi)
		}
		if cap(tc.s.Data) != len(tc.s.Data) {
			t.Fatalf("stream [%d,%d): cap %d > len %d: an append would write into a neighbour", tc.lo, tc.hi, cap(tc.s.Data), len(tc.s.Data))
		}
	}
	if string(f.Data) != "decrypted" {
		t.Fatalf("a replaced Data was overwritten: %q", f.Data)
	}
	// Nothing points into the source any more.
	before := slices.Clone(src)
	for i := range src {
		src[i] = '#'
	}
	for _, s := range []*object.Stream{a, b, cc, d} {
		if bytes.ContainsRune(s.Data, '#') {
			t.Fatalf("a stream still reads the source: %q", s.Data)
		}
	}
	copy(src, before)
	// Overlapping data shares an array; separate data does not.
	if &a.Data[5] != &b.Data[0] {
		t.Fatal("a and b overlap in the source but got separate copies")
	}
	if &cc.Data[2] != &d.Data[0] {
		t.Fatal("d lies inside cc in the source but got its own copy")
	}
	// b and cc only touch. Had they been given one copy, cc would start at the
	// byte after b's last; separate allocations never put it there, since b's
	// copy ends at an odd offset from its (aligned) start and cc's begins aligned.
	if uintptr(unsafe.Pointer(&b.Data[len(b.Data)-1]))+1 == uintptr(unsafe.Pointer(&cc.Data[0])) {
		t.Fatal("b and cc only touch in the source, but got one copy")
	}
}
