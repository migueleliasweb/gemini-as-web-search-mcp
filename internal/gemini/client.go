package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"

	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/cache"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/config"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/fetch"
	"google.golang.org/genai"
)

const cacheNSURLContext = "url_context"

// Citation represents a grounded web source returned by Gemini Google Search.
type Citation struct {
	Index       int    `json:"index"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	OriginalURI string `json:"original_uri,omitempty"`
}

// SearchRequest defines parameters for a grounded Gemini web search.
type SearchRequest struct {
	Query          string
	Domains        []string
	ExcludeDomains []string
	Recency        string // "", "day", "week", "month", "year"
	FetchTopN      int
	MaxChars       int
	Model          string
}

// SearchResult holds the grounded summary, resolved citations, search queries,
// and optionally the full fetched pages for top cited sources.
type SearchResult struct {
	Query         string              `json:"query"`
	Model         string              `json:"model"`
	Summary       string              `json:"summary"`
	SearchQueries []string            `json:"search_queries,omitempty"`
	Citations     []Citation          `json:"citations,omitempty"`
	Pages         []*fetch.PageResult `json:"pages,omitempty"`
	FetchErrors   []PageFetchError    `json:"fetch_errors,omitempty"`
}

// PageFetchError records a non-fatal error fetching one of the top-N pages.
type PageFetchError struct {
	URL   string `json:"url"`
	Error string `json:"error"`
}

// URLContextResult holds content extracted via Gemini's built-in URL Context tool.
type URLContextResult struct {
	URL        string `json:"url"`
	Model      string `json:"model"`
	Content    string `json:"content"`
	TotalChars int    `json:"total_chars"`
	Cached     bool   `json:"cached"`
}

// GenerateRequest defines parameters for a direct Gemini generation call.
type GenerateRequest struct {
	Model             string
	SystemInstruction string
	Prompt            string
}

// ClientOptions holds the dependencies needed to construct a Client.
type ClientOptions struct {
	Config  *config.Config
	Fetcher *fetch.Fetcher
	Cache   cache.Store
	Logger  *slog.Logger
}

// Client wraps google.golang.org/genai for search, URL context, and generation.
type Client struct {
	genaiClient *genai.Client
	cfg         *config.Config
	fetcher     *fetch.Fetcher
	cache       cache.Store
	logger      *slog.Logger
}

// NewClient initializes a Gemini client configured for either the Gemini
// Developer API or Vertex AI.
func NewClient(ctx context.Context, opts ClientOptions) (*Client, error) {
	clientCfg := BuildClientConfig(opts.Config)
	gc, err := genai.NewClient(ctx, clientCfg)
	if err != nil {
		return nil, fmt.Errorf("create genai client: %w", err)
	}
	store := opts.Cache
	if store == nil {
		store = cache.NopCache{}
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		genaiClient: gc,
		cfg:         opts.Config,
		fetcher:     opts.Fetcher,
		cache:       store,
		logger:      logger,
	}, nil
}

// BuildClientConfig constructs the *genai.ClientConfig from runtime Config.
func BuildClientConfig(cfg *config.Config) *genai.ClientConfig {
	if cfg.UseVertexAI {
		return &genai.ClientConfig{
			Backend:  genai.BackendVertexAI,
			Project:  cfg.VertexProject,
			Location: cfg.VertexLocation,
		}
	}
	return &genai.ClientConfig{
		Backend: genai.BackendGeminiAPI,
		APIKey:  cfg.APIKey,
	}
}

// Search runs a Gemini Google Search grounded query, resolves redirect URLs,
// applies domain filtering, and optionally fetches the full content of the top N
// cited pages concurrently.
func (c *Client) Search(ctx context.Context, req SearchRequest) (*SearchResult, error) {
	query := strings.TrimSpace(req.Query)
	if query == "" {
		return nil, errors.New("query is required")
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = c.cfg.SearchModel
	}

	prompt := buildSearchPrompt(req)

	genCfg := &genai.GenerateContentConfig{
		Tools: []*genai.Tool{
			{GoogleSearch: &genai.GoogleSearch{}},
		},
		SystemInstruction: &genai.Content{
			Parts: []*genai.Part{
				genai.NewPartFromText(
					"You are a precise web research assistant. Use Google Search to answer the user's query with accurate, up-to-date facts. " +
						"Provide a concise, well-structured summary grounded strictly in the search results. Do not fabricate URLs or facts.",
				),
			},
		},
	}
	if level := parseThinkingLevel(c.cfg.SearchThinkingLevel); level != "" {
		genCfg.ThinkingConfig = &genai.ThinkingConfig{
			ThinkingLevel: level,
		}
	}

	resp, err := c.genaiClient.Models.GenerateContent(ctx, model, genai.Text(prompt), genCfg)
	if err != nil {
		return nil, fmt.Errorf("gemini search failed: %w", err)
	}

	summary := strings.TrimSpace(resp.Text())
	rawCitations, searchQueries := extractGrounding(resp)
	resolvedCitations := c.resolveCitations(ctx, resolveCitationsParams{
		raw:            rawCitations,
		allowedDomains: req.Domains,
		excludeDomains: req.ExcludeDomains,
	})

	res := &SearchResult{
		Query:         query,
		Model:         model,
		Summary:       summary,
		SearchQueries: searchQueries,
		Citations:     resolvedCitations,
	}

	if req.FetchTopN > 0 && c.fetcher != nil && len(resolvedCitations) > 0 {
		limit := min(req.FetchTopN, len(resolvedCitations))
		maxChars := req.MaxChars
		if maxChars <= 0 {
			maxChars = c.cfg.MaxCharsPerPage
		}
		pages, fetchErrs := c.fetchTopPages(ctx, resolvedCitations[:limit], maxChars)
		res.Pages = pages
		res.FetchErrors = fetchErrs
	}

	return res, nil
}

// ReadURLContext uses Gemini's built-in URLContext tool to fetch and extract
// comprehensive content from a URL (useful for PDFs or pages blocked to direct HTTP).
func (c *Client) ReadURLContext(
	ctx context.Context,
	targetURL string,
	model string,
) (*URLContextResult, error) {
	parsedURL, err := fetch.ValidateURL(targetURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(model) == "" {
		model = c.cfg.URLContextModel
	}

	cacheKey := model + "|" + parsedURL.String()
	if c.cache != nil {
		if raw, ok := c.cache.Get(cacheNSURLContext, cacheKey); ok {
			var cached URLContextResult
			if err := json.Unmarshal(raw, &cached); err == nil {
				cached.Cached = true
				return &cached, nil
			}
		}
	}

	prompt := fmt.Sprintf(
		"Read the full content of %s and return a comprehensive, faithful Markdown extraction of its main content, preserving key facts, headings, tables, and code blocks. Do not add outside speculation.",
		targetURL,
	)

	genCfg := &genai.GenerateContentConfig{
		Tools: []*genai.Tool{
			{URLContext: &genai.URLContext{}},
		},
	}
	if level := parseThinkingLevel(c.cfg.URLContextThinkingLevel); level != "" {
		genCfg.ThinkingConfig = &genai.ThinkingConfig{
			ThinkingLevel: level,
		}
	}

	resp, err := c.genaiClient.Models.GenerateContent(ctx, model, genai.Text(prompt), genCfg)
	if err != nil {
		return nil, fmt.Errorf("gemini url context failed: %w", err)
	}
	content := strings.TrimSpace(resp.Text())
	res := &URLContextResult{
		URL:        targetURL,
		Model:      model,
		Content:    content,
		TotalChars: len([]rune(content)),
		Cached:     false,
	}

	if c.cache != nil && content != "" {
		if data, err := json.Marshal(res); err == nil {
			if err := c.cache.Set(cache.SetEntry{
				Namespace: cacheNSURLContext,
				Key:       cacheKey,
				Value:     data,
				TTL:       c.cfg.CacheTTL,
			}); err != nil {
				c.logger.Warn("failed to cache url context result", "url", targetURL, "error", err)
			}
		}
	}

	return res, nil
}

// GenerateText runs a standard Gemini text generation call without search tools.
func (c *Client) GenerateText(ctx context.Context, req GenerateRequest) (string, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = c.cfg.ResearchModel
	}
	var cfg *genai.GenerateContentConfig
	if req.SystemInstruction != "" {
		cfg = &genai.GenerateContentConfig{
			SystemInstruction: &genai.Content{
				Parts: []*genai.Part{genai.NewPartFromText(req.SystemInstruction)},
			},
		}
	}
	resp, err := c.genaiClient.Models.GenerateContent(ctx, model, genai.Text(req.Prompt), cfg)
	if err != nil {
		return "", fmt.Errorf("gemini generate text failed: %w", err)
	}
	return strings.TrimSpace(resp.Text()), nil
}

// GenerateJSON runs a Gemini call requesting JSON output and unmarshals it into out.
func (c *Client) GenerateJSON(
	ctx context.Context,
	req GenerateRequest,
	out any,
) error {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = c.cfg.ResearchModel
	}
	cfg := &genai.GenerateContentConfig{
		ResponseMIMEType: "application/json",
	}
	if req.SystemInstruction != "" {
		cfg.SystemInstruction = &genai.Content{
			Parts: []*genai.Part{genai.NewPartFromText(req.SystemInstruction)},
		}
	}
	resp, err := c.genaiClient.Models.GenerateContent(ctx, model, genai.Text(req.Prompt), cfg)
	if err != nil {
		return fmt.Errorf("gemini generate json failed: %w", err)
	}
	raw := strings.TrimSpace(resp.Text())
	// Strip accidental markdown code fences if present.
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	raw = strings.TrimSpace(raw)
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		return fmt.Errorf("unmarshal gemini json response: %w", err)
	}
	return nil
}

func buildSearchPrompt(req SearchRequest) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(req.Query))

	var hints []string
	if len(req.Domains) > 0 {
		var clean []string
		for _, d := range req.Domains {
			if d = strings.TrimSpace(d); d != "" {
				clean = append(clean, "site:"+d)
			}
		}
		if len(clean) > 0 {
			hints = append(hints, "Prefer sources matching: "+strings.Join(clean, " OR "))
		}
	}
	if len(req.ExcludeDomains) > 0 {
		var clean []string
		for _, d := range req.ExcludeDomains {
			if d = strings.TrimSpace(d); d != "" {
				clean = append(clean, "-site:"+d)
			}
		}
		if len(clean) > 0 {
			hints = append(hints, "Exclude domains: "+strings.Join(clean, " "))
		}
	}
	switch strings.ToLower(strings.TrimSpace(req.Recency)) {
	case "day":
		hints = append(hints, "Focus on results from the past 24 hours.")
	case "week":
		hints = append(hints, "Focus on results from the past week.")
	case "month":
		hints = append(hints, "Focus on results from the past month.")
	case "year":
		hints = append(hints, "Focus on results from the past year.")
	}

	if len(hints) > 0 {
		b.WriteString("\n\nSearch constraints:\n- ")
		b.WriteString(strings.Join(hints, "\n- "))
	}
	return b.String()
}

func extractGrounding(resp *genai.GenerateContentResponse) ([]Citation, []string) {
	if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0].GroundingMetadata == nil {
		return nil, nil
	}
	gm := resp.Candidates[0].GroundingMetadata
	queries := append([]string(nil), gm.WebSearchQueries...)

	var citations []Citation
	seen := make(map[string]struct{})
	for _, chunk := range gm.GroundingChunks {
		if chunk == nil || chunk.Web == nil || strings.TrimSpace(chunk.Web.URI) == "" {
			continue
		}
		uri := strings.TrimSpace(chunk.Web.URI)
		if _, dup := seen[uri]; dup {
			continue
		}
		seen[uri] = struct{}{}
		citations = append(citations, Citation{
			Title:       strings.TrimSpace(chunk.Web.Title),
			URL:         uri,
			OriginalURI: uri,
		})
	}
	return citations, queries
}

type resolveCitationsParams struct {
	raw            []Citation
	allowedDomains []string
	excludeDomains []string
}

func (c *Client) resolveCitations(ctx context.Context, p resolveCitationsParams) []Citation {
	if len(p.raw) == 0 {
		return nil
	}
	resolved := make([]Citation, len(p.raw))
	var wg sync.WaitGroup
	for i, cit := range p.raw {
		wg.Add(1)
		go func(idx int, item Citation) {
			defer wg.Done()
			if c.fetcher != nil && isGroundingRedirect(item.URL) {
				item.URL = c.fetcher.ResolveRedirect(ctx, item.URL)
			}
			resolved[idx] = item
		}(i, cit)
	}
	wg.Wait()

	// Deduplicate by resolved URL and apply domain allow/exclude filters.
	var out []Citation
	seen := make(map[string]struct{})
	for _, item := range resolved {
		if _, dup := seen[item.URL]; dup {
			continue
		}
		if !matchesDomainFilters(item.URL, p.allowedDomains, p.excludeDomains) {
			continue
		}
		seen[item.URL] = struct{}{}
		item.Index = len(out) + 1
		if item.OriginalURI == item.URL {
			item.OriginalURI = ""
		}
		out = append(out, item)
	}
	return out
}

func (c *Client) fetchTopPages(
	ctx context.Context,
	citations []Citation,
	maxChars int,
) ([]*fetch.PageResult, []PageFetchError) {
	type outcome struct {
		page *fetch.PageResult
		err  *PageFetchError
	}
	results := make([]outcome, len(citations))
	var wg sync.WaitGroup
	for i, cit := range citations {
		wg.Add(1)
		go func(idx int, target string) {
			defer wg.Done()
			page, err := c.fetcher.FetchPage(ctx, fetch.PageRequest{
				URL:      target,
				Offset:   0,
				MaxChars: maxChars,
			})
			if err != nil {
				results[idx] = outcome{err: &PageFetchError{URL: target, Error: err.Error()}}
				return
			}
			results[idx] = outcome{page: page}
		}(i, cit.URL)
	}
	wg.Wait()

	var pages []*fetch.PageResult
	var errs []PageFetchError
	for _, r := range results {
		if r.page != nil {
			pages = append(pages, r.page)
		} else if r.err != nil {
			errs = append(errs, *r.err)
		}
	}
	return pages, errs
}

func isGroundingRedirect(rawURL string) bool {
	return strings.Contains(rawURL, "vertexaisearch.cloud.google.com/grounding-api-redirect/")
}

func matchesDomainFilters(
	rawURL string,
	allowed []string,
	excluded []string,
) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return len(allowed) == 0
	}
	host := strings.ToLower(u.Hostname())
	for _, ex := range excluded {
		ex = strings.ToLower(strings.TrimSpace(ex))
		if ex == "" {
			continue
		}
		if host == ex || strings.HasSuffix(host, "."+ex) {
			return false
		}
	}
	if len(allowed) == 0 {
		return true
	}
	for _, al := range allowed {
		al = strings.ToLower(strings.TrimSpace(al))
		if al == "" {
			continue
		}
		if host == al || strings.HasSuffix(host, "."+al) {
			return true
		}
	}
	return false
}

func parseThinkingLevel(level string) genai.ThinkingLevel {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "minimal":
		return genai.ThinkingLevelMinimal
	case "low":
		return genai.ThinkingLevelLow
	case "medium":
		return genai.ThinkingLevelMedium
	case "high":
		return genai.ThinkingLevelHigh
	case "xhigh":
		return genai.ThinkingLevelXhigh
	default:
		return ""
	}
}
