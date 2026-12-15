package cache

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/util"
)

var ErrNotFound = errors.New("key not found in cache")

type Metadata struct {
	Size        int64     `json:"size"`
	LastAccess  time.Time `json:"last_access"`
	Key         string    `json:"key"`
	ContentType string    `json:"content_type"`
	ETag        string    `json:"etag"`
	StoredAt    time.Time `json:"stored_at"`
}

type Config struct {
	Dir           string
	DbDir         string
	MaxSize       string
	MaxObjectSize string
}

type Cache struct {
	disk          *leveldb.DB
	blobDir       string
	maxSize       int64
	maxObjectSize int64
	curSize       int64

	sketch *CountMinSketch
	mu     sync.Mutex

	triggerCh chan struct{}
	closeCh   chan struct{}
	wg        sync.WaitGroup

	Hits         int64
	Misses       int64
	Flushed      int64
	FlushedBytes int64
}

func New(cfg Config) (*Cache, error) {
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create blob dir: %w", err)
	}

	if err := os.MkdirAll(cfg.DbDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create cache db dir: %w", err)
	}

	db, err := leveldb.OpenFile(cfg.DbDir, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to open leveldb: %w", err)
	}

	maxSize, err := humanize.ParseBytes(cfg.MaxSize)
	if err != nil {
		_ = db.Close()

		return nil, fmt.Errorf("invalid max_size: %w", err)
	}

	maxObjectSize := uint64(maxSize)

	if cfg.MaxObjectSize != "" {
		maxObjectSize, err = humanize.ParseBytes(cfg.MaxObjectSize)
		if err != nil {
			_ = db.Close()

			return nil, fmt.Errorf("invalid max_object_size: %w", err)
		}
	}

	c := &Cache{
		disk:          db,
		blobDir:       cfg.Dir,
		maxSize:       int64(maxSize),
		maxObjectSize: int64(maxObjectSize),
		sketch:        NewSketch(1024, 5),
		triggerCh:     make(chan struct{}, 1),
		closeCh:       make(chan struct{}),
	}

	c.wg.Add(1)
	go c.watchdog()

	sizeVal, err := db.Get([]byte("sys:size"), nil)
	if err == nil {
		var size int64
		if _, err := fmt.Sscanf(string(sizeVal), "%d", &size); err == nil {
			c.curSize = size
		}
	} else {
		iter := db.NewIterator(util.BytesPrefix([]byte("entry:")), nil)
		for iter.Next() {
			var meta Metadata
			err := json.Unmarshal(iter.Value(), &meta)
			if err == nil {
				c.curSize += meta.Size
			}
		}

		iter.Release()
	}

	return c, nil
}

func (c *Cache) saveSize(batch *leveldb.Batch) {
	batch.Put([]byte("sys:size"), []byte(strconv.FormatInt(c.curSize, 10)))
}

type Entry struct {
	Body        io.ReadSeekCloser
	Size        int64
	ContentType string
	ETag        string
	StoredAt    time.Time
}

func (c *Cache) Get(key string) (*Entry, error) {
	c.mu.Lock()
	c.sketch.Add(key)

	metaBytes, err := c.disk.Get(keyToEntryKey(key), nil)
	if err != nil {
		c.mu.Unlock()

		if errors.Is(err, leveldb.ErrNotFound) {
			atomic.AddInt64(&c.Misses, 1)

			return nil, ErrNotFound
		}

		return nil, err
	}

	var meta Metadata
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		c.mu.Unlock()

		return nil, err
	}

	c.updateAccess(key, meta)
	c.mu.Unlock()

	blobPath := c.getBlobPath(key)

	f, err := os.Open(blobPath)
	if err != nil {
		if os.IsNotExist(err) {
			go c.cleanupStaleEntry(key, meta.Size)

			atomic.AddInt64(&c.Misses, 1)

			return nil, ErrNotFound
		}

		return nil, err
	}

	atomic.AddInt64(&c.Hits, 1)

	return &Entry{
		Body:        f,
		Size:        meta.Size,
		ContentType: meta.ContentType,
		ETag:        meta.ETag,
		StoredAt:    meta.StoredAt,
	}, nil
}

