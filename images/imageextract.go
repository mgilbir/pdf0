package images

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/mgilbir/pdf0/internal/core"
	"github.com/mgilbir/pdf0/object"
	"image"
	"image/color"
	"image/jpeg"
	"strconv"

	"github.com/mgilbir/gopenjpeg"

	"github.com/mgilbir/pdf0/internal/ccitt"
	"github.com/mgilbir/pdf0/internal/jbig2"
)

// This file owns image extraction, the work behind the root package's
// Document.ImagesContext, Document.ExtractImagesContext and their context-free
// forms (images_api.go): the traversal that reaches image XObjects through page
// resources, form XObjects and annotation appearance streams, and the dispatch
// from a stream's filter chain to a decoder (ISO 32000-2 clause 8.9). The
// codecs live elsewhere — internal/ccitt, internal/jbig2, imagejpeg.go,
// imagecolor.go, imagemask.go — only the JPXDecode bridge to gopenjpeg is here;
// an image no codec can render yields the raw encoded bytes and a Note rather
// than an error, so one bad image never aborts the walk. The per-codec support
// table is below, before ExtractedImage.

// decodeJPX decodes a JPEG 2000 (JPXDecode) codestream or JP2 container to a
// standard-library image using gopenjpeg, a pure-Go port of OpenJPEG. It returns
// a nil image for inputs it cannot render (decode error, ICC-only colour,
// sub-sampled or >16-bit components) so the caller can fall back to the raw
// bytes, and a *core.LimitError for a header whose geometry is over the image
// budget — checked from the header before the codec allocates a component
// plane. smaskInData is the image dictionary's /SMaskInData value, which
// governs whether an opacity channel packaged in the codestream is used (see
// jpxComponentsToImage).
func decodeJPX(lim core.Limits, data []byte, smaskInData int) (image.Image, error) {
	info, err := gopenjpeg.ReadInfo(bytes.NewReader(data))
	if err != nil {
		return nil, nil
	}
	if info.X1 < info.X0 || info.Y1 < info.Y0 {
		return nil, nil
	}
	if err := lim.CheckImage(int64(info.X1-info.X0), int64(info.Y1-info.Y0), int64(len(info.Components))); err != nil {
		return nil, err
	}
	img, err := gopenjpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, nil
	}
	// Normalise colour (sYCC/eYCC/CMYK -> sRGB and upsample sub-sampled
	// components); images carrying only an ICC profile keep their raw layout.
	_ = img.ConvertToRGB()
	if std, err := img.ToStandard(); err == nil {
		return std, nil
	}
	// ToStandard declines sub-sampled or many-component images; assemble them from
	// the component data, upsampling each to the largest component's grid.
	if m := jpxComponentsToImage(lim, img, smaskInData); m != nil {
		return m, nil
	}
	return nil, nil
}

