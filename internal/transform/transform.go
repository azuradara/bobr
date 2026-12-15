package transform

import (
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"

	"github.com/h2non/bimg"
)

type Crop int

const (
	CropNone Crop = iota
	CropCenter
	CropTop
	CropBottom
	CropLeft
	CropRight
	CropRegion
)

const maxSize = 5760

type Point struct {
	X, Y float64
}

type Rect struct {
	Left, Top, Width, Height int
}

type Params struct {
	Width   int
	Height  int
	Crop    Crop
	Focal   *Point
	Region  *Rect
	Pad     *bimg.Color
	Format  string
	Quality int
}

func ParseParams(query url.Values) Params {
	var p Params

	p.Width = min(number(query, "width"), maxSize)
	p.Height = min(number(query, "height"), maxSize)

	switch strings.ToLower(query.Get("crop")) {
	case "center":
		p.Crop = CropCenter
	case "top":
		p.Crop = CropTop
	case "bottom":
		p.Crop = CropBottom
	case "left":
		p.Crop = CropLeft
	case "right":
		p.Crop = CropRight
	case "region":
		r := Rect{
			number(query, "crop_left"), number(query, "crop_top"),
			number(query, "crop_width"), number(query, "crop_height"),
		}
		if r.Width > 0 && r.Height > 0 {
			p.Crop, p.Region = CropRegion, &r
		}
	default:
		p.Crop = CropNone
	}

	p.Focal = parseFocal(query.Get("focal"))
	p.Pad = parseColor(query.Get("pad_color"))

	if f := strings.ToLower(query.Get("format")); f == "jpg" || f == "pjpg" {
		p.Format = f
	}

	if q := number(query, "quality"); q >= 10 && q <= 90 {
		p.Quality = q
	}

	return p
}

func number(query url.Values, key string) int {
	n, err := strconv.Atoi(query.Get(key))
	if err != nil || n < 0 {
		return 0
	}

	return n
}

func parseColor(v string) *bimg.Color {
	if len(v) == 3 {
		v = string([]byte{v[0], v[0], v[1], v[1], v[2], v[2]})
	}

	n, err := strconv.ParseUint(v, 16, 32)
	if len(v) != 6 || err != nil {
		return nil
	}

	return &bimg.Color{R: uint8(n >> 16), G: uint8(n >> 8), B: uint8(n)}
}

func parseFocal(v string) *Point {
	x, y, ok := strings.Cut(v, ",")
	if !ok {
		return nil
	}

	fx, errX := strconv.ParseFloat(x, 64)
	fy, errY := strconv.ParseFloat(y, 64)
	if errX != nil || errY != nil || fx < 0 || fx > 100 || fy < 0 || fy > 100 {
		return nil
	}

	return &Point{fx, fy}
}

func (p Params) Empty() bool {
	return p.Width == 0 && p.Height == 0 && p.Region == nil && p.Format == "" && p.Quality == 0
}

func (p Params) CacheKey() string {
	if p.Empty() {
		return ""
	}

	var sb strings.Builder

	sb.WriteString("_t")

	if p.Width > 0 {
		sb.WriteString("w")
		sb.WriteString(strconv.Itoa(p.Width))
	}

	if p.Height > 0 {
		sb.WriteString("h")
		sb.WriteString(strconv.Itoa(p.Height))
	}

	if p.Crop != CropNone {
		sb.WriteString("c")
		sb.WriteString(strconv.Itoa(int(p.Crop)))
	}

	if p.focused() {
		sb.WriteString("f")
		sb.WriteString(strconv.FormatFloat(p.Focal.X, 'f', -1, 64))
		sb.WriteString(",")
		sb.WriteString(strconv.FormatFloat(p.Focal.Y, 'f', -1, 64))
	}

	if r := p.Region; r != nil {
		fmt.Fprintf(&sb, "r%d,%d,%d,%d", r.Left, r.Top, r.Width, r.Height)
	}

	if p.padded() {
		fmt.Fprintf(&sb, "p%02x%02x%02x", p.Pad.R, p.Pad.G, p.Pad.B)
	}

	if p.Format != "" {
		sb.WriteString(p.Format)
	}

	if p.Quality > 0 {
		sb.WriteString("q")
		sb.WriteString(strconv.Itoa(p.Quality))
	}

	return sb.String()
}

