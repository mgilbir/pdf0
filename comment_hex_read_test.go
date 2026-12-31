package pdf0

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/mgilbir/pdf0/internal/hostile"
)

// TestReadCommentsAndHexStringsAreLinear: a file whose cross-reference table is
// gone is read by parsing from every "trailer" keyword and every object header
// in it. When those parses all run into the same comment line, or a '<' that
// never meets its '>', each one scanned it again: the cost was the square of
// the file. On the inputs here, 100,000 or 200,000 such keywords, each took
// between 84 s and 170 s. Each is now scanned once.
func TestReadCommentsAndHexStringsAreLinear(t *testing.T) {
	cases := []struct {
		name string
		n    int
		body func(num int) string
		tail string
	}{
		// Every "trailer" on one line of comment: each parse skipped the rest of
		// the line.
		{"trailers in a comment", 200000, func(int) string { return "trailer%" }, ""},
		// Every object header on one line of comment.
		{"headers in a comment", 200000, func(num int) string { return fmt.Sprintf("%d 0 obj %%", num) }, ""},
		// A '<' after every "trailer", and a single '>' at the end: each parse
		// searched to it, then decoded everything before it.
		{"trailers before one '>'", 100000, func(int) string { return "trailer<\n" }, ">"},
		{"headers before one '>'", 100000, func(num int) string { return fmt.Sprintf("%d 0 obj <\n", num) }, ">"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hostile.Run(t, hostile.Limits{MaxRSS: 512 << 20, Timeout: 30 * time.Second}, func(t *testing.T) {
				raw := streamsFile(tc.n, false, tc.body, tc.tail)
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