// jpxComponentsToImage builds a grayscale or RGB image from a decoded JPEG 2000
// image's components, nearest-neighbour upsampling any sub-sampled component to
// the largest component's dimensions and scaling each sample to 8 bits.
//
// Channel roles follow the specs rather than position alone. An opacity
// channel is the one the codestream's channel-definition (cdef) box flags
// (ISO 15444-1, surfaced as Component.Alpha), or — for a codestream without
// cdef that carries one channel more than its colour space needs (the shape
// real-world grey+extra files take) — the trailing extra channel. Whether
// that opacity channel is USED is the image dictionary's /SMaskInData
// (ISO 32000-2, Table 87): 0 (the default) means encoded soft-mask
// information "shall be ignored", so only the colour channels render; 1 means
// the samples carry an opacity channel (rendered into the alpha of an NRGBA);
// 2 means the colour channels are premultiplied with the opacity channel
// (rendered as a premultiplied-alpha RGBA).
func jpxComponentsToImage(lim core.Limits, img *gopenjpeg.Image, smaskInData int) image.Image {
	nc := img.NumComponents()
	if nc == 0 {
		return nil
	}
	refW, refH := 0, 0
	for i := 0; i < nc; i++ {
		c := img.Component(i)
		if int(c.W) > refW {
			refW = int(c.W)
		}
		if int(c.H) > refH {
			refH = int(c.H)
		}
	}
	if refW <= 0 || refH <= 0 {
		return nil
	}
	// The reference grid is the largest component's, which a header need not
	// have declared as the image size; it is what the output is allocated at.
	if lim.CheckImage(int64(refW), int64(refH), 1) != nil {
		return nil
	}
	// at returns component c's sample covering reference pixel (rx,ry), level-
	// shifted, scaled to 8 bits and clamped. A component with no samples (or a
	// short Data slice from a damaged codestream) reads as 0 rather than
	// panicking — this runs on untrusted input.
	at := func(c gopenjpeg.Component, rx, ry int) uint8 {
		if c.W == 0 || c.H == 0 {
			return 0
		}
		cx, cy := rx*int(c.W)/refW, ry*int(c.H)/refH
		idx := cy*int(c.W) + cx
		if idx < 0 || idx >= len(c.Data) {
			return 0
		}
		v := c.Data[idx]
		if c.Sgnd {
			v += 1 << (c.Prec - 1)
		}
		if c.Prec < 8 {
			v <<= (8 - c.Prec)
		} else if c.Prec > 8 {
			v >>= (c.Prec - 8)
		}
		if v < 0 {
			v = 0
		} else if v > 0xff {
			v = 0xff
		}
		return uint8(v)
	}
	// Identify the opacity channel: the cdef-flagged component, or — with no
	// cdef box — the trailing extra channel of a grey+extra pair (the layout
	// the sweep-13 files carry; ISO 15444-1 leaves an unflagged extra channel
	// undefined, and two-channel greyscale is the only unambiguous case).
	alphaIdx := -1
	for i := 0; i < nc; i++ {
		if img.Component(i).Alpha != 0 {
			alphaIdx = i
			break
		}
	}
	if alphaIdx < 0 && nc == 2 {
		alphaIdx = 1
	}
	var colour []gopenjpeg.Component
	for i := 0; i < nc; i++ {
		if i != alphaIdx {
			colour = append(colour, img.Component(i))
		}
	}
	// /SMaskInData 0: encoded soft-mask information shall be ignored
	// (ISO 32000-2, Table 87) — only the colour channels render.
	useAlpha := alphaIdx >= 0 && smaskInData > 0
	ca := gopenjpeg.Component{}
	if useAlpha {
		ca = img.Component(alphaIdx)
	}

	if len(colour) == 1 {
		c := colour[0]
		if !useAlpha {
			g := image.NewGray(image.Rect(0, 0, refW, refH))
			for y := 0; y < refH; y++ {
				for x := 0; x < refW; x++ {
					g.Pix[y*refW+x] = at(c, x, y)
				}
			}
			return g
		}
		if smaskInData == 2 {
			// Colour samples are premultiplied with the opacity channel —
			// exactly Go's alpha-premultiplied RGBA representation.
			rgba := image.NewRGBA(image.Rect(0, 0, refW, refH))
			for y := 0; y < refH; y++ {
				for x := 0; x < refW; x++ {
					i := rgba.PixOffset(x, y)
					g := at(c, x, y)
					rgba.Pix[i], rgba.Pix[i+1], rgba.Pix[i+2] = g, g, g
					rgba.Pix[i+3] = at(ca, x, y)
				}
			}
			return rgba
		}
		rgba := image.NewNRGBA(image.Rect(0, 0, refW, refH))
		for y := 0; y < refH; y++ {
			for x := 0; x < refW; x++ {
				i := rgba.PixOffset(x, y)
				g := at(c, x, y)
				rgba.Pix[i], rgba.Pix[i+1], rgba.Pix[i+2] = g, g, g
				rgba.Pix[i+3] = at(ca, x, y)
			}
		}
		return rgba
	}
	if len(colour) < 3 {
		return nil // no unambiguous colour layout
	}
	c0, c1, c2 := colour[0], colour[1], colour[2]
	set := func(px []byte, i, x, y int) {
		px[i] = at(c0, x, y)
		px[i+1] = at(c1, x, y)
		px[i+2] = at(c2, x, y)
	}
	if useAlpha && smaskInData == 2 {
		rgba := image.NewRGBA(image.Rect(0, 0, refW, refH))
		for y := 0; y < refH; y++ {
			for x := 0; x < refW; x++ {
				i := rgba.PixOffset(x, y)
				set(rgba.Pix, i, x, y)
				rgba.Pix[i+3] = at(ca, x, y)
			}
		}
		return rgba
	}
	rgba := image.NewNRGBA(image.Rect(0, 0, refW, refH))
	for y := 0; y < refH; y++ {
		for x := 0; x < refW; x++ {
			i := rgba.PixOffset(x, y)
			set(rgba.Pix, i, x, y)
			if useAlpha {
				rgba.Pix[i+3] = at(ca, x, y)
			} else {
				rgba.Pix[i+3] = 0xff
			}
		}
	}
	return rgba
}

