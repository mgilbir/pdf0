package pdf0

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mgilbir/pdf0/internal/hostile"
	"github.com/mgilbir/pdf0/object"
)

// TestReadLiteralStringsAreLinear: a file whose cross-reference table is gone
// is read by parsing from every "trailer" keyword and every object header in
// it. When each of those opens a literal string that runs on over all the
// ones after it — one that never closes, or nested ones that each close far
// away — each parse decoded its string to its end, and kept it when the
// object it was in parsed: the work, and the memory, were the square of the
// file. Before, 8,000 such objects took 1.2 GB; the inputs here, 200,000 of
// them, ran past the limits. Each string is now read once, and the values of
// strings inside one share its bytes.
func TestReadLiteralStringsAreLinear(t *testing.T) {
	const n = 200000
	header := func(num int) string { return fmt.Sprintf("%d 0 obj (\n", num) }
	cases := []struct {
		name string
		body func(num int) string
		tail string
	}{
		// The arena's trailer_miles: every string runs to the end of the file.
		{"trailers before unclosed strings", func(int) string { return "trailer(\n" }, ""},
		{"trailers in strings that close", func(int) string { return "trailer<</A(\n" }, strings.Repeat(")", n)},
		{"headers before unclosed strings", header, ""},
		{"headers in strings that close", header, strings.Repeat(")", n) + " endobj"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hostile.Run(t, hostile.Limits{MaxRSS: 512 << 20, Timeout: 30 * time.Second}, func(t *testing.T) {
				raw := streamsFile(n, false, tc.body, tc.tail)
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

// TestReadNestedObjectsKeepOneCopy: every object header opens a string, and
// the strings all close, one ") endobj" each, at the end: each object parses,
// and its value is everything from its string's start to its close. The
// values add up to the square of the file, but each is a stretch of one
// decoded copy of it.
func TestReadNestedObjectsKeepOneCopy(t *testing.T) {
	const n = 50000
	hostile.Run(t, hostile.Limits{MaxRSS: 512 << 20, Timeout: 30 * time.Second}, func(t *testing.T) {
		raw := streamsFile(n, false, func(num int) string { return fmt.Sprintf("%d 0 obj (\n", num) }, strings.Repeat(") endobj\n", n))
		doc, err := Read(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		// Object num's string holds the headers after it, each with its
		// "(", and as many ") endobj" lines as there are headers after it,
		// less the ")" that closes it.
		for _, num := range []int{4, 4 + n/2, n + 3} {
			s, ok := doc.Objects[num].Value.(object.String)
			if !ok {
				t.Fatalf("object %d = %v, want a string", num, doc.Objects[num])
			}
			var want strings.Builder
			want.WriteString("\n")
			for k := num + 1; k < n+4; k++ {
				fmt.Fprintf(&want, "%d 0 obj (\n", k)
			}
			want.WriteString(strings.Repeat(") endobj\n", n+3-num))
			if string(s.Value) != want.String() {
				t.Fatalf("object %d holds %d bytes, want %d", num, len(s.Value), want.Len())
			}
		}
	})
}
