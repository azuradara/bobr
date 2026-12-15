package server

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/azuradara/bobr"
	"github.com/azuradara/bobr/internal/config"
	"github.com/h2non/bimg"
	"github.com/stretchr/testify/assert"
)

func acceptHandler(t *testing.T, body []byte, contentType string, optimize bool) *bobr.Handler {
	t.Helper()

	tmpDir, _ := os.MkdirTemp("", "bobr-accept-test")
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	c, err := bobr.OpenCache(bobr.CacheConfig{
		Dir:     tmpDir + "/blob",
		DbDir:   tmpDir + "/db",
		MaxSize: "10MB",
	})
	assert.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	hs := NewHosts(map[string]config.HostConfig{
		"example.com": {
			Transforms: bobr.Transforms{Optimize: optimize, Resize: true},
			Origins:    []config.OriginConfig{{Name: "img"}},
		},
	})
	hs.drivers["img"] = &staticDriver{body: body, contentType: contentType}

	return bobr.New(c, hs.Resolve, 4*time.Hour)
}

func TestHandler_FormatByAccept(t *testing.T) {
	var buf bytes.Buffer
	assert.NoError(t, jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 40, 30)), nil))

	heic, err := bimg.NewImage(buf.Bytes()).Convert(bimg.HEIF)
	assert.NoError(t, err)

	var opaque, clear bytes.Buffer
	assert.NoError(t, png.Encode(&opaque, image.NewGray(image.Rect(0, 0, 40, 30))))
	assert.NoError(t, png.Encode(&clear, image.NewNRGBA(image.Rect(0, 0, 40, 30))))

	jpg := acceptHandler(t, buf.Bytes(), "image/jpeg", true)
	op := acceptHandler(t, opaque.Bytes(), "image/png", true)
	cl := acceptHandler(t, clear.Bytes(), "image/png", true)
	plain := acceptHandler(t, opaque.Bytes(), "image/png", false)
	hc := acceptHandler(t, heic, "image/heic", true)

	for _, tc := range []struct {
		h                 *bobr.Handler
		accept, url, want string
	}{
		{jpg, "image/avif,image/webp,*/*", "/a.jpg", "image/avif"},
		{jpg, "image/webp,*/*", "/a.jpg", "image/webp"},
		{jpg, "*/*", "/a.jpg", "image/jpeg"},
		{jpg, "image/webp,*/*", "/a.jpg?width=20", "image/webp"},
		{jpg, "*/*", "/a.jpg?width=20", "image/jpeg"},
		{jpg, "image/avif,*/*", "/a.jpg?width=20", "image/avif"},
		{hc, "*/*", "/a.heic", "image/jpeg"},
		{hc, "image/webp,*/*", "/a.heic", "image/webp"},
		{hc, "image/avif,*/*", "/a.heic?width=20", "image/avif"},
		{op, "*/*", "/a.png", "image/jpeg"},
		{op, "*/*", "/a.png?width=20", "image/jpeg"},
		{cl, "*/*", "/a.png", "image/png"},
		{cl, "image/webp,*/*", "/a.png", "image/webp"},
		{plain, "image/avif,*/*", "/a.png?width=20", "image/png"},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://example.com"+tc.url, nil)
		req.Header.Set("Accept", tc.accept)
		w := httptest.NewRecorder()
		tc.h.ServeHTTP(w, req)

		assert.Equal(t, tc.want, w.Header().Get("Content-Type"), tc.accept+" "+tc.url)
		assert.Equal(t, tc.h != plain, w.Header().Get("Vary") == "Accept")
	}
}