// Per-codec support. For each image XObject the extractor reports the geometry
// and, where the codec is one this package decodes, the decoded pixels:
//
//   - DCTDecode (JPEG)                  -> decoded via image/jpeg (stdlib)
//   - raw, or only general-purpose      -> decoded from the sample bytes
//     filters (Flate, LZW, ASCIIHex,
//     ASCII85, RunLength)
//   - CCITTFaxDecode (Group 3/4 fax)    -> decoded by the built-in internal/ccitt
//     codec
//   - JBIG2Decode                       -> generic, symbol/text, refinement and
//     halftone regions (arithmetic and Huffman) decoded by internal/jbig2
//   - JPXDecode                         -> JPEG 2000 decoded by gopenjpeg, a
//     pure-Go port of the OpenJPEG reference codec

// ExtractedImage is one image XObject: its geometry, its codec, and its decoded
// pixels when available.
type ExtractedImage struct {
	ObjNum           int         // object number of the image XObject
	Width, Height    int         // pixel dimensions
	BitsPerComponent int         // bits per colour component
	ColorSpace       string      // colour space name (best effort)
	Filter           string      // the image codec (the last filter in the chain)
	Image            image.Image // decoded pixels, or nil if the codec was not decoded
	Encoded          []byte      // the encoded stream bytes when Image is nil
	Decoded          bool        // whether Image holds decoded pixels
	// Note says why the image was not decoded, or — for a decoded image — what
	// was left out of it (a mask over the image budget). It is empty when the
	// image decoded whole. A budget refusal names its guard, "image-pixels".
	Note string
}

// walk yields every image XObject reachable from the document's pages: each
// page's resources, the form XObjects nested in them, and every annotation
// appearance stream. Each image is yielded once; yield returning false stops
// the traversal.
//
// It takes a view rather than a document so that this package never names the
// root package's central type. The caller starts the run and builds the view.
func walk(d core.View, yield func(ExtractedImage) bool) {
	cat := d.Catalog()
	if cat == nil {
		return
	}
	seen := &visited{objs: map[int]bool{}, dicts: map[*object.Dictionary]bool{}}
	for _, pg := range d.Pages(cat.Get("Pages")) {
		// Per page, on top of the per-image check the yield wrapper applies:
		// a page whose resources hold no images still costs a resource walk.
		if d.Cancel.Stopped() {
			return
		}
		if !collectImagesFrom(d, d.Resources(pg.Dict), seen, 0, yield) {
			return
		}
		// Annotation appearance streams (/Annots -> /AP) are form XObjects with
		// their own resources, a common home for images (stamps, form fields).
		if annots, ok := d.Resolve(pg.Dict.Get("Annots")).(object.Array); ok {
			for _, a := range annots {
				d.Charge(1)
				ad := d.ResolveDict(a)
				if ad == nil {
					continue
				}
				ap := d.ResolveDict(ad.Get("AP"))
				if ap == nil {
					continue
				}
				for entry := range ap.Values() {
					if !collectAppearanceImages(d, entry, seen, yield) {
						return
					}
				}
			}
		}
	}
}

// collectAppearanceImages walks an annotation appearance entry (/N, /D or /R),
// which is either a form-XObject stream or a subdictionary of appearance states
// (each value a stream), following each into its resources. It returns false
// once yield does.
//
// The subdictionary is one level deep by definition (ISO 32000-2 12.5.5), and
// only one level is followed. It used to recurse into any dictionary value, so
// a state dictionary that named itself recursed until the stack overflowed.
func collectAppearanceImages(d core.View, entry object.Object, seen *visited, yield func(ExtractedImage) bool) bool {
	switch v := d.Resolve(entry).(type) {
	case *object.Stream:
		return collectAppearanceStream(d, entry, v, seen, yield)
	case *object.Dictionary:
		for state := range v.Values() {
			if st, ok := d.Resolve(state).(*object.Stream); ok {
				if !collectAppearanceStream(d, state, st, seen, yield) {
					return false
				}
			}
		}
	}
	return true
}

