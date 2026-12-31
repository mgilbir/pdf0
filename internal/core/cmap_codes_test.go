package core

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/mgilbir/pdf0/object"
)

// fontView is a View holding one Type 0 font dictionary with the given
// /Encoding, and the object for a stream encoding at number 2.
func fontView(enc object.Object, cmapStream *object.Stream) (View, *object.Dictionary) {
	f := &object.Dictionary{}
	f.Set("Subtype", object.Name("Type0"))
	f.Set("Encoding", enc)
	tr := object.Dictionary{}
	v := View{
		Objects: map[int]*object.IndirectObject{1: {Number: 1, Value: f}},
		Trailer: &tr,
		Limits:  DefaultLimits(),
	}
	if cmapStream != nil {
		v.Objects[2] = &object.IndirectObject{Number: 2, Value: cmapStream}
	}
	return v, f
}

func codeLengths(codes []Code) []int {
	var out []int
	for _, c := range codes {
		out = append(out, c.Bytes)
	}
	return out
}

// Every predefined CMap cuts codes by its own codespace, which is what a
// two-byte cut got wrong for all but Identity and the Uni*-UCS2 family.
func TestFontCodesCutByThePredefinedCodespace(t *testing.T) {
	for _, c := range []struct {
		enc  string
		s    []byte
		want []int
	}{
		// Shift-JIS: ASCII and half-width katakana are one byte, kanji two.
		{"90ms-RKSJ-H", []byte{'A', 0x88, 0x9F, 0xB1, 'B'}, []int{1, 2, 1, 1}},
		// EUC-JP: one-byte ASCII, two-byte JIS X 0208, and the 8E prefix.
		{"EUC-H", []byte{'A', 0xB0, 0xA1, 0x8E, 0xB1}, []int{1, 2, 2}},
		// GB 18030: the two- and four-byte ranges share a first byte.
		{"GBK2K-H", []byte{0x81, 0x40, 0x81, 0x30, 0x81, 0x30, 'A'}, []int{2, 4, 1}},
		// UTF-16: a surrogate pair is one four-byte code.
		{"UniJIS-UTF16-H", []byte{0x00, 'A', 0xD8, 0x3D, 0xDE, 0x00}, []int{2, 4}},
		{"Identity-H", []byte{0x00, 0x41, 0x00, 0x42}, []int{2, 2}},
	} {
		v, f := fontView(object.Name(c.enc), nil)
		fc, ok := LoadFontCodes(v, f)
		if !ok {
			t.Errorf("%s: no code cutter", c.enc)
			continue
		}
		if got := codeLengths(fc.Codes(c.s)); fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: cut % X into %v, want %v", c.enc, c.s, got, c.want)
		}
	}
}

// The Uni* CMaps' codes are Unicode; the others' are not, and say nothing.
func TestFontCodesUnicode(t *testing.T) {
	v, f := fontView(object.Name("UniJIS-UTF16-H"), nil)
	fc, _ := LoadFontCodes(v, f)
	var got []rune
	for _, c := range fc.Codes([]byte{0x00, 'A', 0xD8, 0x3D, 0xDE, 0x00}) {
		rs, ok := fc.Unicode(c)
		if !ok {
			t.Fatalf("code %X has no Unicode", c.Value)
		}
		got = append(got, rs...)
	}
	if string(got) != "A😀" {
		t.Errorf("got %q, want %q", string(got), "A😀")
	}
	v, f = fontView(object.Name("90ms-RKSJ-H"), nil)
	fc, _ = LoadFontCodes(v, f)
	if _, ok := fc.Unicode(fc.Codes([]byte{'A'})[0]); ok {
		t.Error("a Shift-JIS code was read as Unicode")
	}
}

// An embedded CMap that defers to a predefined one cuts codes by its own
// codespace plus that of the predefined CMap. LoadCMap reads it (the base is
// opaque, its codespace carried), and cutting codes records no skip: the
// cutter is not a check.
func TestFontCodesFromAnEmbeddedCMapOverAPredefinedOne(t *testing.T) {
	src := "/CIDInit /ProcSet findresource begin 12 dict begin begincmap\n" +
		"/90ms-RKSJ-H usecmap\n" +
		"1 begincodespacerange <F040> <F9FC> endcodespacerange\n" +
		"1 begincidrange <F040> <F9FC> 8000 endcidrange\nendcmap\n"
	st := object.NewStream(&object.Dictionary{}, []byte(src))
	v, f := fontView(object.IndirectRef{Number: 2}, st)
	v.Run = NewRun(&Recorder{})
	fc, ok := LoadFontCodes(v, f)
	if !ok {
		t.Fatal("no code cutter")
	}
	if got := codeLengths(fc.Codes([]byte{'A', 0xF0, 0x40, 0x88, 0x9F})); fmt.Sprint(got) != "[1 2 2]" {
		t.Errorf("cut into %v, want [1 2 2]", got)
	}
	if tr := v.Run.Trips.Snapshot(); len(tr) != 0 {
		t.Errorf("cutting codes recorded %v", tr)
	}
}

