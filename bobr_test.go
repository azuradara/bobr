package bobr_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/azuradara/bobr"
)

type files map[string]string

func (f files) Fetch(_ context.Context, key string) (*bobr.Object, error) {
	b, ok := f[key]
	if !ok {
		return nil, bobr.ErrNotFound
	}

	return &bobr.Object{
		Body:        nopCloser{bytes.NewReader([]byte(b))},
		Size:        int64(len(b)),
		ContentType: "text/plain",
	}, nil
}

type nopCloser struct{ *bytes.Reader }

func (nopCloser) Close() error { return nil }

func TestCustomResolver(t *testing.T) {
	dir := t.TempDir()
	c, err := bobr.OpenCache(
		bobr.CacheConfig{Dir: dir + "/blob", DbDir: dir + "/db", MaxSize: "10MB"},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	shops := map[string]bobr.Source{
		"acme.test":   files{"/a/logo.txt": "acme"},
		"globex.test": files{"/b/logo.txt": "globex"},
	}
	h := bobr.New(c, func(r *http.Request) (bobr.Route, bool) {
		src, ok := shops[r.Host]
		name, found := strings.CutPrefix(r.URL.Path, "/files/")

		return bobr.Route{Sources: []bobr.Source{src}, Path: "/" + name}, ok && found
	}, time.Hour)

	for _, tc := range []struct {
		url, body string
		code      int
	}{
		{"http://acme.test/files/a/logo.txt", "acme", 200},
		{"http://globex.test/files/a/logo.txt", "", 404},
		{"http://acme.test/other/a/logo.txt", "", 404},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.url, nil))
		if w.Code != tc.code || (tc.body != "" && w.Body.String() != tc.body) {
			t.Errorf("%s: %d %q", tc.url, w.Code, w.Body.String())
		}

		if tc.code == 200 && w.Header().Get("Cache-Control") != "public, max-age=3600" {
			t.Errorf("cache control: %q", w.Header().Get("Cache-Control"))
		}
	}
}

func TestCacheOff(t *testing.T) {
	dir := t.TempDir()
	c, err := bobr.OpenCache(
		bobr.CacheConfig{Dir: dir + "/blob", DbDir: dir + "/db", MaxSize: "10MB"},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	src := files{"/app.js": "one"}
	h := bobr.New(c, func(r *http.Request) (bobr.Route, bool) {
		return bobr.Route{Sources: []bobr.Source{src}, Path: r.URL.Path, Cache: bobr.CacheOff}, true
	}, time.Hour)

	for _, want := range []string{"one", "two"} {
		src["/app.js"] = want
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://acme.test/app.js", nil))
		time.Sleep(50 * time.Millisecond)
		if w.Body.String() != want || w.Header().Get("X-Cache") != "MISS" {
			t.Errorf("%q %q", w.Body.String(), w.Header().Get("X-Cache"))
		}
	}
}