// collectAppearanceStream follows one appearance stream into its resources.
func collectAppearanceStream(d core.View, ref object.Object, st *object.Stream, seen *visited, yield func(ExtractedImage) bool) bool {
	if num := object.RefNum(ref); num > 0 {
		if seen.objs[num] {
			return true
		}
		seen.objs[num] = true
	}
	return collectImagesFrom(d, d.ResolveDict(st.Dict.Get("Resources")), seen, 1, yield)
}

// visited is what an image walk has been through: the XObjects, by object
// number, and the /XObject dictionaries walked to the end.
type visited struct {
	objs  map[int]bool
	dicts map[*object.Dictionary]bool
}

// collectImagesFrom walks a resource dictionary's /XObject entries, extracting
// image XObjects and recursing into form XObjects' own resources. seen guards
// against revisiting a shared or self-referential XObject; depth bounds runaway
// recursion. It returns false once yield does.
//
// An /XObject dictionary walked to the end is not walked again. Forms
// commonly share one resource dictionary, and each form walked it again: n
// forms sharing a dictionary of n entries were n² entries. Once a walk of a
// dictionary has ended, every XObject in it is in seen, so another walk would
// skip each entry and find nothing. A stream written in the dictionary rather
// than referenced has no object number to be seen by, so a dictionary holding
// one is walked each time, as before.
//
// A dictionary met again while a walk of it is under way, through a form it
// names, is walked again, as before: the nested walk reaches its remaining
// entries first, and in the order they come. Every walk under way is on the
// stack, which the depth bound holds to 17 levels, so a dictionary is walked
// at most 17 times before one of its walks ends, and never after.
func collectImagesFrom(d core.View, res *object.Dictionary, seen *visited, depth int, yield func(ExtractedImage) bool) bool {
	if res == nil || depth > 16 {
		return true
	}
	xobjs := d.ResolveDict(res.Get("XObject"))
	if xobjs == nil {
		return true
	}
	d.Charge(1)
	if seen.dicts[xobjs] {
		return true
	}
	for _, ref := range xobjs.All() {
		d.Charge(1)
		st, ok := d.Resolve(ref).(*object.Stream)
		if !ok {
			continue
		}
		if num := object.RefNum(ref); num > 0 {
			if seen.objs[num] {
				continue
			}
			seen.objs[num] = true
		}
		switch sub, _ := d.ResolveName(st.Dict.Get("Subtype")); sub {
		case "Image":
			if !yield(extractImageSafely(d, st, object.RefNum(ref))) {
				return false
			}
		case "Form":
			if !collectImagesFrom(d, d.ResolveDict(st.Dict.Get("Resources")), seen, depth+1, yield) {
				return false
			}
		}
	}
	if walkXObjectsOnce && !holdsDirectStream(xobjs) {
		seen.dicts[xobjs] = true
	}
	return true
}

// walkXObjectsOnce is whether collectImagesFrom skips an /XObject dictionary
// it has walked to the end. It is a variable so that a test can walk them
// every time, as the oracle the memo must agree with.
var walkXObjectsOnce = true

// holdsDirectStream reports whether an /XObject dictionary has a stream
// written in it rather than referenced.
func holdsDirectStream(xobjs *object.Dictionary) bool {
	for _, v := range xobjs.All() {
		if _, ok := v.(*object.Stream); ok {
			return true
		}
	}
	return false
}

// extractImageHook, when set, runs at the start of each image's decode. It is
// how a test plants the fault the per-image recover exists for.
var extractImageHook func(num int)