func (p Params) padded() bool {
	return p.Pad != nil && p.Crop == CropNone && p.Width > 0 && p.Height > 0
}

func (p Params) focused() bool {
	return p.Crop == CropCenter && p.Focal != nil && p.Width > 0 && p.Height > 0
}

func IsImage(contentType string) bool {
	return strings.HasPrefix(contentType, "image/")
}

func Format(accept string) bimg.ImageType {
	switch {
	case strings.Contains(accept, "image/avif"):
		return bimg.AVIF
	case strings.Contains(accept, "image/webp"):
		return bimg.WEBP
	default:
		return bimg.JPEG
	}
}

func Apply(data []byte, p Params, format bimg.ImageType, lossless bool) ([]byte, string, error) {
	imageType := bimg.DetermineImageType(data)

	switch imageType {
	case bimg.JPEG, bimg.HEIF, bimg.AVIF:
	case bimg.PNG, bimg.WEBP:
		if IsAnimated(data) {
			return data, getContentType(data, imageType), nil
		}
	default:
		return data, getContentType(data, imageType), nil
	}

	img := bimg.NewImage(data)

	meta, err := img.Metadata()
	if err != nil {
		return nil, "", err
	}

	forced := p.Format != "" && format != bimg.AVIF && format != bimg.WEBP &&
		(imageType == bimg.PNG || imageType == bimg.JPEG)
	if forced {
		format = bimg.JPEG
	} else if format == bimg.JPEG && meta.Alpha {
		format = bimg.PNG
	}

	if (format == bimg.UNKNOWN || format == imageType) && p.Empty() {
		return data, getContentType(data, imageType), nil
	}

	opts := bimg.Options{
		Quality:       84,
		StripMetadata: true,
		Interlace:     true,
		NoAutoRotate:  false,
		Interpolator:  bimg.Bicubic,
	}

	opts.Type = format
	switch format {
	case bimg.WEBP:
		opts.Lossless = lossless
	case bimg.AVIF:
		opts.Quality = 60
		opts.Speed = 7
	case bimg.JPEG:
		opts.Interlace = p.Format != "jpg"
		if meta.Alpha {
			opts.Background = bimg.Color{R: 255, G: 255, B: 255}
			if p.Pad != nil {
				opts.Background = *p.Pad
			}
		}
	}

	if p.Quality > 0 {
		opts.Quality = p.Quality
	}

	w, h := meta.Size.Width, meta.Size.Height
	if meta.Orientation >= 5 {
		w, h = h, w
	}

	switch {
	case p.Region != nil:
		regionCrop(&opts, w, h, p)
	case p.focused():
		focalCrop(&opts, w, h, p)
	case p.Crop != CropNone && p.Width > 0 && p.Height > 0:
		opts.Width = min(p.Width, w)
		opts.Height = min(p.Height, h)
		opts.Crop = true
		opts.Gravity = cropToGravity(p.Crop)
	case p.Width > 0 || p.Height > 0:
		opts.Width, opts.Height = fitDimensions(w, h, p.Width, p.Height)
		if p.padded() {
			f := math.Max(1, math.Min(float64(p.Width)/float64(w), float64(p.Height)/float64(h)))
			opts.Width = int(math.Round(float64(p.Width) / f))
			opts.Height = int(math.Round(float64(p.Height) / f))
			opts.Embed = true
			opts.Extend = bimg.ExtendBackground
			opts.Background = *p.Pad
		}
	}

	result, err := img.Process(opts)
	if err != nil {
		return nil, "", err
	}

	return result, getContentType(result, bimg.DetermineImageType(result)), nil
}

