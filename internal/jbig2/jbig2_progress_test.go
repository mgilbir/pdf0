package jbig2

import (
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/mgilbir/pdf0/internal/hostile"
)

// mqEncoder is the MQ encoder of T.88 Annex E.2 (software conventions), the
// inverse of mqDecoder, so a test can put exactly the decisions it wants on
// the wire. buf[0] is the byte before the start that INITENC points at; it is
// never output.
type mqEncoder struct {
	a, c uint32
	ct   int
	buf  []byte
}

func newMQEncoder() *mqEncoder {
	return &mqEncoder{a: 0x8000, ct: 12, buf: []byte{0}}
}

func (e *mqEncoder) encode(cx []mqState, pos, bit int) {
	idx := cx[pos] >> 1
	mps := int(cx[pos] & 1)
	q := mqQeTable[idx]
	e.a -= q.qe
	if bit == mps {
		if e.a&0x8000 != 0 {
			e.c += q.qe
			return
		}
		if e.a < q.qe {
			e.a = q.qe
		} else {
			e.c += q.qe
		}
		idx = q.nmps
	} else {
		if e.a < q.qe {
			e.c += q.qe
		} else {
			e.a = q.qe
		}
		if q.sw == 1 {
			mps ^= 1
		}
		idx = q.nlps
	}
	for {
		e.a <<= 1
		e.c <<= 1
		e.ct--
		if e.ct == 0 {
			e.byteOut()
		}
		if e.a&0x8000 != 0 {
			break
		}
	}
	cx[pos] = idx<<1 | mqState(mps)
}

func (e *mqEncoder) byteOut() {
	b := &e.buf[len(e.buf)-1]
	if *b == 0xFF {
		e.buf = append(e.buf, byte(e.c>>20))
		e.c &= 0xFFFFF
		e.ct = 7
		return
	}
	if e.c < 0x8000000 {
		e.buf = append(e.buf, byte(e.c>>19))
		e.c &= 0x7FFFF
		e.ct = 8
		return
	}
	*b++
	if *b == 0xFF {
		e.c &= 0x7FFFFFF
		e.buf = append(e.buf, byte(e.c>>20))
		e.c &= 0xFFFFF
		e.ct = 7
		return
	}
	e.buf = append(e.buf, byte(e.c>>19))
	e.c &= 0x7FFFF
	e.ct = 8
}

// flush ends the code stream (E.2.9) with the 0xFF 0xAC marker and returns it.
func (e *mqEncoder) flush() []byte {
	temp := e.c + e.a
	e.c |= 0xFFFF
	if e.c >= temp {
		e.c -= 0x8000
	}
	e.c <<= uint(e.ct)
	e.byteOut()
	e.c <<= uint(e.ct)
	e.byteOut()
	if e.buf[len(e.buf)-1] != 0xFF {
		e.buf = append(e.buf, 0xFF)
	}
	e.buf = append(e.buf, 0xAC)
	return e.buf[1:]
}

// encodeInt codes v (or OOB) as decodeInt reads it (Annex A.2).
func (e *mqEncoder) encodeInt(cx []mqState, v int, oob bool) {
	prev := 1
	put := func(n int, x uint64) {
		for i := n - 1; i >= 0; i-- {
			bit := int(x>>uint(i)) & 1
			e.encode(cx, prev, bit)
			if prev < 256 {
				prev = prev<<1 | bit
			} else {
				prev = (prev<<1|bit)&511 | 256
			}
		}
	}
	if oob {
		put(1, 1)
		put(1, 0)
		put(2, 0)
		return
	}
	mag := v
	if v < 0 {
		mag = -v
		put(1, 1)
	} else {
		put(1, 0)
	}
	switch {
	case mag < 4:
		put(1, 0)
		put(2, uint64(mag))
	case mag < 20:
		put(2, 0b10)
		put(4, uint64(mag-4))
	case mag < 84:
		put(3, 0b110)
		put(6, uint64(mag-20))
	case mag < 340:
		put(4, 0b1110)
		put(8, uint64(mag-84))
	case mag < 4436:
		put(5, 0b11110)
		put(12, uint64(mag-340))
	default:
		put(5, 0b11111)
		put(32, uint64(mag-4436))
	}
}

