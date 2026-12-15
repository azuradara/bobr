package bobr

import (
	"time"

	"github.com/azuradara/bobr/internal/cache"
	"github.com/azuradara/bobr/internal/config"
	"github.com/azuradara/bobr/internal/server"
	"github.com/azuradara/bobr/internal/storage"
)

type (
	Object      = storage.Object
	Source      = storage.Driver
	Route       = server.Route
	Resolver    = server.Resolver
	Handler     = server.Handler
	Cache       = cache.Cache
	CacheConfig = config.CacheConfig
	Transforms  = config.TransformsConfig
)

var ErrNotFound = storage.ErrNotFound

func New(c *Cache, resolve Resolver, maxAge time.Duration) *Handler {
	return server.NewHandler(c, resolve, int(maxAge.Seconds()))
}

func OpenCache(cfg CacheConfig) (*Cache, error) {
	return cache.New(cfg)
}

func S3(conf map[string]string) (Source, error) {
	return storage.NewS3Driver(conf)
}
