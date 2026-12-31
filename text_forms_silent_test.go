package pdf0

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/mgilbir/pdf0/internal/hostile"
)

// pageTextOf reads data and extracts its first page's text.
func pageTextOf(t *testing.T, data []byte, opts ...Option) (string, error) {
	t.Helper()
	doc, err := Read(bytes.NewReader(data), int64(len(data)), opts...)
	if err != nil {
		t.Fatal(err)
	}
	return doc.ExtractPageText(doc.PageList()[0])
}

// silentSoup is a page and forms drawing each other at random, made of the
// pieces that decide whether a form adds text: text shown in every way, line
// moves, gaps that read as spaces, /ActualText inline and through the
// resources' /Properties, /ReversedChars, fonts selected, marks that add
// nothing, and Do of forms that exist or not. A form has its own resources
// (naming some of the forms, and a property list) or inherits its caller's,
// and some forms are in a filter pdf0 does not decode. The page, and some of
// the forms, draw what they draw twice: extraction tries a proof only for a
// form drawn again.
func silentSoup(rng *rand.Rand) []byte {
	n := 1 + rng.IntN(6)
	pieces := func() string {
		var b strings.Builder
		for range rng.IntN(6) {
			switch rng.IntN(16) {
			case 0:
				b.WriteString("BT (a) Tj ET ")
			case 1:
				b.WriteString("BT (b) ' ET ")
			case 2:
				b.WriteString("BT 1 2 (c) \" ET ")
			case 3:
				b.WriteString("BT [(d) -300 (e)] TJ ET ")
			case 4:
				b.WriteString("BT [-300] TJ ET ")
			case 5:
				b.WriteString([]string{"BT 10 0 Td ET ", "BT T* ET ", "BT 1 2 TD ET "}[rng.IntN(3)])
			case 6:
				fmt.Fprintf(&b, "/Span <</ActualText (Z)>> BDC /X%d Do EMC ", rng.IntN(n+1))
			case 7:
				b.WriteString("/Span /MC0 BDC EMC ")
			case 8:
				b.WriteString("/ReversedChars BMC BT (rs) Tj ET EMC ")
			case 9:
				b.WriteString("/P <</MCID 0>> BDC EMC ")
			case 10:
				b.WriteString("BT /F1 9 Tf ET ")
			default:
				fmt.Fprintf(&b, "q 1 0 0 1 5 5 cm /X%d Do Q 0 0 1 rg 0 0 5 5 re f ", rng.IntN(n+1))
			}
		}
		return b.String()
	}
	all := func() string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "/X%d %d 0 R", i, 5+i)
		}
		return b.String()
	}
	page := "<</XObject<<" + all() + ">>/Properties<</MC0<</ActualText(P)>>>>>>"
	twice := func(s string) string { return s + s }
	objs := rawPage(twice(pieces()), page)
	for range n {
		dict := "<</Type/XObject/Subtype/Form/BBox[0 0 1 1]"
		switch rng.IntN(4) {
		case 0: // inherits the caller's resources
		case 1:
			dict += "/Resources<</XObject<<" + all() + ">>>>"
		case 2:
			dict += "/Resources<</XObject<<" + all() + ">>/Properties<</MC0<</ActualText(Q)>>>>>>"
		default:
			var some strings.Builder
			for i := range n {
				if rng.IntN(2) == 0 {
					fmt.Fprintf(&some, "/X%d %d 0 R", i, 5+i)
				}
			}
			dict += "/Resources<</XObject<<" + some.String() + ">>>>"
		}
		if rng.IntN(10) == 0 {
			dict += "/Filter/NoSuchDecode"
		}
		content := pieces()
		if rng.IntN(2) == 0 {
			content = twice(content)
		}
		objs = append(objs, rawObj{dict: dict + ">>", stream: []byte(content)})
	}
	return buildRawPDF(objs)
}

