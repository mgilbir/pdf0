package images

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/mgilbir/pdf0/internal/core"
	"github.com/mgilbir/pdf0/object"
)

// viewBuilder numbers objects for a test document and builds its view.
type viewBuilder struct {
	objs map[int]*object.IndirectObject
	next int
}

func newViewBuilder() *viewBuilder {
	return &viewBuilder{objs: map[int]*object.IndirectObject{}, next: 10}
}

// add stores v as the next object and returns a reference to it.
func (b *viewBuilder) add(v object.Object) object.IndirectRef {
	n := b.next
	b.next++
	b.objs[n] = &object.IndirectObject{Number: n, Value: v}
	return object.IndirectRef{Number: n}
}

// view is a document whose pages are the given page dictionaries.
func (b *viewBuilder) view(pages ...*object.Dictionary) core.View {
	var kids object.Array
	for _, pg := range pages {
		pg.Set("Type", object.Name("Page"))
		kids = append(kids, b.add(pg))
	}
	tree := b.add(object.NewDictionary(
		object.Entry{Key: "Type", Value: object.Name("Pages")},
		object.Entry{Key: "Kids", Value: kids},
		object.Entry{Key: "Count", Value: object.Integer(len(kids))}))
	cat := b.add(object.NewDictionary(object.Entry{Key: "Type", Value: object.Name("Catalog")}, object.Entry{Key: "Pages", Value: tree}))
	return core.View{
		Objects: b.objs,
		Trailer: object.NewDictionary(object.Entry{Key: "Root", Value: cat}),
		Limits:  core.DefaultLimits(),
	}
}

// formXObject is an empty form XObject with the given resources, or none.
func formXObject(res object.Object) *object.Stream {
	d := object.NewDictionary(
		object.Entry{Key: "Type", Value: object.Name("XObject")},
		object.Entry{Key: "Subtype", Value: object.Name("Form")})
	if res != nil {
		d.Set("Resources", res)
	}
	return object.NewStream(d, nil)
}

// xobjectRes is a resource dictionary whose /XObject is xobjs.
func xobjectRes(xobjs object.Object) *object.Dictionary {
	return object.NewDictionary(object.Entry{Key: "XObject", Value: xobjs})
}

// walked is what walk yields, in order: each image's object number and
// whether it decoded.
func walked(v core.View) []string {
	var got []string
	walk(v, func(im ExtractedImage) bool {
		got = append(got, fmt.Sprintf("%d:%v", im.ObjNum, im.Decoded))
		return true
	})
	return got
}

// imageSoup is a document of forms and images named from a few /XObject
// dictionaries the forms and pages share at random: a form's resources name
// one of them, are its own dictionary naming one, or are absent, and entries
// are images, forms, a stream written in the dictionary, a value that is no
// stream, or a reference to nothing. Annotation appearances draw forms too.
// No more than seven forms, so no walk is cut by the depth bound.
func imageSoup(rng *rand.Rand) core.View {
	b := newViewBuilder()
	nDicts, nForms, nImages := 1+rng.IntN(3), rng.IntN(8), 1+rng.IntN(5)
	dicts := make([]*object.Dictionary, nDicts)
	dictRefs := make([]object.IndirectRef, nDicts)
	for i := range dicts {
		dicts[i] = &object.Dictionary{}
		dictRefs[i] = b.add(dicts[i])
	}
	var images, forms []object.IndirectRef
	for i := range nImages {
		images = append(images, b.add(imageXObject(1, 1, 8, "DeviceGray", "", []byte{byte(i)})))
	}
	res := func() object.Object {
		switch rng.IntN(4) {
		case 0:
			return nil
		case 1:
			return xobjectRes(dictRefs[rng.IntN(nDicts)])
		default:
			return b.add(xobjectRes(dictRefs[rng.IntN(nDicts)]))
		}
	}
	for range nForms {
		forms = append(forms, b.add(formXObject(res())))
	}
	for _, d := range dicts {
		for j := range rng.IntN(7) {
			var v object.Object
			switch k := rng.IntN(10); {
			case k < 4 && len(forms) > 0:
				v = forms[rng.IntN(len(forms))]
			case k < 7:
				v = images[rng.IntN(len(images))]
			case k == 7:
				v = imageXObject(1, 1, 8, "DeviceGray", "", []byte{0xff})
			case k == 8:
				v = object.Integer(7)
			default:
				v = object.IndirectRef{Number: 9999}
			}
			d.Set(object.Name(fmt.Sprintf("X%d", j)), v)
		}
	}
	var pages []*object.Dictionary
	for range 1 + rng.IntN(2) {
		pg := &object.Dictionary{}
		if r := res(); r != nil {
			pg.Set("Resources", r)
		}
		if len(forms) > 0 && rng.IntN(2) == 0 {
			ap := object.NewDictionary(object.Entry{Key: "N", Value: forms[rng.IntN(len(forms))]})
			pg.Set("Annots", object.Array{object.NewDictionary(object.Entry{Key: "AP", Value: ap})})
		}
		pages = append(pages, pg)
	}
	return b.view(pages...)
}

// Skipping the /XObject dictionaries walked to the end yields what walking
// them every time does, in the same order: on every soup, the images, by object number, in
// sequence, and whether each decoded.
func TestImagesSkipDictionariesWalkedToTheEnd(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	yields, direct := 0, 0
	for trial := range 3000 {
		v := imageSoup(rng)
		walkXObjectsOnce = false
		want := walked(v)
		walkXObjectsOnce = true
		got := walked(v)
		if !slices.Equal(got, want) {
			t.Fatalf("trial %d: walked %v, walking every dictionary each time gives %v", trial, got, want)
		}
		yields += len(want)
		if slices.ContainsFunc(want, func(s string) bool { return s[0] == '0' }) {
			direct++
		}
	}
	// The soups must reach images, and streams written in a dictionary, or
	// they test nothing.
	if yields < 3000 || direct < 300 {
		t.Fatalf("%d images yielded, %d soups with a direct stream: the generator no longer covers both", yields, direct)
	}
}