func IsAnimated(data []byte) bool {
	if len(data) < 12 {
		return false
	}

	if string(data[:3]) == "GIF" {
		return true
	}

	if string(data[8:12]) == "WEBP" {
		if len(data) >= 21 && string(data[12:16]) == "VP8X" {
			flags := data[20]
			if flags&0x02 != 0 {
				return true
			}
		}
	}

	if string(data[1:4]) == "PNG" {
		offset := 8
		for offset+8 < len(data) {
			chunkDataLen := int(
				uint32(
					data[offset],
				)<<24 | uint32(
					data[offset+1],
				)<<16 | uint32(
					data[offset+2],
				)<<8 | uint32(
					data[offset+3],
				),
			)
			chunkType := string(data[offset+4 : offset+8])

			if chunkType == "acTL" {
				return true
			}

			if chunkType == "IEND" {
				break
			}

			offset += chunkDataLen + 12
		}
	}

	return false
}

func Optimize(data []byte) ([]byte, string, error) {
	return Apply(data, Params{}, bimg.WEBP, false)
}

func cropToGravity(c Crop) bimg.Gravity {
	switch c {
	case CropCenter:
		return bimg.GravityCentre
	case CropTop:
		return bimg.GravityNorth
	case CropBottom:
		return bimg.GravitySouth
	case CropLeft:
		return bimg.GravityWest
	case CropRight:
		return bimg.GravityEast
	default:
		return bimg.GravityCentre
	}
}

func focalCrop(o *bimg.Options, w, h int, p Params) {
	scale := math.Max(float64(p.Width)/float64(w), float64(p.Height)/float64(h))
	outW, outH := p.Width, p.Height

	if scale > 1 {
		outW = int(math.Round(float64(p.Width) / scale))
		outH = int(math.Round(float64(p.Height) / scale))
		scale = 1
	}

	o.Width = int(math.Round(float64(w) * scale))
	o.Height = int(math.Round(float64(h) * scale))
	o.AreaWidth = min(outW, o.Width)
	o.AreaHeight = min(outH, o.Height)
	o.Left = clamp(
		int(math.Round(p.Focal.X/100*float64(o.Width)))-o.AreaWidth/2,
		o.Width-o.AreaWidth,
	)
	o.Top = clamp(
		int(math.Round(p.Focal.Y/100*float64(o.Height)))-o.AreaHeight/2,
		o.Height-o.AreaHeight,
	)
}

func regionCrop(o *bimg.Options, w, h int, p Params) {
	r := *p.Region
	r.Left, r.Top = min(r.Left, w-1), min(r.Top, h-1)
	r.Width, r.Height = min(r.Width, w-r.Left), min(r.Height, h-r.Top)

	scale := 1.0
	if p.Width > 0 {
		scale = float64(p.Width) / float64(r.Width)
	}

	if p.Height > 0 {
		scale = math.Min(scale, float64(p.Height)/float64(r.Height))
		if p.Width == 0 {
			scale = float64(p.Height) / float64(r.Height)
		}
	}

	scale = math.Min(scale, 1)
	px := func(v int) int { return int(math.Round(float64(v) * scale)) }

	o.Width, o.Height = px(w), px(h)
	o.Left, o.Top = px(r.Left), px(r.Top)
	o.AreaWidth = max(1, min(px(r.Width), o.Width-o.Left))
	o.AreaHeight = max(1, min(px(r.Height), o.Height-o.Top))
}

func clamp(v, hi int) int {
	return max(0, min(v, hi))
}

func fitDimensions(origW, origH, targetW, targetH int) (int, int) {
	if targetW == 0 && targetH == 0 {
		return origW, origH
	}

	if targetW > 0 {
		targetW = min(targetW, origW)
	}

	if targetH > 0 {
		targetH = min(targetH, origH)
	}

	aspectRatio := float64(origW) / float64(origH)

	if targetW > 0 && targetH > 0 {
		targetAspect := float64(targetW) / float64(targetH)
		if aspectRatio > targetAspect {
			return targetW, int(float64(targetW) / aspectRatio)
		}

		return int(float64(targetH) * aspectRatio), targetH
	}

	if targetW > 0 {
		return targetW, int(float64(targetW) / aspectRatio)
	}

	return int(float64(targetH) * aspectRatio), targetH
}
