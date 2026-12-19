package fs

import (
	"bytes"
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"mime"
	"path"
	"strings"

	"github.com/azuradara/bobr"
)

type Source struct{ fsys iofs.FS }

func New(fsys iofs.FS) *Source {
	return &Source{fsys}
}

func (s *Source) Fetch(_ context.Context, key string) (*bobr.Object, error) {
	name := strings.TrimLeft(key, "/")
	f, err := s.fsys.Open(name)
	if errors.Is(err, iofs.ErrNotExist) || errors.Is(err, iofs.ErrInvalid) {
		return nil, bobr.ErrNotFound
	}

	if err != nil {
		return nil, err
	}

	info, err := f.Stat()
	if err == nil && info.IsDir() {
		err = bobr.ErrNotFound
	}

	var body io.ReadSeekCloser
	if err == nil {
		body, err = seekable(f)
	}

	if err != nil {
		_ = f.Close()

		return nil, err
	}

	return &bobr.Object{
		Body:         body,
		Size:         info.Size(),
		ContentType:  mime.TypeByExtension(path.Ext(name)),
		LastModified: info.ModTime(),
	}, nil
}

func seekable(f iofs.File) (io.ReadSeekCloser, error) {
	if s, ok := f.(io.ReadSeekCloser); ok {
		return s, nil
	}

	b, err := io.ReadAll(f)
	_ = f.Close()

	return struct {
		*bytes.Reader
		io.Closer
	}{bytes.NewReader(b), io.NopCloser(nil)}, err
}
