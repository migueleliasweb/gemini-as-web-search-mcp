package fetch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	readability "codeberg.org/readeck/go-readability/v2"
	htmltomarkdown "github.com/JohannesKaufmann/html-to-markdown/v2"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/cache"
)

const (
	cacheNSPage     = "page"
	cacheNSRedirect = "redirect"
	maxRedirects    = 10
)

// ErrUnsupportedContentType signals that the fetched resource is not HTML/text
// (for example, a PDF or binary file) so callers may fall back to Gemini URL Context.
var ErrUnsupportedContentType = errors.New("unsupported content type for direct HTML/text extraction")

// PageResult represents the extracted content and metadata of a fetched URL.
type PageResult struct {
	URL         string `json:"url"`
	FinalURL    string `json:"final_url"`
	Title       string `json:"title,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Content     string `json:"content"`
	TotalChars  int    `json:"total_chars"`
	Offset      int    `json:"offset"`
	Returned    int    `json:"returned_chars"`
	Truncated   bool   `json:"truncated"`
	NextOffset  int    `json:"next_offset,omitempty"`
	Source      string `json:"source"` // "http" or "gemini_url_context"
	Cached      bool   `json:"cached"`
}

type cachedPage struct {
	FinalURL    string `json:"final_url"`
	Title       string `json:"title,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Markdown    string `json:"markdown"`
}

// Config configures the HTTP fetcher.
type Config struct {
	Timeout         time.Duration
	MaxBytes        int64
	DefaultMaxChars int
	AllowPrivateIPs bool
	UserAgent       string
	CacheTTL        time.Duration
}

// Fetcher performs SSRF-safe HTTP fetching, HTML-to-Markdown extraction,
// redirect resolution, and disk-backed caching.
type Fetcher struct {
	cfg            Config
	client         *http.Client
	redirectClient *http.Client
	cache          cache.Store
	logger         *slog.Logger
}

// New creates a new SSRF-safe Fetcher.
func New(
	cfg Config,
	store cache.Store,
	logger *slog.Logger,
) *Fetcher {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 15 * time.Second
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = 5 * 1024 * 1024
	}
	if cfg.DefaultMaxChars <= 0 {
		cfg.DefaultMaxChars = 20000
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "gemini-as-web-search-mcp/1.0"
	}
	if store == nil {
		store = cache.NopCache{}
	}
	if logger == nil {
		logger = slog.Default()
	}

	transport := NewSafeTransport(cfg.AllowPrivateIPs)

	client := &http.Client{
		Transport: transport,
		Timeout:   cfg.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("stopped after %d redirects", maxRedirects)
			}
			if _, err := ValidateURL(req.URL.String()); err != nil {
				return err
			}
			return nil
		},
	}

	redirectClient := &http.Client{
		Transport: transport,
		Timeout:   min(cfg.Timeout, 8*time.Second),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return http.ErrUseLastResponse
			}
			if _, err := ValidateURL(req.URL.String()); err != nil {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}

	return &Fetcher{
		cfg:            cfg,
		client:         client,
		redirectClient: redirectClient,
		cache:          store,
		logger:         logger,
	}
}

// PageRequest specifies parameters for fetching and slicing a web page.
type PageRequest struct {
	URL      string
	Offset   int
	MaxChars int
}

// FetchPage fetches a URL via HTTP, extracts readable Markdown, caches the full
// extracted document on disk, and returns the requested slice (offset/maxChars).
func (f *Fetcher) FetchPage(ctx context.Context, pageReq PageRequest) (*PageResult, error) {
	parsedURL, err := ValidateURL(pageReq.URL)
	if err != nil {
		return nil, err
	}
	offset := pageReq.Offset
	if offset < 0 {
		offset = 0
	}
	maxChars := pageReq.MaxChars
	if maxChars <= 0 {
		maxChars = f.cfg.DefaultMaxChars
	}

	canonicalKey := parsedURL.String()
	if data, ok := f.cache.Get(cacheNSPage, canonicalKey); ok {
		var cp cachedPage
		if err := json.Unmarshal(data, &cp); err == nil {
			return slicePage(slicePageParams{
				requestedURL: canonicalKey,
				page:         cp,
				offset:       offset,
				maxChars:     maxChars,
				cached:       true,
			}), nil
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, canonicalKey, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", f.cfg.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain,text/markdown;q=0.9,*/*;q=0.1")

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", canonicalKey, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetch %s: unexpected HTTP status %d", canonicalKey, resp.StatusCode)
	}

	contentType := resp.Header.Get("Content-Type")
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))

	limited := io.LimitReader(resp.Body, f.cfg.MaxBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}
	if int64(len(body)) > f.cfg.MaxBytes {
		body = body[:f.cfg.MaxBytes]
	}

	finalURL := resp.Request.URL
	if finalURL == nil {
		finalURL = parsedURL
	}

	var title, md string
	switch {
	case mediaType == "" || mediaType == "text/html" || mediaType == "application/xhtml+xml":
		title, md, err = extractHTMLToMarkdown(body, finalURL)
		if err != nil {
			return nil, fmt.Errorf("extract markdown: %w", err)
		}
	case strings.HasPrefix(mediaType, "text/") || mediaType == "application/json" || mediaType == "application/xml":
		md = strings.TrimSpace(string(body))
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedContentType, mediaType)
	}

	cp := cachedPage{
		FinalURL:    finalURL.String(),
		Title:       title,
		ContentType: contentType,
		Markdown:    md,
	}
	if encoded, err := json.Marshal(cp); err == nil {
		if err := f.cache.Set(cache.SetEntry{
			Namespace: cacheNSPage,
			Key:       canonicalKey,
			Value:     encoded,
			TTL:       f.cfg.CacheTTL,
		}); err != nil {
			f.logger.Debug("failed to cache fetched page", "url", canonicalKey, "error", err)
		}
	}

	return slicePage(slicePageParams{
		requestedURL: canonicalKey,
		page:         cp,
		offset:       offset,
		maxChars:     maxChars,
		cached:       false,
	}), nil
}

