package pdf0

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mgilbir/pdf0/internal/hostile"
)

// TestTextUnderACMapOfManyCodespaceRanges: a Type 0 font whose embedded CMap
// declares 65,536 codespace ranges, and a page showing 100,000 codes in it.
// LoadCMap refused the CMap, past its bound of 256 ranges, but the code cutter
// text extraction falls back to read the ranges again without that bound and
// without the run's meter, and cut every code through all of them: 40 seconds
// for one page of a 925 KB file. The cutter now holds the same bound, so the
// codes are cut by the two-byte guess, as for a font whose CMap gives no
// codespace.
func TestTextUnderACMapOfManyCodespaceRanges(t *testing.T) {
	hostile.Run(t, hostile.Limits{MaxRSS: 512 << 20, Timeout: 20 * time.Second}, func(t *testing.T) {
		var cm strings.Builder
		cm.WriteString("/CIDInit /ProcSet findresource begin 12 dict begin begincmap\n")
		const ranges = 1 << 16
		for s := 0; s < ranges/100; s++ {
			cm.WriteString("100 begincodespacerange\n")
			for k := range 100 {
				c := 0x01000000 + 2*(s*100+k)
				fmt.Fprintf(&cm, "<%08X> <%08X>\n", c, c)
			}
			cm.WriteString("endcodespacerange\n")
		}
		cm.WriteString("1 begincodespacerange <0000> <00FF> endcodespacerange\n")
		cm.WriteString("1 begincidrange <0000> <00FF> 0 endcidrange\nendcmap\n")

		content := "BT /F 1 Tf 10 10 Td <" + strings.Repeat("0024", 100000) + "> Tj ET"
		objs := rawPage(content, "<</Font<</F 5 0 R>>>>")
		objs = append(objs,
			rawObj{dict: "<</Type/Font/Subtype/Type0/BaseFont/C/Encoding 6 0 R/DescendantFonts[7 0 R]>>"},
			rawObj{dict: "<</Type/CMap/CMapName/C/CIDSystemInfo<</Registry(Adobe)/Ordering(Identity)/Supplement 0>>/Filter/FlateDecode>>",
				stream: zlibBytes([]byte(cm.String()))},
			rawObj{dict: "<</Type/Font/Subtype/CIDFontType2/BaseFont/C/CIDSystemInfo<</Registry(Adobe)/Ordering(Identity)/Supplement 0>>>>"},
		)
		data := buildRawPDF(objs)
		doc, err := Read(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := doc.ExtractPageText(doc.PageList()[0]); err != nil {
			t.Fatalf("ExtractPageText: %v", err)
		}
	})
}
