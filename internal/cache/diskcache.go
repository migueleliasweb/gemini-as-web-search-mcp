package cache

import (
	"compress/gzip"
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// SetEntry holds the parameters for writing an item into the cache.
type SetEntry struct {
	Namespace string
	Key       string
	Value     []byte
	TTL       time.Duration
}

// Store is the interface for caching arbitrary JSON-serializable or raw payloads.
type Store interface {
	Get(namespace, key string) ([]byte, bool)
	Set(entry SetEntry) error
	Delete(namespace, key string) error
	Stats() Stats
}

// Stats exposes lightweight cache telemetry.
type Stats struct {
	Entries    int   `json:"entries"`
	TotalBytes int64 `json:"total_bytes"`
	MaxBytes   int64 `json:"max_bytes"`
}

// entryPtr is the slim in-memory pointer stored per cached item.
// Actual payloads live gzip-compressed on disk.
type entryPtr struct {
	id        string
	path      string
	expiresAt time.Time
	sizeBytes int64
	lruElem   *list.Element
}

type diskEnvelope struct {
	ExpiresAt time.Time `json:"expires_at"`
	Payload   []byte    `json:"payload"`
}

// DiskCache stores gzip-compressed payloads on disk and keeps only a slim
// in-memory index (hash -> file path, expiry, disk size) with TTL and LRU
// disk-size eviction.
type DiskCache struct {
	dir        string
	defaultTTL time.Duration
	maxBytes   int64

	mu         sync.Mutex
	index      map[string]*entryPtr
	lru        *list.List // front = most recently used, back = least recently used
	totalBytes int64
	now        func() time.Time
}

// NewDiskCache initializes a disk-backed cache at dir and rebuilds its slim
// in-memory index from any non-expired files already on disk.
func NewDiskCache(
	dir string,
	defaultTTL time.Duration,
	maxBytes int64,
) (*DiskCache, error) {
	if dir == "" {
		return nil, errors.New("cache directory is required")
	}
	if maxBytes <= 0 {
		return nil, errors.New("cache maxBytes must be positive")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create cache dir: %w", err)
	}

	c := &DiskCache{
		dir:        dir,
		defaultTTL: defaultTTL,
		maxBytes:   maxBytes,
		index:      make(map[string]*entryPtr),
		lru:        list.New(),
		now:        time.Now,
	}

	if err := c.rebuildIndex(); err != nil {
		return nil, err
	}
	return c, nil
}

func hashKey(namespace, key string) string {
	h := sha256.New()
	h.Write([]byte(namespace))
	h.Write([]byte{0})
	h.Write([]byte(key))
	return hex.EncodeToString(h.Sum(nil))
}

func (c *DiskCache) filePath(id string) string {
	return filepath.Join(c.dir, id+".json.gz")
}

// rebuildIndex scans existing .json.gz files in the cache directory so a
// restarted process immediately knows about valid cached files on disk.
func (c *DiskCache) rebuildIndex() error {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return fmt.Errorf("read cache dir: %w", err)
	}
	now := c.now()
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if filepath.Ext(name) != ".gz" {
			continue
		}
		fullPath := filepath.Join(c.dir, name)
		info, err := de.Info()
		if err != nil {
			continue
		}
		env, err := readEnvelope(fullPath)
		if err != nil || now.After(env.ExpiresAt) {
			_ = os.Remove(fullPath)
			continue
		}
		id := name[:len(name)-len(".json.gz")]
		ptr := &entryPtr{
			id:        id,
			path:      fullPath,
			expiresAt: env.ExpiresAt,
			sizeBytes: info.Size(),
		}
		ptr.lruElem = c.lru.PushFront(ptr)
		c.index[id] = ptr
		c.totalBytes += info.Size()
	}
	c.evictLocked()
	return nil
}

// Get retrieves a cached payload from disk using the slim in-memory pointer.
func (c *DiskCache) Get(namespace, key string) ([]byte, bool) {
	id := hashKey(namespace, key)

	c.mu.Lock()
	ptr, ok := c.index[id]
	if !ok {
		c.mu.Unlock()
		return nil, false
	}
	if c.now().After(ptr.expiresAt) {
		c.removeLocked(ptr)
		c.mu.Unlock()
		return nil, false
	}
	c.lru.MoveToFront(ptr.lruElem)
	path := ptr.path
	c.mu.Unlock()

	env, err := readEnvelope(path)
	if err != nil {
		c.mu.Lock()
		if cur, exists := c.index[id]; exists && cur == ptr {
			c.removeLocked(cur)
		}
		c.mu.Unlock()
		return nil, false
	}
	if c.now().After(env.ExpiresAt) {
		c.mu.Lock()
		if cur, exists := c.index[id]; exists && cur == ptr {
			c.removeLocked(cur)
		}
		c.mu.Unlock()
		return nil, false
	}
	return env.Payload, true
}