// ResolveRedirect resolves intermediate redirect URLs (such as Gemini grounding
// redirect links) to their canonical destination URL and caches the result.
func (f *Fetcher) ResolveRedirect(ctx context.Context, rawURL string) string {
	u, err := ValidateURL(rawURL)
	if err != nil {
		return rawURL
	}
	key := u.String()
	if data, ok := f.cache.Get(cacheNSRedirect, key); ok {
		if resolved := strings.TrimSpace(string(data)); resolved != "" {
			return resolved
		}
	}

	resolved := f.probeRedirect(ctx, key)
	if resolved != "" {
		_ = f.cache.Set(cache.SetEntry{
			Namespace: cacheNSRedirect,
			Key:       key,
			Value:     []byte(resolved),
			TTL:       f.cfg.CacheTTL,
		})
		return resolved
	}
	return key
}

func (f *Fetcher) probeRedirect(ctx context.Context, target string) string {
	// Try HEAD first; some redirect endpoints reject HEAD, so fall back to GET.
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		req, err := http.NewRequestWithContext(ctx, method, target, nil)
		if err != nil {
			return target
		}
		req.Header.Set("User-Agent", f.cfg.UserAgent)
		resp, err := f.redirectClient.Do(req)
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if resp.Request != nil && resp.Request.URL != nil {
			final := resp.Request.URL.String()
			if final != target {
				return final
			}
		}
		if loc := resp.Header.Get("Location"); loc != "" {
			if parsed, err := url.Parse(loc); err == nil {
				if !parsed.IsAbs() {
					if base, err := url.Parse(target); err == nil {
						parsed = base.ResolveReference(parsed)
					}
				}
				return parsed.String()
			}
		}
		if method == http.MethodHead && (resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusForbidden) {
			continue
		}
		break
	}
	return target
}

func extractHTMLToMarkdown(body []byte, pageURL *url.URL) (string, string, error) {
	article, err := readability.FromReader(bytes.NewReader(body), pageURL)
	var title string
	var htmlSource string

	if err == nil && article.Node != nil {
		title = strings.TrimSpace(article.Title())
		var buf bytes.Buffer
		if renderErr := article.RenderHTML(&buf); renderErr == nil && buf.Len() > 0 {
			htmlSource = buf.String()
		}
	}
	if htmlSource == "" {
		htmlSource = string(body)
	}

	md, err := htmltomarkdown.ConvertString(htmlSource)
	if err != nil {
		// Fall back to plain text rendering if markdown conversion fails.
		if article.Node != nil {
			var txt bytes.Buffer
			if textErr := article.RenderText(&txt); textErr == nil {
				return title, strings.TrimSpace(txt.String()), nil
			}
		}
		return title, "", err
	}
	return title, strings.TrimSpace(md), nil
}

// SliceText paginates text by rune count so UTF-8 characters are never split.
func SliceText(
	text string,
	offset int,
	maxChars int,
) (slice string, totalChars int, truncated bool, nextOffset int) {
	runes := []rune(text)
	totalChars = len(runes)
	if offset < 0 {
		offset = 0
	}
	if offset >= totalChars {
		return "", totalChars, false, 0
	}
	end := offset + maxChars
	if end >= totalChars {
		return string(runes[offset:]), totalChars, false, 0
	}
	// Try to break cleanly on a newline or space near the end of the window.
	cut := end
	lookback := min(200, maxChars/10)
	for i := end; i > end-lookback && i > offset; i-- {
		if runes[i-1] == '\n' {
			cut = i
			break
		}
	}
	if cut == end {
		for i := end; i > end-lookback && i > offset; i-- {
			if runes[i-1] == ' ' {
				cut = i
				break
			}
		}
	}
	return string(runes[offset:cut]), totalChars, true, cut
}

type slicePageParams struct {
	requestedURL string
	page         cachedPage
	offset       int
	maxChars     int
	cached       bool
}

func slicePage(p slicePageParams) *PageResult {
	slice, total, truncated, nextOffset := SliceText(p.page.Markdown, p.offset, p.maxChars)
	return &PageResult{
		URL:         p.requestedURL,
		FinalURL:    p.page.FinalURL,
		Title:       p.page.Title,
		ContentType: p.page.ContentType,
		Content:     slice,
		TotalChars:  total,
		Offset:      p.offset,
		Returned:    utf8.RuneCountInString(slice),
		Truncated:   truncated,
		NextOffset:  nextOffset,
		Source:      "http",
		Cached:      p.cached,
	}
}
