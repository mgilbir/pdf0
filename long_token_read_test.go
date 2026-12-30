package pdf0

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/mgilbir/pdf0/internal/core"
	"github.com/mgilbir/pdf0/internal/hostile"
	"github.com/mgilbir/pdf0/object"
)

// TestReadLongTokensAreLinear: one long name, keyword, number or hex string,
// reached by the parses from many candidate offsets, was scanned, copied and
// converted by each of them, and quoted whole by each error. Before, each input
// here ran past the 30 s limit. Each long token now costs its length once.
func TestReadLongTokensAreLinear(t *testing.T) {
	const run = 1 << 20
	digits := strings.Repeat("1", run)
	cases := []struct {
		name  string
		n     int
		token string
	}{
		// Every "trailer" is in the comment of the one before, so the parse
		// from each reads "<</A" and then, past the end of the line, the
		// token: a dictionary value.
		{"keyword", 4000, strings.Repeat("a", run)},
		{"integer", 12000, digits},
		{"name", 30000, "/" + strings.Repeat("a", run)},
		{"hex string", 20000, "<" + strings.Repeat("ab", run/2) + ">"},
	}
	for _, tc := range cases {
		t.Run("trailers before one "+tc.name, func(t *testing.T) {
			hostile.Run(t, hostile.Limits{MaxRSS: 512 << 20, Timeout: 30 * time.Second}, func(t *testing.T) {
				raw := streamsFile(tc.n, false, func(int) string { return "trailer<</A%" }, "\n"+tc.token+" >>")
				doc, err := Read(bytes.NewReader(raw), int64(len(raw)))
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
				if got := doc.PageCount(); got != 1 {
					t.Fatalf("PageCount = %d, want 1", got)
				}
			})
		})
	}
}

// TestReadObjectStreamIndexIntoOneLongToken: an object stream's index gives
// the offset of each of its objects, and it can give offsets that all fall in
// one long token: each object parsed it again, from a fresh lexer. Before, the
// numbers ran past the 30 s limit and the name and the string past 512 MiB.
// The container's objects now share one lexer, and each token is scanned and
// decoded once.
func TestReadObjectStreamIndexIntoOneLongToken(t *testing.T) {
	const run = 1 << 20
	const n = 20000
	cases := []struct {
		name   string
		token  string
		inside bool // the offsets step through the token, rather than all start it
		want   func(object.Object) bool
	}{
		{"integer", strings.Repeat("1", run), true, func(o object.Object) bool {
			return o == object.Real(math.MaxFloat64)
		}},
		{"real", strings.Repeat("1", run/2) + "." + strings.Repeat("3", run/2), true, func(o object.Object) bool {
			return o == object.Real(math.MaxFloat64)
		}},
		{"name", "/" + strings.Repeat("a", run), false, func(o object.Object) bool {
			nm, ok := o.(object.Name)
			return ok && len(nm) == run
		}},
		{"hex string", "<" + strings.Repeat("ab", run/2) + ">", false, func(o object.Object) bool {
			s, ok := o.(object.String)
			return ok && len(s.Value) == run/2 && s.Value[0] == 0xab
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hostile.Run(t, hostile.Limits{MaxRSS: 512 << 20, Timeout: 30 * time.Second}, func(t *testing.T) {
				var index strings.Builder
				for k := range n {
					off := 0
					if tc.inside {
						off = k * (run / 2 / n)
					}
					fmt.Fprintf(&index, "%d %d ", 10+k, off)
				}
				index.WriteString("\n")
				body := index.String() + tc.token + "\n"
				container := fmt.Sprintf("4 0 obj << /Type /ObjStm /N %d /First %d /Length %d >> stream\n%s\nendstream endobj\n",
					n, index.Len(), len(body), body)
				raw := streamsFile(1, false, func(int) string { return container }, "")
				doc, err := Read(bytes.NewReader(raw), int64(len(raw)))
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
				// The materialisation budget charges each object what its
				// value would cost on its own, shared or not, so it stops
				// the megabyte names and strings after the first few hundred,
				// as it did before, and says so.
				last := 10 + n - 1
				if !tc.inside {
					last = 10 + 400
					if len(doc.skippedObjStms) != 1 || doc.skippedObjStms[0] != (core.SkippedObjStm{Num: 4, Reason: core.ReasonLimit}) {
						t.Fatalf("skipped object streams %v, want object stream 4 for the limit", doc.skippedObjStms)
					}
				}
				for _, num := range []int{10, (10 + last) / 2, last} {
					iobj, ok := doc.Objects[num]
					if !ok || !tc.want(iobj.Value) {
						t.Fatalf("object %d = %v (present %v)", num, iobj, ok)
					}
				}
			})
		})
	}
}