// extractImageSafely is extractImage behind a recover: a panic while decoding
// one image becomes that image's Note, with Decoded false and the encoded
// bytes, and the walk goes on to the next image (audit 2026-09-22 C54).
//
// It is the boundary for exactly the decode. The walk's own yield — the
// caller's loop body — runs outside it, so a panic there is the caller's and
// propagates. And it is defence in depth: each crash extraction has had is
// also fixed where it happened, and a Note naming an internal error is a bug
// report, not an outcome.
func extractImageSafely(d core.View, st *object.Stream, num int) (img ExtractedImage) {
	defer func() {
		if r := recover(); r != nil {
			note := fmt.Sprintf("internal error while decoding the image, which was not decoded: %v", r)
			if core.IsAbort(r) {
				// The run's work budget ran out, or its context ended, during
				// this image: it was not decoded, and the walk stops after it.
				note = fmt.Sprintf("the image was not decoded: the extraction stopped: %v", d.Cancel.Cause())
			}
			img = ExtractedImage{
				ObjNum:  num,
				Encoded: st.Data,
				Note:    note,
			}
		}
	}()
	if extractImageHook != nil {
		extractImageHook(num)
	}
	return extractImage(d, st, num)
}

func extractImage(d core.View, st *object.Stream, num int) ExtractedImage {
	img := ExtractedImage{
		ObjNum:           num,
		Width:            object.Int(d.Resolve(st.Dict.Get("Width"))),
		Height:           object.Int(d.Resolve(st.Dict.Get("Height"))),
		BitsPerComponent: object.Int(d.Resolve(st.Dict.Get("BitsPerComponent"))),
		ColorSpace:       colorSpaceName(d, st.Dict.Get("ColorSpace")),
	}
	if b, _ := d.Resolve(st.Dict.Get("ImageMask")).(object.Boolean); bool(b) {
		img.ColorSpace = "ImageMask"
		img.BitsPerComponent = 1
	}
	filters := d.StreamFilters(st)
	if len(filters) > 0 {
		img.Filter = string(filters[len(filters)-1])
	}

	switch img.Filter {
	case "DCTDecode":
		// image/jpeg allocates the whole frame from the header's dimensions,
		// which are the file's to choose: a 65500×65500 header is sixteen
		// gigabytes of samples behind a few hundred bytes of data. The header is
		// read first and held to the budget.
		if cfg, err := jpeg.DecodeConfig(bytes.NewReader(st.Data)); err == nil {
			if err := d.Limits.CheckImage(int64(cfg.Width), int64(cfg.Height), int64(jpegComponents(cfg.ColorModel))); err != nil {
				refuseImage(d, &img, st, "DCTDecode", err)
				break
			}
		}
		if m, err := jpeg.Decode(bytes.NewReader(st.Data)); err == nil {
			m = applyJPEGDecode(m, jpegDecodeArray(d, st))
			masked, maskErr := applyImageMasks(d, st, m)
			img.Image, img.Decoded = masked, true
			noteMask(&img, maskErr)
		} else {
			img.Encoded, img.Note = st.Data, "JPEG decode failed: "+err.Error()
		}
	case "CCITTFaxDecode":
		encoded, params, r := ccittEncodedAndParams(d, st, img.Width, img.Height)
		if r != core.ReasonOK {
			img.Encoded = st.Data
			img.Note = "CCITTFaxDecode preceding filter chain could not be reversed (" + r.String() + "); the raw encoded bytes are provided"
			break
		}
		samples, err := ccitt.Decode(encoded, params)
		if errors.Is(err, ccitt.ErrBudget) {
			refuseImage(d, &img, st, "CCITTFaxDecode", d.Limits.ImageBudgetError("the fax data"))
			break
		}
		if err != nil {
			img.Encoded = st.Data
			img.Note = "CCITTFaxDecode failed: " + err.Error()
			break
		}
		renderBilevelSamples(d, st, &img, samples, "unsupported CCITT sample layout")
	case "JBIG2Decode":
		encoded, globals, r := jbig2EncodedAndGlobals(d, st)
		if r != core.ReasonOK {
			img.Encoded = st.Data
			img.Note = "JBIG2Decode preceding filter chain could not be reversed (" + r.String() + "); the raw encoded bytes are provided"
			break
		}
		samples, err := jbig2.Decode(globals, encoded, img.Width, img.Height, d.Limits.ImagePixelBound())
		if errors.Is(err, jbig2.ErrBudget) {
			refuseImage(d, &img, st, "JBIG2Decode", d.Limits.ImageBudgetError("the JBIG2 data"))
			break
		}
		if err != nil {
			img.Encoded = st.Data
			img.Note = "JBIG2Decode not decoded (" + err.Error() + "); the raw encoded bytes are provided"
			break
		}
		renderBilevelSamples(d, st, &img, samples, "unsupported JBIG2 sample layout")
	case "JPXDecode":
		m, err := decodeJPX(d.Limits, st.Data, object.Int(d.Resolve(st.Dict.Get("SMaskInData"))))
		if err != nil {
			refuseImage(d, &img, st, "JPXDecode", err)
			break
		}
		if m != nil {
			masked, maskErr := applyImageMasks(d, st, m)
			img.Image, img.Decoded = masked, true
			noteMask(&img, maskErr)
			break
		}
		img.Encoded = st.Data
		img.Note = "JPXDecode not decoded; raw bytes provided"
	default:
		// No filter, or a general-purpose filter chain (the ones core.ApplyFilter
		// reverses): reverse the chain to raw samples, which buildImage renders
		// through the colour space, bit depth, /Decode and masks (image masks keep
		// their own 1-bit stencil rendering). The geometry is held to the budget
		// before the samples are decoded, so an image that will be refused costs
		// no decode; buildImage checks again once it knows the component count.
		if err := d.Limits.CheckImage(int64(img.Width), int64(img.Height), 1); err != nil {
			refuseImage(d, &img, st, "image", err)
			break
		}
		samples, r := decodeImageSamples(d, st)
		if r != core.ReasonOK {
			img.Encoded = st.Data
			img.Note = "image data not decoded (" + r.String() + "); raw bytes provided"
			break
		}
		renderSamples(d, st, &img, samples, "unsupported sample layout (colour space "+img.ColorSpace+", "+strconv.Itoa(img.BitsPerComponent)+" bpc)")
	}
	return img
}