// The cutter LoadFontCodes returns records no skip, and the CMap LoadCMap
// returns does, the first time a check meets a code left to a CMap not
// carried. Both are the run's one parse of the font's CMap. The cutter used to
// be that CMap with its report taken out, so a check that asked LoadCMap after
// text had been cut, in the same run, skipped the code and said nothing.
func TestFontCodesLeaveLoadCMapsReport(t *testing.T) {
	src := "/CIDInit /ProcSet findresource begin 12 dict begin begincmap\n" +
		"/90ms-RKSJ-H usecmap\n" +
		"1 begincodespacerange <F040> <F9FC> endcodespacerange\n" +
		"1 begincidrange <F040> <F9FC> 8000 endcidrange\nendcmap\n"
	st := object.NewStream(&object.Dictionary{}, []byte(src))
	v, f := fontView(object.IndirectRef{Number: 2}, st)
	v.Run = NewRun(&Recorder{})
	left := []byte{0x88, 0x9F} // in 90ms-RKSJ-H's codespace, mapped only there
	fc, ok := LoadFontCodes(v, f)
	if !ok {
		t.Fatal("no code cutter")
	}
	fc.Codes(left)
	if tr := v.Run.Trips.Snapshot(); len(tr) != 0 {
		t.Fatalf("cutting codes recorded %v", tr)
	}
	c, r := LoadCMap(v, f)
	if r != ReasonOK {
		t.Fatalf("LoadCMap = %v, want the CMap", r)
	}
	if codes := c.Decode(left); len(codes) != 1 || !codes[0].Unknown {
		t.Fatalf("Decode = %+v, want one code left to the predefined CMap", codes)
	}
	if tr := v.Run.Trips.Snapshot(); len(tr) == 0 {
		t.Error("a check met a code left to a CMap not carried, and the skip was not recorded")
	}
}

// An embedded CMap LoadCMap refuses (here, a range past the expansion bound)
// still cuts codes: its own codespace, plus that of the predefined CMap it
// defers to.
func TestFontCodesFromARefusedEmbeddedCMap(t *testing.T) {
	src := "/CIDInit /ProcSet findresource begin 12 dict begin begincmap\n" +
		"/90ms-RKSJ-H usecmap\n" +
		"1 begincodespacerange <F040> <F9FC> endcodespacerange\n" +
		"1 begincidrange <00000000> <FFFFFFFF> 1 endcidrange\nendcmap\n"
	st := object.NewStream(&object.Dictionary{}, []byte(src))
	v, f := fontView(object.IndirectRef{Number: 2}, st)
	if _, r := LoadCMap(v, f); r != ReasonLimit {
		t.Fatalf("the fixture must be a CMap LoadCMap refuses (limit), got %v", r)
	}
	fc, ok := LoadFontCodes(v, f)
	if !ok {
		t.Fatal("no code cutter")
	}
	if got := codeLengths(fc.Codes([]byte{'A', 0xF0, 0x40, 0x88, 0x9F})); fmt.Sprint(got) != "[1 2 2]" {
		t.Errorf("cut into %v, want [1 2 2]", got)
	}
}

// Every name the module treats as predefined has a codespace here.
func TestEveryPredefinedCMapHasACodespace(t *testing.T) {
	for name := range PredefinedCMaps {
		if len(predefinedCodespaces[name]) == 0 {
			t.Errorf("%s has no codespace", name)
		}
	}
	if len(predefinedCodespaces) != len(PredefinedCMaps) {
		t.Errorf("%d codespaces for %d predefined CMaps", len(predefinedCodespaces), len(PredefinedCMaps))
	}
}

// TestPredefinedCodespacesMatchAdobe checks the table against Adobe's CMap
// files where they are installed (poppler-data puts them in
// /usr/share/poppler/cMap). It is an oracle, not a fixture: the table is
// committed, and this is how it was checked.
func TestPredefinedCodespacesMatchAdobe(t *testing.T) {
	const root = "/usr/share/poppler/cMap"
	if _, err := os.Stat(root); err != nil {
		t.Skipf("Adobe CMaps not installed at %s", root)
	}
	files := map[string]string{}
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files[d.Name()] = p
		}
		return nil
	})
	block := regexp.MustCompile(`(?s)begincodespacerange(.*?)endcodespacerange`)
	hexTok := regexp.MustCompile(`<([0-9A-Fa-f]+)>`)
	usecmap := regexp.MustCompile(`/(\S+)\s+usecmap`)
	var read func(name string, depth int) []codespaceRange
	read = func(name string, depth int) []codespaceRange {
		data, err := os.ReadFile(files[name])
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var out []codespaceRange
		for _, b := range block.FindAllStringSubmatch(string(data), -1) {
			toks := hexTok.FindAllStringSubmatch(b[1], -1)
			for i := 0; i+1 < len(toks); i += 2 {
				// Read here with strconv rather than with the CMap reader, so
				// the oracle does not share the code it checks.
				lo, _ := strconv.ParseUint(toks[i][1], 16, 32)
				hi, _ := strconv.ParseUint(toks[i+1][1], 16, 32)
				out = append(out, codespaceRange{bytes: len(toks[i][1]) / 2, lo: uint32(lo), hi: uint32(hi)})
			}
		}
		if len(out) == 0 && depth < 4 {
			if m := usecmap.FindStringSubmatch(string(data)); m != nil {
				return read(m[1], depth+1)
			}
		}
		return out
	}
	for name, want := range predefinedCodespaces {
		if _, ok := files[name]; !ok {
			t.Errorf("%s: not among the installed CMaps", name)
			continue
		}
		if got := read(name, 0); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: Adobe's codespace is %v, the table has %v", name, got, want)
		}
	}
}