// encodeIAID codes a symbol ID of codeLen bits as decodeIAID reads it (A.3).
func (e *mqEncoder) encodeIAID(cx []mqState, codeLen, id int) {
	prev := 1
	for i := codeLen - 1; i >= 0; i-- {
		bit := id >> uint(i) & 1
		e.encode(cx, prev, bit)
		prev = prev<<1 | bit
	}
}

// The encoder is a test oracle only if the real decoder reads back what it
// wrote: decisions over several adaptive contexts, integers in every prefix
// range (and OOB), and symbol IDs.
func TestMQEncoderRoundTrips(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	type op struct {
		kind, v int
		oob     bool
	}
	ops := make([]op, 20000)
	for i := range ops {
		switch k := rng.IntN(3); k {
		case 0:
			ops[i] = op{kind: 0, v: rng.IntN(8)<<1 | int(rng.IntN(10)/9)} // context<<1 | skewed bit
		case 1:
			ranges := []int{4, 20, 84, 340, 4436, 1 << 31}
			v := rng.IntN(ranges[rng.IntN(len(ranges))])
			if rng.IntN(2) == 0 {
				v = -v
			}
			ops[i] = op{kind: 1, v: v, oob: rng.IntN(20) == 0}
		default:
			ops[i] = op{kind: 2, v: rng.IntN(1 << 5)}
		}
	}
	ecx, eint, eid := make([]mqState, 8), newIAx(), make([]mqState, 1<<6)
	e := newMQEncoder()
	for _, o := range ops {
		switch o.kind {
		case 0:
			e.encode(ecx, o.v>>1, o.v&1)
		case 1:
			e.encodeInt(eint, o.v, o.oob)
		default:
			e.encodeIAID(eid, 5, o.v)
		}
	}
	data := e.flush()
	dcx, dint, did := make([]mqState, 8), newIAx(), make([]mqState, 1<<6)
	d := newMQDecoder(data, 0, len(data))
	for i, o := range ops {
		switch o.kind {
		case 0:
			if got := d.decode(dcx, o.v>>1); got != o.v&1 {
				t.Fatalf("op %d: decision %d, want %d", i, got, o.v&1)
			}
		case 1:
			v, ok := decodeInt(d, dint)
			if o.oob {
				if ok {
					t.Fatalf("op %d: decoded %d, want OOB", i, v)
				}
			} else if !ok || v != o.v {
				if !(o.v == 0 && ok && v == 0) {
					t.Fatalf("op %d: decoded (%d, %v), want %d", i, v, ok, o.v)
				}
			}
		default:
			if got := decodeIAID(d, did, 5); got != o.v {
				t.Fatalf("op %d: ID %d, want %d", i, got, o.v)
			}
		}
	}
}

// bitWriter writes MSB-first, the order huffReader reads.
type bitWriter struct {
	b []byte
	n int
}

func (w *bitWriter) put(n int, v uint64) {
	for i := n - 1; i >= 0; i-- {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		w.b[len(w.b)-1] |= byte(v>>uint(i)&1) << uint(7-w.n%8)
		w.n++
	}
}

func (w *bitWriter) align() { w.n = (w.n + 7) / 8 * 8 }

// huff codes v with table t, through the table's own canonical codes.
func (w *bitWriter) huff(t *huffTable, v int) {
	for _, l := range t.lines {
		if l.prefLen == 0 {
			continue
		}
		switch {
		case l.kind == huffNormal && v >= l.rangeLow && v-l.rangeLow < 1<<uint(l.rangeLen):
			w.put(l.prefLen, uint64(l.code))
			w.put(l.rangeLen, uint64(v-l.rangeLow))
			return
		case l.kind == huffUpper && v >= l.rangeLow:
			w.put(l.prefLen, uint64(l.code))
			w.put(32, uint64(v-l.rangeLow))
			return
		case l.kind == huffLower && v <= l.rangeLow:
			w.put(l.prefLen, uint64(l.code))
			w.put(32, uint64(l.rangeLow-v))
			return
		}
	}
	panic("value not codable by table")
}

func (w *bitWriter) oob(t *huffTable) {
	for _, l := range t.lines {
		if l.kind == huffOOB && l.prefLen > 0 {
			w.put(l.prefLen, uint64(l.code))
			return
		}
	}
	panic("table has no OOB")
}