// refuseImage marks img as not decoded because a budget refused it: the encoded
// bytes, a Note carrying the budget's own message (which names the guard and
// whether the bound was the default or the caller's), and the trip on the run
// for a caller that reads one.
func refuseImage(d core.View, img *ExtractedImage, st *object.Stream, codec string, err error) {
	d.Note(core.GuardImagePixels, err.Error(), img.ObjNum)
	img.Encoded = st.Data
	img.Note = codec + " not decoded: " + err.Error() + "; the raw encoded bytes are provided"
}

// noteMask records on a decoded image that a mask was left out of it, and why.
func noteMask(img *ExtractedImage, maskErr error) {
	if maskErr != nil {
		img.Note = maskErr.Error()
	}
}

// jpegComponents is the number of components a decoded JPEG of the given colour
// model carries, for the sample budget.
func jpegComponents(m color.Model) int {
	switch m {
	case color.GrayModel, color.Gray16Model:
		return 1
	case color.CMYKModel:
		return 4
	}
	return 3
}

// decodeImageSamples reverses a sample stream's filter chain WITHOUT the run
// cache (unlike content streams, core.View.Content): image-sized sample data is used once,
// and retaining it in the cache for the whole run — or charging it against
// the shared content budget — would bloat memory and starve the small shared
// streams (tint functions, palettes) the cache exists for. The same 64MB
// per-stream bound applies.
//
// The Reason says why there are no samples when there are none: a stream that
// did not decode is not the same thing as one pdf0 declined to decode, and the
// caller says which in the image's Note.
func decodeImageSamples(d core.View, st *object.Stream) ([]byte, core.Reason) {
	return d.DecodeLimited(st)
}

