package bobr

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/azuradara/bobr/internal/cache"
	"github.com/azuradara/bobr/internal/transform"
	"github.com/h2non/bimg"
)

type Handler struct {
	cache   *cache.Cache
	resolve Resolver
	maxAge  int

	bytesOut    int64
	originCalls int64
}

type requestContext struct {
	cacheKey            string
	transformParams     transform.Params
	effectivePath       string
	effectiveTransforms Transforms
	format              bimg.ImageType
	sources             []Source
	cache               CacheMode
}

func New(c *Cache, resolve Resolver, maxAge time.Duration) *Handler {
	return &Handler{cache: c.c, resolve: resolve, maxAge: int(maxAge.Seconds())}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.handleOptions(w, r) {
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD, OPTIONS")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)

		return
	}

	route, ok := h.resolve(r)
	if !ok || len(route.Sources) == 0 {
		http.Error(w, "Not Found", http.StatusNotFound)

		return
	}

	reqCtx, err := h.resolveRequest(r, route)
	if err != nil {
		http.Error(w, "Not Found", http.StatusNotFound)

		return
	}

	if reqCtx.cache == CacheOff {
		h.handleCacheMiss(w, r, reqCtx)

		return
	}

	if entry, err := h.cache.Get(reqCtx.cacheKey); err == nil {
		h.serveCacheHit(w, r, reqCtx, entry)

		return
	} else if !errors.Is(err, cache.ErrNotFound) {
		slog.Error("cache error", "err", err)
	}

	h.handleCacheMiss(w, r, reqCtx)
}

func (h *Handler) handleOptions(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)

		return true
	}

	return false
}

func (h *Handler) resolveRequest(r *http.Request, route Route) (requestContext, error) {
	effectiveTransforms := route.Transforms

	ctx := requestContext{
		effectivePath:       route.Path,
		cacheKey:            r.Host + r.URL.Path,
		effectiveTransforms: effectiveTransforms,
		sources:             route.Sources,
		cache:               route.Cache,
	}

	if len(effectiveTransforms.ResizePresets) > 0 {
		//nolint:staticcheck // legacy feature
		if orig, width, ok := transform.ParsePreset(
			route.Path,
			effectiveTransforms.ResizePresets,
		); ok {
			ctx.transformParams = transform.Params{Width: width}
			ctx.effectivePath = orig
			ctx.cacheKey = r.Host + strings.TrimSuffix(r.URL.Path, route.Path) + orig +
				ctx.transformParams.CacheKey()
		} else {
			//nolint:staticcheck // legacy feature
			if transform.IsPresetCandidate(route.Path) {
				return requestContext{}, errors.New("invalid preset")
			}
		}
	} else if effectiveTransforms.Resize {
		ctx.transformParams = transform.ParseParams(r.URL.Query())
		ctx.cacheKey += ctx.transformParams.CacheKey()
	}

	if effectiveTransforms.Optimize {
		ctx.format = transform.Format(r.Header.Get("Accept"))
		ctx.cacheKey += "_" + bimg.ImageTypeName(ctx.format)
	}

	if route.Bustable && r.URL.RawQuery != "" {
		ctx.cacheKey += "?" + r.URL.RawQuery
	}

	return ctx, nil
}

func (h *Handler) serveCacheHit(
	w http.ResponseWriter,
	r *http.Request,
	reqCtx requestContext,
	entry *cache.Entry,
) {
	defer func() { _ = entry.Body.Close() }()

	w.Header().Set("X-Cache", "HIT")
	h.setCommonHeaders(w, reqCtx, entry.ContentType, entry.ETag)

	http.ServeContent(w, r, "", entry.StoredAt, entry.Body)
	atomic.AddInt64(&h.bytesOut, entry.Size)
}

func (h *Handler) setCommonHeaders(
	w http.ResponseWriter,
	reqCtx requestContext,
	contentType, etag string,
) {
	w.Header().Set("Accept-Ranges", "bytes")

	if reqCtx.effectiveTransforms.Optimize && transform.IsImage(contentType) {
		w.Header().Set("Vary", "Accept")
	}

	w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(h.maxAge))

	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}

	if etag != "" {
		w.Header().Set("ETag", etag)
	}
}

func (h *Handler) handleCacheMiss(w http.ResponseWriter, r *http.Request, reqCtx requestContext) {
	for i, src := range reqCtx.sources {
		obj, err := h.fetchOrigin(r, src, reqCtx.effectivePath)
		if err != nil {
			if i < len(reqCtx.sources)-1 {
				continue
			}

			if errors.Is(err, ErrNotFound) {
				http.Error(w, "Not Found", http.StatusNotFound)
			} else {
				http.Error(w, "Origin IO Error", http.StatusBadGateway)
			}

			return
		}

		defer func() { _ = obj.Body.Close() }()

		h.serveOrigin(w, r, reqCtx, obj)

		return
	}
}