func TestBitWriterRoundTrips(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for n := 1; n <= 15; n++ {
		tab := stdHuffTable(n)
		var vals []int
		var w bitWriter
		for range 2000 {
			v := rng.IntN(1<<12) - 1<<11
			func() {
				defer func() {
					if recover() != nil {
						v = 1 << 40 // not codable by this table: skip
					}
				}()
				w.huff(tab, v)
			}()
			if v != 1<<40 {
				vals = append(vals, v)
			}
		}
		h := &huffReader{data: w.b}
		for i, want := range vals {
			if got, ok := tab.decode(h); !ok || got != want {
				t.Fatalf("B.%d value %d: decoded (%d, %v), want %d", n, i, got, ok, want)
			}
		}
	}
}

// tableSegment is a custom Huffman table (type 53, T.88 B.2) whose lines run
// from low, one per (prefLen, rangeLen) pair, with 4-bit fields.
func tableSegment(number uint32, oob bool, low int, lines [][2]int, lowPref, highPref, oobPref int) []byte {
	high := low
	for _, l := range lines {
		high += 1 << uint(l[1])
	}
	flags := byte(3<<1 | 3<<4)
	if oob {
		flags |= 1
	}
	d := []byte{flags}
	d = binary.BigEndian.AppendUint32(d, uint32(int32(low)))
	d = binary.BigEndian.AppendUint32(d, uint32(int32(high)))
	var w bitWriter
	for _, l := range lines {
		w.put(4, uint64(l[0]))
		w.put(4, uint64(l[1]))
	}
	w.put(4, uint64(lowPref))
	w.put(4, uint64(highPref))
	if oob {
		w.put(4, uint64(oobPref))
	}
	return segment(number, 53, nil, append(d, w.b...))
}

// oneSymbol is a Huffman symbol dictionary exporting one black 1×1 symbol, its
// collective bitmap stored uncompressed: the input every test below refers to.
func oneSymbol(number uint32) []byte {
	d := binary.BigEndian.AppendUint16(nil, 1) // SDHUFF; DH B.4, DW B.2, BMSIZE B.1
	d = binary.BigEndian.AppendUint32(d, 1)    // exported
	d = binary.BigEndian.AppendUint32(d, 1)    // new
	var w bitWriter
	w.huff(stdHuffTable(4), 1)
	w.huff(stdHuffTable(2), 1)
	w.oob(stdHuffTable(2))
	w.huff(stdHuffTable(1), 0) // BMSIZE 0: uncompressed
	w.align()
	w.put(1, 1)
	w.align()
	w.huff(stdHuffTable(1), 0) // export runs: skip none, export one
	w.huff(stdHuffTable(1), 1)
	return segment(number, 0, nil, append(d, w.b...))
}

// textRegionHeader is a 1×1 region at the origin and its flags.
func textRegionHeader(flags uint16) []byte {
	var d []byte
	for _, v := range []uint32{1, 1, 0, 0} {
		d = binary.BigEndian.AppendUint32(d, v)
	}
	d = append(d, 0)
	return binary.BigEndian.AppendUint16(d, flags)
}

// Budgets the cases decode under. A tight one is 2^14 units of stream work,
// the default 2^28.
const tightBudget = 1 << 12

func decodeAt(t *testing.T, data []byte, budget int64) error {
	t.Helper()
	_, err := Decode(nil, data, 1, 1, budget)
	return err
}

// placeAtOrigin is an arithmetic text region placing the one symbol that
// dictionary ref exports at the origin of the 1×1 page.
func placeAtOrigin(number uint32, ref byte) []byte {
	e := newMQEncoder()
	iadt, iafs, iads := newIAx(), newIAx(), newIAx()
	e.encodeInt(iadt, 0, false)
	e.encodeInt(iadt, 0, false)
	e.encodeInt(iafs, 0, false)
	e.encodeIAID(make([]mqState, 1<<1), 0, 0)
	e.encodeInt(iads, 0, false)
	d := textRegionHeader(1 << 4) // arithmetic, top-left corner
	d = binary.BigEndian.AppendUint32(d, 1)
	return segment(number, 6, []byte{ref}, append(d, e.flush()...))
}

