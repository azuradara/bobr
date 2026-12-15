package server

import (
	"bytes"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/azuradara/bobr/internal/cache"
	"github.com/azuradara/bobr/internal/config"
	"github.com/stretchr/testify/assert"
)

func TestHandler_WebpOnlyWhenAccepted(t *testing.T) {
	var buf bytes.Buffer
	assert.NoError(t, jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 40, 30)), nil))

	tmpDir, _ := os.MkdirTemp("", "bobr-accept-test")
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	c, err := cache.New(
		config.CacheConfig{Dir: tmpDir + "/blob", DbDir: tmpDir + "/db", MaxSize: "10MB"},
	)
	assert.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	h := NewHandler(c, map[string]config.HostConfig{
		"example.com": {
			Transforms: config.TransformsConfig{Optimize: true, Resize: true},
			Origins:    []config.OriginConfig{{Name: "img"}},
		},
	}, 14400)
	h.driverCache["img"] = &staticDriver{body: buf.Bytes(), contentType: "image/jpeg"}

	for _, tc := range []struct{ accept, url, want string }{
		{"image/avif,image/webp,*/*", "/a.jpg", "image/webp"},
		{"*/*", "/a.jpg", "image/jpeg"},
		{"*/*", "/a.jpg?width=20", "image/jpeg"},
		{"image/webp,*/*", "/a.jpg?width=20", "image/webp"},
		{"*/*", "/a.jpg?width=20", "image/jpeg"},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://example.com"+tc.url, nil)
		req.Header.Set("Accept", tc.accept)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		assert.Equal(t, tc.want, w.Header().Get("Content-Type"), tc.accept+" "+tc.url)
		assert.Equal(t, "Accept", w.Header().Get("Vary"))
	}
}
