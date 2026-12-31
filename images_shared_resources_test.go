package pdf0

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mgilbir/pdf0/internal/hostile"
)

// A form drawing 3,000 forms that share one resource dictionary, which names
// 3,000 more and an image: each of the first walked the shared dictionary
// again, 9 million entries, past a work budget that one walk of it fits in
// many times over. It is walked once, and the image is found.
func TestImagesOfFormsSharingResourcesAreLinear(t *testing.T) {
	hostile.Run(t, hostile.Limits{MaxRSS: 512 << 20, Timeout: 20 * time.Second}, func(t *testing.T) {
		const n = 3000
		// 5 the outer form, 6 its resources' /XObject, 7 the shared one, 8 the
		// image, then the n forms named by 6 and the n named by 7.
		objs := rawPage("/G Do", "<</XObject<</G 5 0 R>>>>")
		objs = append(objs, rawObj{dict: "<</Type/XObject/Subtype/Form/BBox[0 0 1 1]/Resources<</XObject 6 0 R>>>>", stream: []byte("n")})
		var outer, shared strings.Builder
		for i := range n {
			fmt.Fprintf(&outer, "/A%d %d 0 R", i, 9+i)
			fmt.Fprintf(&shared, "/B%d %d 0 R", i, 9+n+i)
		}
		objs = append(objs, rawObj{dict: "<<" + outer.String() + ">>"},
			rawObj{dict: "<<" + shared.String() + "/Im 8 0 R>>"},
			rawObj{dict: "<</Type/XObject/Subtype/Image/Width 1/Height 1/BitsPerComponent 8/ColorSpace/DeviceGray>>", stream: []byte{0x40}})
		for range n {
			objs = append(objs, rawObj{dict: "<</Type/XObject/Subtype/Form/BBox[0 0 1 1]/Resources<</XObject 7 0 R>>>>", stream: []byte("n")})
		}
		for range n {
			objs = append(objs, rawObj{dict: "<</Type/XObject/Subtype/Form/BBox[0 0 1 1]>>", stream: []byte("n")})
		}
		data := buildRawPDF(objs)
		doc, err := Read(bytes.NewReader(data), int64(len(data)), WithMaxWork(1<<20))
		if err != nil {
			t.Fatal(err)
		}
		imgs, err := doc.ExtractImagesContext(context.Background())
		if err != nil || len(imgs) != 1 || imgs[0].ObjNum != 8 || !imgs[0].Decoded {
			t.Fatalf("ExtractImagesContext = (%d images, %v), want the one image, object 8, decoded", len(imgs), err)
		}
	})
}