// codespaceCMap is a CMap program of n codespace ranges: n-1 four-byte ranges
// of one code each, <01000000>, <01000002>, …, then <0000>-<00FF>. With
// refused, it also maps a range past maxCMapRangeSpan, which LoadCMap refuses
// whatever its codespace.
func codespaceCMap(n int, refused bool) string {
	var b strings.Builder
	b.WriteString("/CIDInit /ProcSet findresource begin 12 dict begin begincmap\n")
	for k := 0; k < n-1; k++ {
		if k%100 == 0 {
			b.WriteString(fmt.Sprintf("%d begincodespacerange\n", min(100, n-1-k)))
		}
		fmt.Fprintf(&b, "<%08X> <%08X>\n", 0x01000000+2*k, 0x01000000+2*k)
		if k%100 == 99 || k == n-2 {
			b.WriteString("endcodespacerange\n")
		}
	}
	b.WriteString("1 begincodespacerange <0000> <00FF> endcodespacerange\n")
	b.WriteString("1 begincidrange <0000> <00FF> 0 endcidrange\n")
	if refused {
		b.WriteString("1 begincidrange <00000000> <FFFFFFFF> 1 endcidrange\n")
	}
	b.WriteString("endcmap\n")
	return b.String()
}

// A CMap's codespace ranges are consulted for every code a string is cut
// into, so both readers of them hold a CMap to maxCodespaceRanges: LoadCMap,
// and LoadFontCodes when LoadCMap has refused the CMap for its mappings.
// Neither held the other's bound, and a CMap of 65,536 ranges cut each code
// through all of them.
func TestFontCodesBoundTheCodespace(t *testing.T) {
	for _, refused := range []bool{false, true} {
		for _, n := range []int{maxCodespaceRanges, maxCodespaceRanges + 1} {
			name := fmt.Sprintf("%d ranges, mappings refused %v", n, refused)
			st := object.NewStream(&object.Dictionary{}, []byte(codespaceCMap(n, refused)))
			v, f := fontView(object.IndirectRef{Number: 2}, st)
			_, r := LoadCMap(v, f)
			if wantOK := n <= maxCodespaceRanges && !refused; (r == ReasonOK) != wantOK || (!wantOK && r != ReasonLimit) {
				t.Errorf("%s: LoadCMap = %v, want OK %v (else ReasonLimit)", name, r, wantOK)
			}
			v, f = fontView(object.IndirectRef{Number: 2}, st)
			fc, ok := LoadFontCodes(v, f)
			if ok != (n <= maxCodespaceRanges) {
				t.Errorf("%s: LoadFontCodes ok = %v", name, ok)
				continue
			}
			if !ok {
				continue
			}
			s := []byte{0x00, 0x24, 0x01, 0x00, 0x00, 0x02, 0x01, 0x00, 0x00, 0x01}
			if got := codeLengths(fc.Codes(s)); fmt.Sprint(got) != "[2 4 4]" {
				t.Errorf("%s: cut % X into %v, want [2 4 4]", name, s, got)
			}
		}
	}
}

// Every cutter LoadFontCodes returns charges the run's work meter for what it
// cuts, as LoadCMap's CMap does: the fallback for a refused CMap was charged
// nowhere, and its 65,536 ranges took 40 seconds under a budget that would
// have stopped them.
func TestFontCodesChargeTheRun(t *testing.T) {
	for _, c := range []struct {
		name string
		enc  object.Object
		st   *object.Stream
	}{
		{"Identity-H", object.Name("Identity-H"), nil},
		{"predefined", object.Name("90ms-RKSJ-H"), nil},
		{"embedded", object.IndirectRef{Number: 2}, object.NewStream(&object.Dictionary{}, []byte(codespaceCMap(8, false)))},
		{"embedded, refused", object.IndirectRef{Number: 2}, object.NewStream(&object.Dictionary{}, []byte(codespaceCMap(8, true)))},
	} {
		v, f := fontView(c.enc, c.st)
		var cancel Canceler
		v.Run, cancel = NewMeteredRun(&Recorder{}, 1<<40, Canceler{})
		v.Cancel = cancel
		fc, ok := LoadFontCodes(v, f)
		if !ok {
			t.Fatalf("%s: no code cutter", c.name)
		}
		s := bytes.Repeat([]byte{0x00, 0x24}, 1<<16)
		before := v.Run.Meter.Used()
		fc.Codes(s)
		// At least the bytes cut, at the scanning rate.
		if got := v.Run.Meter.Used() - before; got < int64(len(s)/scanBytesPerUnit) {
			t.Errorf("%s: cutting %d bytes charged %d units", c.name, len(s), got)
		}
	}
}
