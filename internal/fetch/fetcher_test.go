package fetch

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/cache"
)

func TestSSRFBlocksDisallowedIPsAndSchemes(t *testing.T) {
	blockedIPs := []string{
		"127.0.0.1",
		"10.0.0.1",
		"172.16.5.4",
		"192.168.1.1",
		"169.254.169.254",
		"100.64.0.1",
		"::1",
		"fe80::1",
		"fc00::1",
	}
	for _, s := range blockedIPs {
		ip := net.ParseIP(s)
		if !IsDisallowedIP(ip) {
			t.Errorf("expected IP %s to be disallowed", s)
		}
	}

	if IsDisallowedIP(net.ParseIP("8.8.8.8")) {
		t.Error("expected public IP 8.8.8.8 to be allowed")
	}

	if _, err := ValidateURL("file:///etc/passwd"); !errors.Is(err, ErrBlockedScheme) {
		t.Fatalf("expected ErrBlockedScheme, got %v", err)
	}

	// Verify Fetcher with AllowPrivateIPs=false refuses localhost httptest server.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("secret"))
	}))
	defer srv.Close()

	f := New(Config{AllowPrivateIPs: false, Timeout: 5 * time.Second}, nil, nil)
	if _, err := f.FetchPage(context.Background(), PageRequest{URL: srv.URL, Offset: 0, MaxChars: 1000}); err == nil {
		t.Fatal("expected SSRF error when fetching localhost with AllowPrivateIPs=false")
	}
}

func TestFetchPageReadabilityCacheAndPagination(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html>
<html>
<head><title>Go MCP Guide</title></head>
<body>
  <nav>Menu Home About</nav>
  <article>
    <h1>Building MCP Servers in Go</h1>
    <p>` + strings.Repeat("Go makes building fast, reliable MCP servers straightforward. ", 20) + `</p>
  </article>
</body>
</html>`))
	}))
	defer srv.Close()

	store, err := cache.NewDiskCache(t.TempDir(), time.Hour, 1024*1024)
	if err != nil {
		t.Fatalf("NewDiskCache: %v", err)
	}
	f := New(Config{
		AllowPrivateIPs: true,
		Timeout:         5 * time.Second,
		DefaultMaxChars: 200,
		CacheTTL:        time.Hour,
	}, store, nil)

	p1, err := f.FetchPage(context.Background(), PageRequest{URL: srv.URL, Offset: 0, MaxChars: 200})
	if err != nil {
		t.Fatalf("FetchPage 1: %v", err)
	}
	if p1.Cached {
		t.Error("expected first fetch not to be cached")
	}
	if !p1.Truncated || p1.NextOffset == 0 {
		t.Fatalf("expected truncated page with NextOffset > 0, got %+v", p1)
	}
	if p1.Title == "" {
		t.Error("expected non-empty extracted article title")
	}
	if !strings.Contains(p1.Content, "Go makes building fast, reliable MCP servers") {
		t.Errorf("expected article content in markdown, got %q", p1.Content)
	}
	if strings.Contains(p1.Content, "Menu Home About") {
		t.Errorf("expected nav boilerplate to be stripped, got %q", p1.Content)
	}

	// Second call with offset should hit disk cache (hits stays 1).
	p2, err := f.FetchPage(context.Background(), PageRequest{URL: srv.URL, Offset: p1.NextOffset, MaxChars: 2000})
	if err != nil {
		t.Fatalf("FetchPage 2: %v", err)
	}
	if !p2.Cached {
		t.Error("expected second fetch to hit disk cache")
	}
	if hits != 1 {
		t.Errorf("expected 1 HTTP hit due to cache, got %d", hits)
	}
	if p2.Offset != p1.NextOffset {
		t.Errorf("expected offset %d, got %d", p1.NextOffset, p2.Offset)
	}
}

func TestResolveRedirect(t *testing.T) {
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer dest.Close()

	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dest.URL+"/final", http.StatusFound)
	}))
	defer redir.Close()

	f := New(Config{AllowPrivateIPs: true, Timeout: 5 * time.Second}, nil, nil)
	got := f.ResolveRedirect(context.Background(), redir.URL)
	if got != dest.URL+"/final" {
		t.Fatalf("ResolveRedirect got %q, want %q", got, dest.URL+"/final")
	}
}