// renderSamples turns decoded image samples into an image.Image, applying the
// same colour space, bit depth, /Decode, and mask handling regardless of which
// codec produced the samples. An /ImageMask goes through the stencil path;
// everything else through buildImage, which also composites the stencil /Mask and
// soft /SMask. It is used by the general-purpose branch.
func renderSamples(d core.View, st *object.Stream, img *ExtractedImage, samples []byte, unsupportedNote string) {
	if err := d.Limits.CheckImage(int64(img.Width), int64(img.Height), 1); err != nil {
		refuseImage(d, img, st, "image", err)
		return
	}
	var m image.Image
	var maskErr, err error
	if img.ColorSpace == "ImageMask" {
		var ok bool
		if m, ok = imageMaskToImage(d, st, samples, img.Width, img.Height); !ok {
			err = errUnsupportedLayout
		}
	} else {
		m, maskErr, err = buildImage(d, st, samples, img.Width, img.Height, img.BitsPerComponent)
	}
	var limit *core.LimitError
	switch {
	case err == nil:
		img.Image, img.Decoded = m, true
		noteMask(img, maskErr)
	case errors.As(err, &limit):
		refuseImage(d, img, st, "image", err)
	case errors.Is(err, errUnsupportedLayout):
		img.Encoded = samples
		img.Note = unsupportedNote
	default:
		// A colour space the resolver refused to follow: say why, since
		// "unsupported" alone would read as a missing feature.
		img.Encoded = samples
		img.Note = unsupportedNote + ": " + err.Error()
	}
}

// renderBilevelSamples renders the 1-bpp samples a CCITT/JBIG2 codec produced.
// The common case (a plain DeviceGray image with no /Decode) keeps the fast,
// byte- and type-identical DeviceGray path. Only when the image is an /ImageMask,
// or carries a /Decode that inverts polarity, does it route through the shared
// mask/decode-aware path — which the codec branches previously bypassed, so an
// image mask rendered as an opaque raster and a /Decode [1 0] was ignored
// (audit C30).
func renderBilevelSamples(d core.View, st *object.Stream, img *ExtractedImage, samples []byte, unsupportedNote string) {
	if img.ColorSpace == "ImageMask" || d.Resolve(st.Dict.Get("Decode")) != nil {
		renderSamples(d, st, img, samples, unsupportedNote)
		return
	}
	// The codec's output was held to the budget in its own terms (columns ×
	// rows, the JBIG2 page); what is allocated here is the dictionary's
	// geometry, which is checked as such.
	if err := d.Limits.CheckImage(int64(img.Width), int64(img.Height), 1); err != nil {
		refuseImage(d, img, st, "image", err)
		return
	}
	if m, ok := samplesToImage(samples, img.Width, img.Height, 1, "DeviceGray"); ok {
		masked, maskErr := applyImageMasks(d, st, m)
		img.Image, img.Decoded = masked, true
		noteMask(img, maskErr)
	} else {
		img.Encoded = samples
		img.Note = unsupportedNote
	}
}

// ccittEncodedAndParams returns the CCITT-encoded bytes for an image XObject —
// reversing any general-purpose filters (Flate, LZW, ASCIIHex, ASCII85,
// RunLength) that precede the CCITTFaxDecode codec in the filter chain —
// together with the /DecodeParms that steer the fax decoder, and the Reason
// when a preceding filter cannot be reversed (a declined one is recorded by
// the producer).
func ccittEncodedAndParams(d core.View, st *object.Stream, width, height int) (encoded []byte, params ccitt.Params, r core.Reason) {
	filters := d.StreamFilters(st)
	if len(filters) == 0 {
		return nil, params, core.ReasonMalformed
	}
	last := len(filters) - 1
	encoded, stages, r := d.DecodeStages(st, last)
	if r != core.ReasonOK {
		return nil, params, r
	}
	var cp *object.Dictionary
	if last < len(stages) {
		cp = stages[last]
	}
	k, columns, rows, byteAlign := 0, 1728, height, false
	if cp != nil {
		if v, kOK := d.Resolve(cp.Get("K")).(object.Integer); kOK {
			k = int(v)
		}
		if v, cOK := d.Resolve(cp.Get("Columns")).(object.Integer); cOK {
			columns = int(v)
		}
		if v, rOK := d.Resolve(cp.Get("Rows")).(object.Integer); rOK && int(v) > 0 {
			rows = int(v)
		}
		if b, aOK := d.Resolve(cp.Get("EncodedByteAlign")).(object.Boolean); aOK {
			byteAlign = bool(b)
		}
	}
	if columns <= 0 {
		columns = width
	}
	return encoded, ccitt.NewParams(k, columns, rows, byteAlign, d.Limits.ImagePixelBound()), core.ReasonOK
}