func (h *Handler) fetchOrigin(
	r *http.Request,
	src Source,
	path string,
) (*Object, error) {
	atomic.AddInt64(&h.originCalls, 1)

	obj, err := src.Fetch(r.Context(), path)
	if errors.Is(err, ErrNotFound) {
		slog.Debug("origin object not found", "path", path)
	} else if err != nil {
		slog.Error("origin fetch failed", "err", err, "path", path)
	}

	return obj, err
}

// Objects that no transform will touch are streamed straight through, so a large
// file never lands in memory. Only transformable images are buffered.
func (h *Handler) serveOrigin(
	w http.ResponseWriter,
	r *http.Request,
	reqCtx requestContext,
	obj *Object,
) {
	if !h.willTransform(reqCtx, obj.ContentType) {
		w.Header().Set("X-Cache", "MISS")
		h.setCommonHeaders(w, reqCtx, obj.ContentType, obj.ETag)

		if reqCtx.cache == CacheDisk && h.cache.Cacheable(obj.Size) {
			h.streamAndCache(w, r, reqCtx.cacheKey, obj)

			return
		}

		http.ServeContent(w, r, "", obj.LastModified, obj.Body)
		atomic.AddInt64(&h.bytesOut, obj.Size)

		return
	}

	dataBytes, err := io.ReadAll(obj.Body)
	if err != nil {
		slog.Error("failed to read origin body", "err", err)
		http.Error(w, "Origin IO Error", http.StatusBadGateway)

		return
	}

	dataBytes, contentType, size := h.processContent(reqCtx, dataBytes, obj.ContentType)

	if reqCtx.cache == CacheDisk {
		h.asyncCache(reqCtx.cacheKey, dataBytes, contentType)
	}

	h.serveResponse(w, r, reqCtx, dataBytes, size, contentType)
}

func (h *Handler) streamAndCache(
	w http.ResponseWriter,
	r *http.Request,
	key string,
	obj *Object,
) {
	dataBytes, err := io.ReadAll(obj.Body)
	if err != nil {
		slog.Error("failed to read origin body", "err", err)
		http.Error(w, "Origin IO Error", http.StatusBadGateway)

		return
	}

	h.asyncCache(key, dataBytes, obj.ContentType)

	http.ServeContent(w, r, "", obj.LastModified, bytes.NewReader(dataBytes))
	atomic.AddInt64(&h.bytesOut, int64(len(dataBytes)))
}

func (h *Handler) willTransform(reqCtx requestContext, contentType string) bool {
	if !transform.IsImage(contentType) {
		return false
	}

	t := reqCtx.effectiveTransforms

	return t.Optimize || (t.Resize && !reqCtx.transformParams.Empty())
}

func (h *Handler) processContent(
	reqCtx requestContext,
	dataBytes []byte,
	contentType string,
) ([]byte, string, int64) {
	transforms, transformParams := reqCtx.effectiveTransforms, reqCtx.transformParams
	shouldTransform := transforms.Resize && !transformParams.Empty() &&
		transform.IsImage(contentType)
	shouldOptimize := transforms.Optimize && transform.IsImage(contentType)

	if shouldTransform || shouldOptimize {
		transformed, newContentType, err := transform.Apply(
			dataBytes,
			transformParams,
			reqCtx.format,
			transforms.Lossless,
		)
		if err != nil {
			slog.Error("transform failed", "err", err)
		} else {
			return transformed, newContentType, int64(len(transformed))
		}
	}

	return dataBytes, contentType, int64(len(dataBytes))
}

func (h *Handler) asyncCache(key string, data []byte, contentType string) {
	finalContentType := contentType
	if finalContentType == "" {
		finalContentType = http.DetectContentType(data)
	}

	go func() {
		err := h.cache.Set(key, data, finalContentType)
		if err != nil {
			slog.Warn("failed to cache", "key", key, "err", err)
		}
	}()
}

func (h *Handler) serveResponse(
	w http.ResponseWriter,
	r *http.Request,
	reqCtx requestContext,
	data []byte,
	size int64,
	contentType string,
) {
	if contentType == "" {
		contentType = http.DetectContentType(data)
	}

	w.Header().Set("X-Cache", "MISS")
	h.setCommonHeaders(w, reqCtx, contentType, "")

	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	atomic.AddInt64(&h.bytesOut, size)
}

func (h *Handler) Metrics() string {
	return h.cache.Stats() + fmt.Sprintf(`# HELP bobr_bytes_out_total Total bytes written to clients
# TYPE bobr_bytes_out_total counter
bobr_bytes_out_total %d
# HELP bobr_s3_calls_total Total origin fetch calls
# TYPE bobr_s3_calls_total counter
bobr_s3_calls_total %d
# HELP bobr_cache_flushed_total Total number of evicted items
# TYPE bobr_cache_flushed_total counter
bobr_cache_flushed_total %d
# HELP bobr_cache_flushed_bytes_total Total bytes size of evicted items
# TYPE bobr_cache_flushed_bytes_total counter
bobr_cache_flushed_bytes_total %d
`,
		atomic.LoadInt64(&h.bytesOut),
		atomic.LoadInt64(&h.originCalls),
		atomic.LoadInt64(&h.cache.Flushed),
		atomic.LoadInt64(&h.cache.FlushedBytes),
	)
}
