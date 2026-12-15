package transform

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"net/url"
	"testing"

	"github.com/h2non/bimg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func apply(t *testing.T, src []byte, query string, format bimg.ImageType) (image.Image, string) {
	t.Helper()

	q, err := url.ParseQuery(query)
	require.NoError(t, err)

	out, ct, err := Apply(src, ParseParams(q), format, false)
	require.NoError(t, err)

	img, _, err := image.Decode(bytes.NewReader(out))
	require.NoError(t, err)

	return img, ct
}

func rgb(img image.Image, x, y int) [3]uint32 {
	r, g, b, _ := img.At(x, y).RGBA()

	return [3]uint32{r >> 8, g >> 8, b >> 8}
}

func TestParseParams_Options(t *testing.T) {
	q, _ := url.ParseQuery(
		"width=9000&height=100&crop=region&crop_left=1&crop_top=2&crop_width=3&crop_height=4" +
			"&pad_color=f0a&format=PJPG&quality=50",
	)
	p := ParseParams(q)

	assert.Equal(t, 5760, p.Width)
	assert.Equal(t, &Rect{1, 2, 3, 4}, p.Region)
	assert.Equal(t, &bimg.Color{R: 255, G: 0, B: 170}, p.Pad)
	assert.Equal(t, "_tw5760h100c6r1,2,3,4pff00aapjpgq50", p.CacheKey())

	q, _ = url.ParseQuery("format=jpg&pad_color=00f")
	assert.Equal(t, "_tp0000ffjpg", ParseParams(q).CacheKey())

	q, _ = url.ParseQuery("crop=region&crop_width=0&pad_color=red&format=webp&quality=95")
	p = ParseParams(q)
	assert.True(t, p.Empty())
	assert.Nil(t, p.Pad)
}

func TestApply_RegionCrop(t *testing.T) {
	img, _ := apply(
		t,
		halves(t, 400, 100),
		"crop=region&crop_left=250&crop_top=0&crop_width=100&crop_height=100",
		bimg.PNG,
	)
	assert.Equal(t, image.Rect(0, 0, 100, 100), img.Bounds())
	assert.Equal(t, [3]uint32{0, 0, 255}, rgb(img, 50, 50))

	img, _ = apply(t, halves(t, 400, 100),
		"width=50&crop=region&crop_left=150&crop_top=0&crop_width=100&crop_height=100", bimg.PNG)
	assert.Equal(t, image.Rect(0, 0, 50, 50), img.Bounds())
	assert.Equal(t, [3]uint32{255, 0, 0}, rgb(img, 5, 25))
	assert.Equal(t, [3]uint32{0, 0, 255}, rgb(img, 45, 25))
}

func TestApply_PadColor(t *testing.T) {
	img, _ := apply(t, halves(t, 400, 100), "width=200&height=200&pad_color=00ff00", bimg.PNG)
	assert.Equal(t, image.Rect(0, 0, 200, 200), img.Bounds())
	assert.Equal(t, [3]uint32{0, 255, 0}, rgb(img, 100, 5))
	assert.Equal(t, [3]uint32{255, 0, 0}, rgb(img, 50, 100))

	img, _ = apply(t, halves(t, 400, 100), "width=800&height=800&pad_color=00ff00", bimg.PNG)
	assert.Equal(t, image.Rect(0, 0, 400, 400), img.Bounds())
	assert.Equal(t, [3]uint32{0, 255, 0}, rgb(img, 200, 10))
	assert.Equal(t, [3]uint32{0, 0, 255}, rgb(img, 300, 200))
}

func TestApply_NeverEnlarges(t *testing.T) {
	img, _ := apply(t, halves(t, 400, 100), "width=800", bimg.PNG)
	assert.Equal(t, image.Rect(0, 0, 400, 100), img.Bounds())

	img, _ = apply(t, halves(t, 400, 100), "width=800&height=800&crop=center", bimg.PNG)
	assert.Equal(t, image.Rect(0, 0, 400, 100), img.Bounds())
}

func TestApply_Format(t *testing.T) {
	src := halves(t, 400, 100)

	_, ct := apply(t, src, "width=100&format=jpg", bimg.JPEG)
	assert.Equal(t, "image/jpeg", ct)

	q, _ := url.ParseQuery("width=100&format=pjpg")
	_, ct, err := Apply(src, ParseParams(q), bimg.AVIF, false)
	require.NoError(t, err)
	assert.Equal(t, "image/avif", ct)

	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 64, 64)), nil))

	q, _ = url.ParseQuery("format=pjpg")
	out, _, err := Apply(buf.Bytes(), ParseParams(q), bimg.UNKNOWN, false)
	require.NoError(t, err)
	assert.True(t, bytes.Contains(out, []byte{0xff, 0xc2}))

	q, _ = url.ParseQuery("format=jpg")
	out, _, err = Apply(buf.Bytes(), ParseParams(q), bimg.UNKNOWN, false)
	require.NoError(t, err)
	assert.False(t, bytes.Contains(out, []byte{0xff, 0xc2}))
}

func TestApply_TransparentToJPEG(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 50, 50))
	for i := range src.Pix {
		src.Pix[i] = 0
	}

	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, src))

	img, ct := apply(t, buf.Bytes(), "format=jpg&pad_color=0000ff", bimg.JPEG)
	assert.Equal(t, "image/jpeg", ct)
	assert.InDelta(t, 255, rgb(img, 25, 25)[2], 8)
}
