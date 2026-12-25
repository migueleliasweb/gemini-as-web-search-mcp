package cache

import (
	"bytes"
	"testing"
	"time"
)

func TestDiskCacheSetGetAndReload(t *testing.T) {
	dir := t.TempDir()
	c, err := NewDiskCache(dir, time.Hour, 1024*1024)
	if err != nil {
		t.Fatalf("NewDiskCache: %v", err)
	}

	payload := []byte("hello disk cache")
	if err := c.Set(SetEntry{Namespace: "page", Key: "https://example.com", Value: payload, TTL: time.Hour}); err != nil {
		t.Fatalf("Set: %v", err)
	}

	got, ok := c.Get("page", "https://example.com")
	if !ok {
		t.Fatal("expected cache hit")
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("got %q, want %q", got, payload)
	}

	// Simulate restart: new DiskCache instance rebuilds slim index from disk.
	c2, err := NewDiskCache(dir, time.Hour, 1024*1024)
	if err != nil {
		t.Fatalf("NewDiskCache reload: %v", err)
	}
	got2, ok := c2.Get("page", "https://example.com")
	if !ok || !bytes.Equal(got2, payload) {
		t.Fatalf("after reload: ok=%v got=%q, want %q", ok, got2, payload)
	}
}

func TestDiskCacheTTLExpiration(t *testing.T) {
	dir := t.TempDir()
	c, err := NewDiskCache(dir, time.Minute, 1024*1024)
	if err != nil {
		t.Fatalf("NewDiskCache: %v", err)
	}
	now := time.Now()
	c.now = func() time.Time { return now }

	if err := c.Set(SetEntry{Namespace: "redirect", Key: "https://r.example/1", Value: []byte("https://dest.example"), TTL: 10 * time.Second}); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, ok := c.Get("redirect", "https://r.example/1"); !ok {
		t.Fatal("expected hit before expiry")
	}

	now = now.Add(11 * time.Second)
	if _, ok := c.Get("redirect", "https://r.example/1"); ok {
		t.Fatal("expected miss after expiry")
	}
	if stats := c.Stats(); stats.Entries != 0 {
		t.Fatalf("expected 0 entries after expiry cleanup, got %d", stats.Entries)
	}
}

func TestDiskCacheLRUEviction(t *testing.T) {
	dir := t.TempDir()
	// Small byte budget so inserting 3 distinct incompressible entries forces eviction of the oldest.
	c, err := NewDiskCache(dir, time.Hour, 220)
	if err != nil {
		t.Fatalf("NewDiskCache: %v", err)
	}

	if err := c.Set(SetEntry{Namespace: "page", Key: "k1", Value: []byte("alpha-payload-111111111111111111111111111111"), TTL: time.Hour}); err != nil {
		t.Fatalf("Set k1: %v", err)
	}
	if err := c.Set(SetEntry{Namespace: "page", Key: "k2", Value: []byte("beta-payload-2222222222222222222222222222222"), TTL: time.Hour}); err != nil {
		t.Fatalf("Set k2: %v", err)
	}
	// Touch k1 so k2 becomes least recently used.
	_, _ = c.Get("page", "k1")

	if err := c.Set(SetEntry{Namespace: "page", Key: "k3", Value: []byte("gamma-payload-333333333333333333333333333333"), TTL: time.Hour}); err != nil {
		t.Fatalf("Set k3: %v", err)
	}

	if stats := c.Stats(); stats.TotalBytes > 220 {
		t.Fatalf("expected total bytes <= 220, got %d", stats.TotalBytes)
	}
	if _, ok := c.Get("page", "k2"); ok {
		t.Fatal("expected LRU key k2 to be evicted")
	}
}