// jbig2EncodedAndGlobals returns the JBIG2-encoded bytes for an image XObject
// (reversing any general-purpose filters that precede JBIG2Decode) and the
// decoded /JBIG2Globals shared-segment stream when present, and the Reason
// when a preceding filter cannot be reversed.
func jbig2EncodedAndGlobals(d core.View, st *object.Stream) (encoded, globals []byte, r core.Reason) {
	filters := d.StreamFilters(st)
	if len(filters) == 0 {
		return nil, nil, core.ReasonMalformed
	}
	last := len(filters) - 1
	encoded, stages, r := d.DecodeStages(st, last)
	if r != core.ReasonOK {
		return nil, nil, r
	}
	if last < len(stages) && stages[last] != nil {
		if gs, ok := d.Resolve(stages[last].Get("JBIG2Globals")).(*object.Stream); ok {
			if data, gr := d.Decode(gs); gr == core.ReasonOK {
				globals = data
			}
		}
	}
	return encoded, globals, core.ReasonOK
}

// samplesToImage builds an image from decoded PDF sample bytes for the common
// grayscale and RGB layouts. Rows are byte-aligned, as PDF requires.
func samplesToImage(data []byte, w, h, bpc int, cs string) (image.Image, bool) {
	if w <= 0 || h <= 0 {
		return nil, false
	}
	gray := cs == "DeviceGray" || cs == "CalGray" || cs == "G"
	mask := cs == "ImageMask"
	rgb := cs == "DeviceRGB" || cs == "CalRGB" || cs == "RGB"

	switch {
	case (gray || mask) && bpc == 1:
		if !sampleDataFits(data, w, h, 1, 1) {
			return nil, false
		}
		stride := (w + 7) / 8
		im := image.NewGray(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			row := data[y*stride:]
			for x := 0; x < w; x++ {
				bit := (row[x/8] >> (7 - uint(x%8))) & 1
				// For an image mask a 1 marks the area to paint; render 1 as black.
				v := byte(0)
				if (mask && bit == 0) || (!mask && bit == 1) {
					v = 255
				}
				im.SetGray(x, y, color.Gray{Y: v})
			}
		}
		return im, true
	case gray && bpc == 8:
		if !sampleDataFits(data, w, h, 1, 8) {
			return nil, false
		}
		im := image.NewGray(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			copy(im.Pix[y*im.Stride:], data[y*w:y*w+w])
		}
		return im, true
	case rgb && bpc == 8:
		if !sampleDataFits(data, w, h, 3, 8) {
			return nil, false
		}
		im := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			src := data[y*w*3:]
			for x := 0; x < w; x++ {
				im.SetRGBA(x, y, color.RGBA{R: src[x*3], G: src[x*3+1], B: src[x*3+2], A: 255})
			}
		}
		return im, true
	}
	return nil, false
}

// colorSpaceName returns a best-effort colour space name: a direct name, or the
// leading name of an array space (e.g. ICCBased, Indexed).
func colorSpaceName(d core.View, obj object.Object) string {
	switch cs := d.Resolve(obj).(type) {
	case object.Name:
		return string(cs)
	case object.Array:
		if len(cs) > 0 {
			if n, ok := d.Resolve(cs[0]).(object.Name); ok {
				return string(n)
			}
		}
	}
	return ""
}

// imageMaskToImage renders a 1-bit stencil mask (/ImageMask true): samples select
// where the fill colour would paint. It is rendered as black where painted, white
// elsewhere; /Decode [1 0] inverts which bit paints.
func imageMaskToImage(d core.View, st *object.Stream, data []byte, w, h int) (image.Image, bool) {
	if w <= 0 || h <= 0 || !sampleDataFits(data, w, h, 1, 1) {
		return nil, false
	}
	paintBit := byte(0) // default /Decode [0 1]: a 0 sample paints
	if arr, ok := d.Resolve(st.Dict.Get("Decode")).(object.Array); ok && len(arr) == 2 && object.Float(d.Resolve(arr[0])) == 1 {
		paintBit = 1
	}
	stride := (w + 7) / 8
	im := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		row := data[y*stride:]
		for x := 0; x < w; x++ {
			bit := (row[x/8] >> (7 - uint(x%8))) & 1
			v := byte(255)
			if bit == paintBit {
				v = 0 // painted -> black
			}
			im.SetGray(x, y, color.Gray{Y: v})
		}
	}
	return im, true
}
