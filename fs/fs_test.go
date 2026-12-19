package fs_test

import (
	"errors"
	"io"
	"testing"
	"testing/fstest"

	"github.com/azuradara/bobr"
	"github.com/azuradara/bobr/fs"
)

func TestFetch(t *testing.T) {
	s := fs.New(fstest.MapFS{"a/app.js": {Data: []byte("run()")}, "a/b/c.txt": {Data: []byte("x")}})

	obj, err := s.Fetch(t.Context(), "/a/app.js")
	if err != nil {
		t.Fatal(err)
	}

	b, _ := io.ReadAll(obj.Body)
	if string(b) != "run()" || obj.Size != 5 ||
		obj.ContentType != "text/javascript; charset=utf-8" {
		t.Errorf("%q %d %q", b, obj.Size, obj.ContentType)
	}

	for _, key := range []string{"/a/missing.js", "/a/b", "/../a/app.js"} {
		if _, err := s.Fetch(t.Context(), key); !errors.Is(err, bobr.ErrNotFound) {
			t.Errorf("%s: %v", key, err)
		}
	}
}
