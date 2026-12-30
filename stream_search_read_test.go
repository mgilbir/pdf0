package pdf0

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/mgilbir/pdf0/internal/hostile"
	"github.com/mgilbir/pdf0/object"
)

// streamsFile writes a one-page document followed by n stream objects 4..n+3
// built by body(num), with a cross-reference table when withXRef is set and,
// without one, a startxref that points nowhere, so that Read rebuilds the table
// by scanning. tail is written after the streams.
func streamsFile(n int, withXRef bool, body func(num int) string, tail string) []byte {
	var b bytes.Buffer
	offsets := make([]int, n+4)
	b.WriteString("%PDF-1.7\n")
	for num, s := range []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>",
	} {
		offsets[num+1] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj %s endobj\n", num+1, s)
	}
	for num := 4; num < n+4; num++ {
		offsets[num] = b.Len()
		b.WriteString(body(num))
	}
	b.WriteString(tail)
	if !withXRef {
		b.WriteString("\nstartxref\n999999999\n%%EOF\n")
		return b.Bytes()
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", n+4)
	for num := 1; num < n+4; num++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offsets[num])
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", n+4, xref)
	return b.Bytes()
}

// TestReadStreamsWithoutEndstreamIsLinear: streams whose /Length is wrong and
// that have no endstream of their own are each searched for one. Read searched
// from every such stream to the end of the file, so the cost was the square of
// the file: 50,000 of them took 31 s, and 100,000 — the size here — 108 s. The
// search now remembers what it found, and the whole file is searched once. Without a cross-reference table the same streams arrive by
// the scan-rebuild instead; that path shared the search.
func TestReadStreamsWithoutEndstreamIsLinear(t *testing.T) {
	const n = 100000
	noEnd := func(num int) string { return fmt.Sprintf("%d 0 obj << /Length 9 >> stream\nabc\nendobj\n", num) }
	for _, withXRef := range []bool{true, false} {
		t.Run(fmt.Sprintf("xref=%v", withXRef), func(t *testing.T) {
			hostile.Run(t, hostile.Limits{MaxRSS: 512 << 20, Timeout: 30 * time.Second}, func(t *testing.T) {
				raw := streamsFile(n, withXRef, noEnd, "")
				start := time.Now()
				doc, err := Read(bytes.NewReader(raw), int64(len(raw)))
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
				// No stream has an endstream, so none of them is an object; the
				// page tree still is.
				if got := doc.PageCount(); got != 1 {
					t.Fatalf("PageCount = %d, want 1", got)
				}
				for num := 4; num < n+4; num++ {
					if _, ok := doc.Objects[num]; ok {
						t.Fatalf("object %d loaded, but it has no endstream", num)
					}
				}
				t.Logf("%d streams without endstream, %d bytes: Read in %v", n, len(raw), time.Since(start))
			})
		})
	}
}

// TestReadStreamsSharingOneEndstreamShareTheirCopy: streams that read past
// their own end into one another hold the same bytes, and Read copied each
// stream's on its own, so memory was the square of the file: 50,000 streams
// that all read to one endstream at the end of a 2 MB file needed tens of
// gigabytes. They now share one copy of the bytes they overlap in.
//
// Two ways to get there: wrong /Lengths that leave every stream searching for
// the one endstream at the end (rebuilt table), and /Lengths that are right
// but nest, every stream's data running to the same keyword (a table the file
// supplies). Each stream still holds exactly its own bytes, none of them the
// source's.
func TestReadStreamsSharingOneEndstreamShareTheirCopy(t *testing.T) {
	cases := []struct {
		name string
		n    int
		raw  func(n int) []byte
		data func(raw []byte, num int) []byte // what stream num must hold
	}{
		{
			name: "searched",
			n:    50000,
			raw: func(n int) []byte {
				return streamsFile(n, false, func(num int) string {
					return fmt.Sprintf("%d 0 obj << /Length 9 >> stream\nabc\nendobj\n", num)
				}, "endstream\nendobj\n")
			},
			data: func(raw []byte, num int) []byte {
				// From after this stream's EOL to before the EOL ahead of the
				// one endstream.
				hdr := fmt.Appendf(nil, "\n%d 0 obj << /Length 9 >> stream\n", num)
				i := bytes.Index(raw, hdr) + len(hdr)
				return raw[i : bytes.LastIndex(raw, []byte("endstream"))-1]
			},
		},
		{
			name: "declared",
			n:    10000,
			raw:  nestedLengthFile,
			data: func(raw []byte, num int) []byte {
				hdr := fmt.Appendf(nil, "%d 0 obj << /Length ", num)
				i := bytes.Index(raw, hdr)
				i += bytes.Index(raw[i:], []byte("stream\n")) + len("stream\n")
				return raw[i:bytes.LastIndex(raw, []byte("\nendstream"))]
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hostile.Run(t, hostile.Limits{MaxRSS: 512 << 20, Timeout: 30 * time.Second}, func(t *testing.T) {
				raw := tc.raw(tc.n)
				doc, err := Read(bytes.NewReader(raw), int64(len(raw)))
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
				want := make(map[int][]byte)
				for _, num := range []int{4, 5, tc.n / 2, tc.n + 3} {
					want[num] = bytes.Clone(tc.data(raw, num))
				}
				for i := range raw {
					raw[i] = '#' // a stream that still read the source would change
				}
				for num, w := range want {
					iobj, ok := doc.Objects[num]
					if !ok {
						t.Fatalf("object %d not loaded", num)
					}
					st, ok := iobj.Value.(*object.Stream)
					if !ok {
						t.Fatalf("object %d is %T, want a stream", num, iobj.Value)
					}
					if !bytes.Equal(st.Data, w) {
						t.Fatalf("object %d holds %d bytes (%.20q…), want %d (%.20q…)", num, len(st.Data), st.Data, len(w), w)
					}
				}
			})
		})
	}
}

// nestedLengthFile has a cross-reference table and n streams whose /Length is
// right and runs, for each of them, to the one endstream at the end: stream
// k+1's header is inside stream k's data. Lengths are written ten digits wide,
// so that every header has the same size and each Length can be worked out
// before it is written.
func nestedLengthFile(n int) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	offsets := make([]int, n+4)
	for num, s := range []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>",
	} {
		offsets[num+1] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj %s endobj\n", num+1, s)
	}
	header := func(num, length int) string { return fmt.Sprintf("%d 0 obj << /Length %010d >> stream\n", num, length) }
	end := b.Len()
	for num := 4; num < n+4; num++ {
		end += len(header(num, 0))
	}
	for num := 4; num < n+4; num++ {
		offsets[num] = b.Len()
		b.WriteString(header(num, end-(b.Len()+len(header(num, 0)))))
	}
	b.WriteString("\nendstream\nendobj\n")
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", n+4)
	for num := 1; num < n+4; num++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offsets[num])
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", n+4, xref)
	return b.Bytes()
}