// Skipping the forms silentForm proves silent changes nothing: on every soup,
// the text and the error are the ones extraction gives running every form.
func TestSilentFormsAreSkippedWithoutChangingTheText(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	declined, texts := 0, 0
	for trial := range 4000 {
		data := silentSoup(rng)
		skipSilentForms = false
		want, wantErr := pageTextOf(t, data)
		skipSilentForms = true
		got, gotErr := pageTextOf(t, data)
		if got != want || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
			t.Fatalf("trial %d: got (%q, %v), running every form gives (%q, %v)\n%s", trial, got, gotErr, want, wantErr, data)
		}
		if wantErr != nil {
			declined++
		} else if want != "" {
			texts++
		}
	}
	// The soups must reach both a declined form and text, or they test nothing.
	if declined < 100 || texts < 1000 {
		t.Fatalf("%d soups declined and %d had text: the generator no longer covers both", declined, texts)
	}
}

// Fifteen levels of forms that each draw the next ten times, a square at the
// bottom: 10^14 runs, where every run adds nothing, ran the page out of its
// work budget. Each form is now proven silent once and skipped.
func TestTextOfFormsFanningOutWithoutText(t *testing.T) {
	hostile.Run(t, hostile.Limits{MaxRSS: 512 << 20, Timeout: 20 * time.Second}, func(t *testing.T) {
		const levels = 15
		objs := rawPage("/X0 Do BT (end) Tj ET", "<</XObject<</X0 5 0 R>>>>")
		for i := range levels {
			var draws, names strings.Builder
			for j := range 10 {
				fmt.Fprintf(&draws, "/A%d Do ", j)
				fmt.Fprintf(&names, "/A%d %d 0 R", j, 6+i)
			}
			objs = append(objs, rawObj{dict: "<</Type/XObject/Subtype/Form/BBox[0 0 1 1]/Resources<</XObject<<" + names.String() + ">>>>>>",
				stream: []byte(draws.String())})
		}
		objs = append(objs, rawObj{dict: "<</Type/XObject/Subtype/Form/BBox[0 0 1 1]>>", stream: []byte("0 0 1 rg 0 0 5 5 re f")})
		got, err := pageTextOf(t, buildRawPDF(objs))
		if err != nil || got != "end" {
			t.Fatalf("ExtractPageText = (%q, %v), want \"end\"", got, err)
		}
	})
}

// One form of 4 MB of white space and a square, drawn five hundred times: 2 GB
// of tokenizing for no text, past a work budget that one reading of it fits
// in many times over.
func TestTextOfALongFormWithoutTextDrawnOften(t *testing.T) {
	hostile.Run(t, hostile.Limits{MaxRSS: 512 << 20, Timeout: 20 * time.Second}, func(t *testing.T) {
		var page strings.Builder
		for i := range 500 {
			fmt.Fprintf(&page, "q 1 0 0 1 %d %d cm /X0 Do Q ", i%25, i/25)
		}
		page.WriteString("BT (end) Tj ET")
		objs := rawPage(page.String(), "<</XObject<</X0 5 0 R>>>>")
		objs = append(objs, rawObj{dict: "<</Type/XObject/Subtype/Form/BBox[0 0 20 20]>>",
			stream: append(bytes.Repeat([]byte{' '}, 4<<20), "0 0 1 rg 0 0 5 5 re f"...)})
		got, err := pageTextOf(t, buildRawPDF(objs), WithMaxWork(1<<26))
		if err != nil || got != "end" {
			t.Fatalf("ExtractPageText = (%q, %v), want \"end\"", got, err)
		}
	})
}

// A chain of 100,000 forms, each drawing the next, drawn twice: the proof
// asked for at the second draw stops at the depth bound, as extraction does,
// rather than recurse once per form of the chain.
func TestSilentFormProofOfALongChainIsBounded(t *testing.T) {
	hostile.Run(t, hostile.Limits{MaxRSS: 1 << 30, Timeout: 30 * time.Second, MaxStack: 8 << 20}, func(t *testing.T) {
		const chain = 100_000
		objs := rawPage("/C Do /C Do BT (end) Tj ET", "<</XObject<</C 5 0 R>>>>")
		for i := range chain - 1 {
			objs = append(objs, rawObj{dict: fmt.Sprintf("<</Type/XObject/Subtype/Form/BBox[0 0 1 1]/Resources<</XObject<</C %d 0 R>>>>>>", 6+i),
				stream: []byte("/C Do")})
		}
		objs = append(objs, rawObj{dict: "<</Type/XObject/Subtype/Form/BBox[0 0 1 1]>>", stream: []byte("0 0 1 rg 0 0 5 5 re f")})
		got, err := pageTextOf(t, buildRawPDF(objs))
		if err != nil || got != "end" {
			t.Fatalf("ExtractPageText = (%q, %v), want \"end\"", got, err)
		}
	})
}

