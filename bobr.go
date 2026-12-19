package bobr

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/azuradara/bobr/internal/cache"
)

var ErrNotFound = errors.New("not found")

type Object struct {
	Body         io.ReadSeekCloser
	Size         int64
	ContentType  string
	ETag         string
	LastModified time.Time
}

type Source interface {
	Fetch(ctx context.Context, key string) (*Object, error)
}

type Transforms struct {
	Optimize      bool           `yaml:"optimize"`
	Lossless      bool           `yaml:"lossless"`
	Resize        bool           `yaml:"resize"`
	ResizePresets map[string]int `yaml:"resize_presets"`
}

type CacheMode int

const (
	CacheDisk CacheMode = iota
	CacheOff
)

type Route struct {
	Sources    []Source
	Path       string
	Transforms Transforms
	Bustable   bool
	Cache      CacheMode
}

type Resolver func(*http.Request) (Route, bool)

type CacheConfig struct {
	Dir           string `yaml:"dir"`
	DbDir         string `yaml:"db_dir"`
	MaxSize       string `yaml:"max_size"`
	MaxObjectSize string `yaml:"max_object_size"`
}

type Cache struct{ c *cache.Cache }

func OpenCache(cfg CacheConfig) (*Cache, error) {
	c, err := cache.New(cache.Config(cfg))
	if err != nil {
		return nil, err
	}

	return &Cache{c}, nil
}

func (c *Cache) Purge(prefix string) (int, error) {
	return c.c.Purge(prefix)
}

func (c *Cache) Close() error {
	return c.c.Close()
}