// TestLoopsDrivenByTheDataAreCharged: a symbol dictionary or text region
// loops for as long as its coded data says — height classes until there are
// enough symbols, export runs until enough are exported, instances until the
// declared count — and an iteration can make no progress: an empty height
// class, a zero-length export run, an instance placed outside the region. Each
// iteration's integer decoding is charged to the stream's work budget, so none
// runs past it.
//
// The arithmetic cases put every decision on the wire: at the default budget
// the stream decodes (to success, or to a planted error after the loop that
// shows the loop finished), and at a tight one it is refused while still in
// the loop. The Huffman cases rely on the zeros the reader yields past the end
// of its data, which are free, and before the charge never ended.
func TestLoopsDrivenByTheDataAreCharged(t *testing.T) {
	limits := hostile.Limits{MaxRSS: 512 << 20, Timeout: 20 * time.Second}
	const offRegion = 1 << 20 // an S coordinate far right of a 1×1 region

	mqDict := func(flags uint16, at []byte, numEx, numNew uint32, coded []byte) []byte {
		d := binary.BigEndian.AppendUint16(nil, flags)
		d = append(d, at...)
		d = binary.BigEndian.AppendUint32(d, numEx)
		d = binary.BigEndian.AppendUint32(d, numNew)
		return segment(1, 0, []byte{0}, append(d, coded...))
	}
	const template1 = 1 << 10 // one AT pixel

	arith := []struct {
		name string
		data func() []byte
		want error // at the default budget
	}{
		{"export runs", func() []byte {
			e := newMQEncoder()
			iaex := newIAx()
			for range 20001 { // an odd count leaves the next run exporting
				e.encodeInt(iaex, 0, false)
			}
			e.encodeInt(iaex, 1, false)
			data := append(oneSymbol(0), mqDict(template1, []byte{3, 0xFF}, 1, 0, e.flush())...)
			// Place what dictionary 1 exported: the page pixel is black only if
			// the runs exported the input symbol.
			return append(data, placeAtOrigin(2, 1)...)
		}, nil},
		{"empty height classes", func() []byte {
			e := newMQEncoder()
			iadh, iadw := newIAx(), newIAx()
			e.encodeInt(iadh, 1, false)
			e.encodeInt(iadw, 0, true)
			for range 10000 {
				e.encodeInt(iadh, 0, false)
				e.encodeInt(iadw, 0, true)
			}
			e.encodeInt(iadh, 1<<17, false) // too tall: the planted error
			return append(oneSymbol(0), mqDict(template1, []byte{3, 0xFF}, 1, 1, e.flush())...)
		}, errJBIG2Unsupported},
		{"aggregate instances", func() []byte {
			e := newMQEncoder()
			iadh, iadw, iaai := newIAx(), newIAx(), newIAx()
			iadt, iafs, iads, iari := newIAx(), newIAx(), newIAx(), newIAx()
			iaid := make([]mqState, 1<<2) // one input and one new symbol: 1-bit IDs
			const n = 10000
			e.encodeInt(iadh, 1, false)
			e.encodeInt(iadw, 1, false)
			e.encodeInt(iaai, n, false)
			e.encodeInt(iadt, 0, false)
			e.encodeInt(iadt, 0, false)
			e.encodeInt(iafs, offRegion, false)
			for i := range n {
				if i > 0 {
					e.encodeInt(iads, 0, false)
				}
				e.encodeIAID(iaid, 1, 0)
				e.encodeInt(iari, 0, false)
			}
			e.encodeInt(iads, 0, false)
			e.encodeInt(iadw, 1<<17, false) // too wide: the planted error
			const refagg, rTemplate1 = 1 << 1, 1 << 12
			return append(oneSymbol(0), mqDict(refagg|template1|rTemplate1, []byte{3, 0xFF}, 1, 1, e.flush())...)
		}, errJBIG2Unsupported},
		{"text instances", func() []byte {
			e := newMQEncoder()
			iadt, iafs, iads := newIAx(), newIAx(), newIAx()
			iaid := make([]mqState, 1<<1) // one symbol: 0-bit IDs
			const n = 10000
			e.encodeInt(iadt, 0, false)
			e.encodeInt(iadt, 0, false)
			e.encodeInt(iafs, offRegion, false)
			for i := range n {
				if i > 0 {
					e.encodeInt(iads, 0, false)
				}
				e.encodeIAID(iaid, 0, 0)
			}
			e.encodeInt(iads, 0, false)
			d := textRegionHeader(1 << 4) // arithmetic, top-left corner
			d = binary.BigEndian.AppendUint32(d, n)
			return append(oneSymbol(0), segment(1, 6, []byte{0}, append(d, e.flush()...))...)
		}, nil},
	}
	for _, c := range arith {
		t.Run("arithmetic/"+c.name, func(t *testing.T) {
			hostile.Run(t, limits, func(t *testing.T) {
				data := c.data()
				out, err := Decode(nil, data, 1, 1, testBudget)
				if !errors.Is(err, c.want) && err != c.want {
					t.Fatalf("at the default budget: %v, want %v", err, c.want)
				}
				if c.name == "export runs" && (len(out) != 1 || out[0]&0x80 != 0) {
					t.Fatalf("at the default budget the page is %x, want the exported symbol's black pixel", out)
				}
				if err := decodeAt(t, data, tightBudget); !errors.Is(err, ErrBudget) {
					t.Fatalf("at a tight budget: %v, want ErrBudget", err)
				}
			})
		})
	}

	// Custom tables: DH codes 0 as '0' and 1 as '10'; DW codes OOB as '0'. Past
	// the end of the data every height class is empty and none changes height.
	dh := tableSegment(10, false, 0, [][2]int{{1, 0}, {2, 0}}, 0, 0, 0)
	dw := tableSegment(11, true, 0, [][2]int{{2, 0}}, 0, 0, 1)
	// FS codes offRegion as '0': past the end every strip starts off the region.
	fs := tableSegment(12, false, offRegion, [][2]int{{1, 0}}, 0, 0, 0)
	huffDict := func(refs []byte, flags uint16, numNew uint32, bits []byte) []byte {
		d := binary.BigEndian.AppendUint16(nil, 1|flags)
		d = binary.BigEndian.AppendUint32(d, 1)
		d = binary.BigEndian.AppendUint32(d, numNew)
		return segment(1, 0, refs, append(d, bits...))
	}
	const customDH, customDW = 3 << 2, 3 << 4
	const refagg, rTemplate1 = 1 << 1, 1 << 12
	tall := func() []byte { // '10': one class of height 1, then the zeros
		var w bitWriter
		w.put(2, 0b10)
		return w.b
	}

	huff := []struct {
		name string
		data func() []byte
	}{
		{"export runs", func() []byte {
			// No new symbols, one to export, and B.1 codes a zero-length run
			// as five zero bits.
			return append(oneSymbol(0), huffDict([]byte{0}, 0, 0, nil)...)
		}},
		{"empty height classes", func() []byte {
			data := append(append(dh, dw...), oneSymbol(0)...)
			return append(data, huffDict([]byte{10, 11, 0}, customDH|customDW, 1, tall())...)
		}},
		{"empty refinement height classes", func() []byte {
			data := append(append(dh, dw...), oneSymbol(0)...)
			return append(data, huffDict([]byte{10, 11, 0}, refagg|rTemplate1|customDH|customDW, 1, tall())...)
		}},
		{"aggregate instances", func() []byte {
			var w bitWriter
			w.huff(stdHuffTable(4), 1)          // height 1
			w.huff(stdHuffTable(2), 1)          // width 1
			w.huff(stdHuffTable(1), 1<<30)      // instances
			w.huff(stdHuffTable(11), offRegion) // the first strip far above the region
			// Past the end: strips step down by one (B.11 '0'), first S 0, symbol 0,
			// no refinement, S offset 0 — every instance off the region.
			return append(oneSymbol(0), huffDict([]byte{0}, refagg|rTemplate1, 1, w.b)...)
		}},
		{"text instances", func() []byte {
			var w bitWriter
			for i := range 35 { // run-code lengths: only code 1, as '0'
				if i == 1 {
					w.put(4, 1)
				} else {
					w.put(4, 0)
				}
			}
			w.put(1, 0)                             // symbol 0 has a 1-bit code
			d := textRegionHeader(1 | 1<<4)         // Huffman, top-left corner
			d = binary.BigEndian.AppendUint16(d, 3) // FS custom; DS B.8, DT B.11
			d = binary.BigEndian.AppendUint32(d, 1<<24)
			return append(append(fs, oneSymbol(0)...), segment(1, 6, []byte{12, 0}, append(d, w.b...))...)
		}},
	}
	for _, c := range huff {
		t.Run("huffman/"+c.name, func(t *testing.T) {
			hostile.Run(t, limits, func(t *testing.T) {
				// The tight budget, because a text region declares at most 2^24
				// instances: past the end of the data that is 2^26 bits, which
				// the default budget covers.
				if err := decodeAt(t, c.data(), tightBudget); !errors.Is(err, ErrBudget) {
					t.Fatalf("Decode = %v, want ErrBudget", err)
				}
			})
		})
	}
}