// Whether a form is silent depends on where it is drawn from, and both ways
// are covered by what silentForm memoizes: the resources a form resolves its
// names in, its caller's when it has none, and the depth it is drawn at, past
// which nothing it draws is extracted. A form proven silent in one place is drawn in another
// where it is not. Each case is checked against running every form, and must
// have text or a form pdf0 declined to read, or it does not tell a wrong skip
// from a right one. The page draws
// each form twice, because a form is proven silent only when drawn again.
func TestSilentFormsDependOnWhereTheyAreDrawn(t *testing.T) {
	form := func(res, content string) rawObj {
		return rawObj{dict: "<</Type/XObject/Subtype/Form/BBox[0 0 1 1]" + res + ">>", stream: []byte(content)}
	}
	cases := map[string][]byte{}

	// X0 has no resources. Drawn by X1 its /MC0 names nothing; drawn by the
	// page it names an /ActualText.
	objs := rawPage("/X1 Do /X1 Do /X0 Do /X0 Do", "<</XObject<</X0 5 0 R/X1 6 0 R>>/Properties<</MC0<</ActualText(P)>>>>>>")
	objs = append(objs, form("", "/Span /MC0 BDC EMC"), form("/Resources<</XObject<</X0 5 0 R>>>>", "/X0 Do"))
	cases["inherited properties"] = buildRawPDF(objs)

	// X0 has no resources. Drawn by X1 its /Y is a square; drawn by the page,
	// a form that shows text.
	objs = rawPage("/X1 Do /X1 Do /X0 Do /X0 Do", "<</XObject<</X0 5 0 R/X1 6 0 R/Y 7 0 R>>>>")
	objs = append(objs, form("", "/Y Do"), form("/Resources<</XObject<</X0 5 0 R/Y 8 0 R>>>>", "/X0 Do"),
		form("", "BT (T) Tj ET"), form("", "0 0 5 5 re f"))
	cases["inherited XObjects"] = buildRawPDF(objs)

	// X1 has resources of its own, where its /Y is a form that shows text; in
	// X0's, which draws it, there is no /Y.
	objs = rawPage("/X0 Do /X0 Do", "<</XObject<</X0 5 0 R>>>>")
	objs = append(objs, form("/Resources<</XObject<</F 6 0 R>>>>", "/F Do"),
		form("/Resources<</XObject<</Y 7 0 R>>>>", "/Y Do"), form("", "BT (T) Tj ET"))
	cases["own XObjects"] = buildRawPDF(objs)

	// A chain of forms, each drawing the next, and at the end a form that
	// shows text, or one in a filter pdf0 does not decode. From the start the
	// end is past the depth bound; from halfway it is not.
	chainTo := func(last rawObj) []byte {
		const chain = maxTextFormDepth + 8
		objs := rawPage(fmt.Sprintf("/C0 Do /C0 Do /C%d Do /C%[1]d Do", chain/2), func() string {
			var b strings.Builder
			for i := range chain {
				fmt.Fprintf(&b, "/C%d %d 0 R", i, 5+i)
			}
			return "<</XObject<<" + b.String() + ">>>>"
		}())
		for i := range chain - 1 {
			objs = append(objs, form(fmt.Sprintf("/Resources<</XObject<</N %d 0 R>>>>", 6+i), "/N Do"))
		}
		return buildRawPDF(append(objs, last))
	}
	cases["depth"] = chainTo(form("", "BT (T) Tj ET"))
	cases["depth, declined"] = chainTo(form("/Filter/NoSuchDecode", "BT (T) Tj ET"))

	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			skipSilentForms = false
			want, wantErr := pageTextOf(t, data)
			skipSilentForms = true
			got, gotErr := pageTextOf(t, data)
			if want == "" && wantErr == nil {
				t.Fatal("running every form gives no text and no error: the case has nothing to lose")
			}
			if got != want || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
				t.Errorf("got (%q, %v), running every form gives (%q, %v)", got, gotErr, want, wantErr)
			}
		})
	}
}
