package gemini

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/cache"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/config"
)

func TestReadURLContext_CacheHit(t *testing.T) {
	store, err := cache.NewDiskCache(t.TempDir(), time.Hour, 1024*1024)
	if err != nil {
		t.Fatalf("NewDiskCache: %v", err)
	}

	targetURL := "https://example.com/report.pdf"
	model := "gemini-helium"
	seed := URLContextResult{
		URL:        targetURL,
		Model:      model,
		Content:    "# Cached PDF\n\nHello from disk cache.",
		TotalChars: 37,
	}
	payload, err := json.Marshal(seed)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if err := store.Set(cache.SetEntry{
		Namespace: cacheNSURLContext,
		Key:       model + "|" + targetURL,
		Value:     payload,
		TTL:       time.Hour,
	}); err != nil {
		t.Fatalf("store.Set: %v", err)
	}

	// Nil genaiClient ensures any network/API call would panic; a cache hit must return cleanly.
	client := &Client{
		cfg: &config.Config{
			URLContextModel:         model,
			URLContextThinkingLevel: "minimal",
			CacheTTL:                time.Hour,
		},
		cache: store,
	}

	got, err := client.ReadURLContext(context.Background(), targetURL, "")
	if err != nil {
		t.Fatalf("ReadURLContext: %v", err)
	}
	if !got.Cached {
		t.Errorf("Cached = false, want true")
	}
	if got.Content != seed.Content {
		t.Errorf("Content = %q, want %q", got.Content, seed.Content)
	}
	if got.Model != model {
		t.Errorf("Model = %q, want %q", got.Model, model)
	}
}