// The charge is exact: decodeInt counts the decisions of its prefix and value
// bits, decodeIAID its code length, a Huffman reader the bits past the end of
// its data and none inside it, and each counter restarts once paid.
func TestCodedWorkIsCountedOnce(t *testing.T) {
	e := newMQEncoder()
	ints := []struct {
		v         int
		decisions int64
	}{{0, 4}, {3, 4}, {-4, 7}, {19, 7}, {20, 10}, {-83, 10}, {84, 13}, {339, 13}, {340, 18}, {4435, 18}, {4436, 38}, {1 << 30, 38}}
	cx, idcx := newIAx(), make([]mqState, 1<<8)
	for _, c := range ints {
		e.encodeInt(cx, c.v, false)
	}
	e.encodeInt(cx, 0, true)
	e.encodeIAID(idcx, 7, 100)
	data := e.flush()
	dec := newMQDecoder(data, 0, len(data))
	dcx, didcx := newIAx(), make([]mqState, 1<<8)
	for _, c := range ints {
		if v, _ := decodeInt(dec, dcx); v != c.v {
			t.Fatalf("decoded %d, want %d", v, c.v)
		}
		if got := dec.unpaid(); got != c.decisions {
			t.Errorf("decodeInt(%d) charged %d decisions, want %d", c.v, got, c.decisions)
		}
	}
	if _, ok := decodeInt(dec, dcx); ok {
		t.Fatal("want OOB")
	}
	if got := dec.unpaid(); got != 4 {
		t.Errorf("OOB charged %d decisions, want 4", got)
	}
	if id := decodeIAID(dec, didcx, 7); id != 100 {
		t.Fatalf("decoded ID %d, want 100", id)
	}
	if got := dec.unpaid(); got != 7 {
		t.Errorf("a 7-bit ID charged %d decisions, want 7", got)
	}
	if got := dec.unpaid(); got != 0 {
		t.Errorf("paid work charged again: %d", got)
	}

	h := &huffReader{data: []byte{0xA5, 0x5A}}
	h.readBits(16)
	if got := h.unpaid(); got != 0 {
		t.Errorf("bits inside the data charged %d, want 0", got)
	}
	h.readBits(5)
	if got := h.unpaid(); got != 5 {
		t.Errorf("5 bits past the end charged %d, want 5", got)
	}
	h.readBits(3)
	if got := h.unpaid(); got != 3 {
		t.Errorf("3 more bits past the end charged %d, want 3", got)
	}
	if got := h.unpaid(); got != 0 {
		t.Errorf("paid bits charged again: %d", got)
	}
}

// Huffman-coded work inside the data is paid for by the input and never
// charged: 40,001 zero-length export runs, coded in the stream, decode under
// the tight budget that refuses the same runs read past its end.
func TestHuffmanWorkInsideTheDataIsFree(t *testing.T) {
	var w bitWriter
	for range 40001 {
		w.huff(stdHuffTable(1), 0)
	}
	w.huff(stdHuffTable(1), 1)
	d := binary.BigEndian.AppendUint16(nil, 1) // SDHUFF, standard tables
	d = binary.BigEndian.AppendUint32(d, 1)
	d = binary.BigEndian.AppendUint32(d, 0)
	data := append(oneSymbol(0), segment(1, 0, []byte{0}, append(d, w.b...))...)
	data = append(data, placeAtOrigin(2, 1)...)
	out, err := Decode(nil, data, 1, 1, tightBudget)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if len(out) != 1 || out[0]&0x80 != 0 {
		t.Fatalf("page %x, want the exported symbol's black pixel", out)
	}
}