// Set writes a gzip-compressed payload atomically to disk and updates the
// in-memory pointer index, evicting least-recently-used files if needed.
func (c *DiskCache) Set(entry SetEntry) error {
	ttl := entry.TTL
	if ttl <= 0 {
		ttl = c.defaultTTL
	}
	if ttl <= 0 {
		return nil
	}
	id := hashKey(entry.Namespace, entry.Key)
	expiresAt := c.now().Add(ttl)
	finalPath := c.filePath(id)

	sizeBytes, err := writeEnvelopeAtomic(c.dir, finalPath, diskEnvelope{
		ExpiresAt: expiresAt,
		Payload:   entry.Value,
	})
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if existing, ok := c.index[id]; ok {
		c.totalBytes -= existing.sizeBytes
		existing.expiresAt = expiresAt
		existing.sizeBytes = sizeBytes
		c.totalBytes += sizeBytes
		c.lru.MoveToFront(existing.lruElem)
	} else {
		ptr := &entryPtr{
			id:        id,
			path:      finalPath,
			expiresAt: expiresAt,
			sizeBytes: sizeBytes,
		}
		ptr.lruElem = c.lru.PushFront(ptr)
		c.index[id] = ptr
		c.totalBytes += sizeBytes
	}

	c.evictLocked()
	return nil
}

// Delete removes an entry from both the in-memory index and disk.
func (c *DiskCache) Delete(namespace, key string) error {
	id := hashKey(namespace, key)
	c.mu.Lock()
	defer c.mu.Unlock()
	if ptr, ok := c.index[id]; ok {
		c.removeLocked(ptr)
	}
	return nil
}

// Stats returns the current entry count and total disk bytes tracked.
func (c *DiskCache) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Stats{
		Entries:    len(c.index),
		TotalBytes: c.totalBytes,
		MaxBytes:   c.maxBytes,
	}
}

func (c *DiskCache) removeLocked(ptr *entryPtr) {
	delete(c.index, ptr.id)
	if ptr.lruElem != nil {
		c.lru.Remove(ptr.lruElem)
		ptr.lruElem = nil
	}
	c.totalBytes -= ptr.sizeBytes
	if c.totalBytes < 0 {
		c.totalBytes = 0
	}
	_ = os.Remove(ptr.path)
}

func (c *DiskCache) evictLocked() {
	now := c.now()
	// First prune any expired entries from the tail.
	for elem := c.lru.Back(); elem != nil; {
		prev := elem.Prev()
		ptr := elem.Value.(*entryPtr)
		if now.After(ptr.expiresAt) {
			c.removeLocked(ptr)
		}
		elem = prev
	}
	// Evict least-recently-used entries until within maxBytes.
	for c.totalBytes > c.maxBytes && c.lru.Len() > 0 {
		back := c.lru.Back()
		if back == nil {
			break
		}
		ptr := back.Value.(*entryPtr)
		c.removeLocked(ptr)
	}
}

func writeEnvelopeAtomic(
	dir string,
	finalPath string,
	env diskEnvelope,
) (int64, error) {
	tmpFile, err := os.CreateTemp(dir, ".tmp-cache-*")
	if err != nil {
		return 0, fmt.Errorf("create temp cache file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}

	gz := gzip.NewWriter(tmpFile)
	if err := json.NewEncoder(gz).Encode(env); err != nil {
		_ = gz.Close()
		cleanup()
		return 0, fmt.Errorf("encode cache envelope: %w", err)
	}
	if err := gz.Close(); err != nil {
		cleanup()
		return 0, fmt.Errorf("close gzip writer: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		cleanup()
		return 0, fmt.Errorf("sync cache file: %w", err)
	}
	info, err := tmpFile.Stat()
	if err != nil {
		cleanup()
		return 0, fmt.Errorf("stat cache file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("close cache file: %w", err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("rename cache file: %w", err)
	}
	return info.Size(), nil
}

func readEnvelope(path string) (diskEnvelope, error) {
	var env diskEnvelope
	f, err := os.Open(path)
	if err != nil {
		return env, err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return env, err
	}
	defer gz.Close()

	data, err := io.ReadAll(gz)
	if err != nil {
		return env, err
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return env, err
	}
	return env, nil
}

// NopCache is a no-op cache implementation used when caching is disabled.
type NopCache struct{}

func (NopCache) Get(string, string) ([]byte, bool) { return nil, false }
func (NopCache) Set(SetEntry) error                { return nil }
func (NopCache) Delete(string, string) error       { return nil }
func (NopCache) Stats() Stats                      { return Stats{} }