func (c *Cache) cleanupStaleEntry(key string, size int64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	_ = c.disk.Delete(keyToEntryKey(key), nil)

	c.curSize -= size
	if c.curSize < 0 {
		c.curSize = 0
	}
}

var ErrTooLarge = errors.New("object too large")

func (c *Cache) Cacheable(size int64) bool {
	return size <= c.maxObjectSize
}

func (c *Cache) Set(key string, value []byte, contentType string) error {
	size := int64(len(value))
	if !c.Cacheable(size) {
		return ErrTooLarge
	}

	c.mu.Lock()

	var oldSize int64

	if val, err := c.disk.Get(keyToEntryKey(key), nil); err == nil {
		var meta Metadata
		if json.Unmarshal(val, &meta) == nil {
			oldSize = meta.Size
		}
	}

	c.curSize += size - oldSize
	shouldEvict := c.curSize > c.maxSize
	c.mu.Unlock()

	if shouldEvict {
		select {
		case c.triggerCh <- struct{}{}:
		default:
		}
	}

	blobPath := c.getBlobPath(key)
	err := os.MkdirAll(filepath.Dir(blobPath), 0o755)
	if err != nil {
		c.mu.Lock()
		c.curSize -= (size - oldSize)
		c.mu.Unlock()

		return err
	}

	err = os.WriteFile(blobPath, value, 0o644)
	if err != nil {
		c.mu.Lock()
		c.curSize -= (size - oldSize)
		c.mu.Unlock()

		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	meta := Metadata{
		Size:        size,
		LastAccess:  now,
		Key:         key,
		ContentType: contentType,
		ETag:        etagFor(value),
		StoredAt:    now,
	}
	metaJSON, _ := json.Marshal(meta)

	batch := new(leveldb.Batch)
	batch.Put(keyToEntryKey(key), metaJSON)
	batch.Put(keyToAccessKey(meta.LastAccess, key), []byte(key))

	c.saveSize(batch)

	err = c.disk.Write(batch, nil)
	if err != nil {
		return err
	}

	c.sketch.Add(key)

	return nil
}

func etagFor(value []byte) string {
	sum := sha256.Sum256(value)

	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func (c *Cache) deleteMeta(key string, meta Metadata) error {
	batch := new(leveldb.Batch)
	batch.Delete(keyToEntryKey(key))
	batch.Delete(keyToAccessKey(meta.LastAccess, key))

	c.curSize -= meta.Size
	atomic.AddInt64(&c.Flushed, 1)
	c.saveSize(batch)

	return c.disk.Write(batch, nil)
}

func (c *Cache) deleteBlob(key string) error {
	return os.Remove(c.getBlobPath(key))
}

func matchesPurge(key, target string) bool {
	if strings.HasPrefix(key, target) {
		return true
	}

	i := strings.Index(key, "/")

	return i >= 0 && strings.HasPrefix(key[i:], target)
}

func (c *Cache) Purge(target string) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	iter := c.disk.NewIterator(util.BytesPrefix([]byte("entry:")), nil)
	defer iter.Release()

	var victims []struct {
		key  string
		meta Metadata
	}

	for iter.Next() {
		key := string(iter.Key()[6:])
		if matchesPurge(key, target) {
			var meta Metadata
			if err := json.Unmarshal(iter.Value(), &meta); err == nil {
				victims = append(victims, struct {
					key  string
					meta Metadata
				}{key, meta})
			}
		}
	}

	if err := iter.Error(); err != nil {
		return 0, err
	}

	count := 0
	for _, v := range victims {
		if err := c.deleteMeta(v.key, v.meta); err != nil {
			return count, err
		}
		_ = c.deleteBlob(v.key)
		count++
	}

	return count, nil
}

func (c *Cache) Close() error {
	close(c.closeCh)
	c.wg.Wait()

	return c.disk.Close()
}

func (c *Cache) watchdog() {
	defer c.wg.Done()

	for {
		select {
		case <-c.closeCh:
			return
		case <-c.triggerCh:
			c.evictLoop()
		}
	}
}

func (c *Cache) evictLoop() {
	for {
		c.mu.Lock()
		size := c.curSize
		c.mu.Unlock()

		if size <= c.maxSize {
			return
		}

		candidates := c.scanCandidates(50)
		if len(candidates) == 0 {
			time.Sleep(100 * time.Millisecond)

			return
		}

		freed := c.deleteCandidates(candidates)

		if freed == 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}
}

type candidate struct {
	Key       string
	AccessKey []byte
}

func (c *Cache) scanCandidates(limit int) []candidate {
	iter := c.disk.NewIterator(util.BytesPrefix([]byte("access:")), nil)
	defer iter.Release()

	var candidates []candidate
	count := 0

	for iter.Next() {
		key := string(iter.Value())

		accessKey := make([]byte, len(iter.Key()))
		copy(accessKey, iter.Key())

		if key == "" {
			var ts int64
			f, _ := fmt.Sscanf(string(iter.Key()), "access:%d:%s", &ts, &key)
			if f < 2 {
				_ = c.disk.Delete(iter.Key(), nil)

				continue
			}
		}

		candidates = append(candidates, candidate{Key: key, AccessKey: accessKey})
		count++
		if count >= limit {
			break
		}
	}

	return candidates
}

func (c *Cache) deleteCandidates(candidates []candidate) int64 {
	c.mu.Lock()

	var freedTotal int64
	batch := new(leveldb.Batch)
	var blobPaths []string

	for _, cand := range candidates {
		if c.curSize <= c.maxSize {
			break
		}

		blobPath := c.getBlobPath(cand.Key)

		metaBytes, err := c.disk.Get(keyToEntryKey(cand.Key), nil)
		if err != nil {
			batch.Delete(cand.AccessKey)

			continue
		}

		var meta Metadata
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			batch.Delete(keyToEntryKey(cand.Key))
			batch.Delete(cand.AccessKey)

			continue
		}

		realAccessKey := keyToAccessKey(meta.LastAccess, cand.Key)
		if !bytes.Equal(cand.AccessKey, realAccessKey) {
			batch.Delete(cand.AccessKey)

			continue
		}

		batch.Delete(keyToEntryKey(cand.Key))
		batch.Delete(cand.AccessKey)

		c.curSize -= meta.Size
		freedTotal += meta.Size
		atomic.AddInt64(&c.Flushed, 1)
		atomic.AddInt64(&c.FlushedBytes, meta.Size)

		blobPaths = append(blobPaths, blobPath)
	}

	c.saveSize(batch)
	_ = c.disk.Write(batch, nil)
	c.mu.Unlock()

	for _, path := range blobPaths {
		_ = os.Remove(path)
	}

	return freedTotal
}

func (c *Cache) getBlobPath(key string) string {
	hash := sha256.Sum256([]byte(key))
	hashStr := hex.EncodeToString(hash[:])

	return filepath.Join(c.blobDir, hashStr[:2], hashStr[2:4], hashStr)
}

func keyToEntryKey(key string) []byte {
	return []byte("entry:" + key)
}

func keyToAccessKey(t time.Time, key string) []byte {
	return []byte(fmt.Sprintf("access:%d:%s", t.UnixNano(), key))
}

func (c *Cache) updateAccess(key string, meta Metadata) {
	oldAccessKey := keyToAccessKey(meta.LastAccess, key)
	meta.LastAccess = time.Now()
	newAccessKey := keyToAccessKey(meta.LastAccess, key)
	metaJSON, _ := json.Marshal(meta)

	batch := new(leveldb.Batch)
	batch.Delete(oldAccessKey)
	batch.Put(keyToEntryKey(key), metaJSON)
	batch.Put(newAccessKey, []byte(key))

	_ = c.disk.Write(batch, nil)
}
