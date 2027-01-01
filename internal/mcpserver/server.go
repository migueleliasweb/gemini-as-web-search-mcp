package mcpserver

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/config"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/fetch"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/gemini"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/research"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	ServerName    = "gemini-as-web-search-mcp"
	ServerVersion = "v0.1.0"
)

// SearchService abstracts Gemini search and URL Context capabilities.
type SearchService interface {
	Search(ctx context.Context, req gemini.SearchRequest) (*gemini.SearchResult, error)
	ReadURLContext(
		ctx context.Context,
		targetURL string,
		model string,
	) (*gemini.URLContextResult, error)
}

// FetchService abstracts direct SSRF-safe HTTP fetching.
type FetchService interface {
	FetchPage(ctx context.Context, req fetch.PageRequest) (*fetch.PageResult, error)
}

// ResearchService abstracts the ADK-Go deep research workflow.
type ResearchService interface {
	Run(
		ctx context.Context,
		req research.Request,
		onProgress research.ProgressFunc,
	) (*research.Result, error)
}

// Dependencies bundles the services wired into the MCP server.
type Dependencies struct {
	Config   *config.Config
	Search   SearchService
	Fetcher  FetchService
	Research ResearchService
	Logger   *slog.Logger
}

// WebSearchArgs defines the input schema for the web_search MCP tool.
type WebSearchArgs struct {
	Query          string   `json:"query" jsonschema:"The web search query to answer."`
	Domains        []string `json:"domains,omitempty" jsonschema:"Optional list of domains to restrict or prefer (e.g. go.dev, docs.python.org)."`
	ExcludeDomains []string `json:"exclude_domains,omitempty" jsonschema:"Optional list of domains to exclude from results."`
	Recency        string   `json:"recency,omitempty" jsonschema:"Optional recency hint: day, week, month, or year."`
	FetchTopN      int      `json:"fetch_top_n,omitempty" jsonschema:"Optional number of top cited pages to fetch in full alongside the summary (0 = summary only, max 10)."`
	MaxChars       int      `json:"max_chars_per_page,omitempty" jsonschema:"Optional maximum characters returned per fetched page when fetch_top_n > 0."`
	Model          string   `json:"model,omitempty" jsonschema:"Optional Gemini model override for this search call."`
}

// ReadURLArgs defines the input schema for the read_url MCP tool.
type ReadURLArgs struct {
	URL      string `json:"url" jsonschema:"The http or https URL to fetch and extract."`
	Mode     string `json:"mode,omitempty" jsonschema:"Fetch mode: auto (direct HTTP with Gemini URL Context fallback), http (direct HTTP only), or gemini_url_context."`
	MaxChars int    `json:"max_chars,omitempty" jsonschema:"Maximum characters to return (defaults to server max_chars setting)."`
	Offset   int    `json:"offset,omitempty" jsonschema:"Character offset for paginating through truncated pages (default 0)."`
	Model    string `json:"model,omitempty" jsonschema:"Optional Gemini model override when using gemini_url_context mode or fallback."`
}

// DeepResearchArgs defines the input schema for the deep_research MCP tool.
type DeepResearchArgs struct {
	Query          string   `json:"query" jsonschema:"The research topic or complex question to investigate."`
	Depth          string   `json:"depth,omitempty" jsonschema:"Research depth preset: quick, standard (default), or deep."`
	Domains        []string `json:"domains,omitempty" jsonschema:"Optional list of domains to restrict or prefer."`
	ExcludeDomains []string `json:"exclude_domains,omitempty" jsonschema:"Optional list of domains to exclude."`
	Model          string   `json:"model,omitempty" jsonschema:"Optional Gemini model override for planning and synthesis."`
}

// New creates and configures the MCP server with web_search, read_url, and deep_research.
func New(deps Dependencies) *mcp.Server {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}

	server := mcp.NewServer(&mcp.Implementation{
		Name:    ServerName,
		Version: ServerVersion,
	}, nil)

	// 1. web_search
	mcp.AddTool(server, &mcp.Tool{
		Name: "web_search",
		Description: "Search the web using Gemini with Google Search grounding. Returns a citation-grounded summary with resolved canonical URLs, " +
			"and can optionally fetch the full readable Markdown content of the top N cited pages in the same call.",
	}, func(
		ctx context.Context,
		req *mcp.CallToolRequest,
		args WebSearchArgs,
	) (*mcp.CallToolResult, *gemini.SearchResult, error) {
		if strings.TrimSpace(args.Query) == "" {
			return nil, nil, errors.New("query is required")
		}
		fetchTopN := args.FetchTopN
		if fetchTopN < 0 {
			fetchTopN = 0
		}
		if fetchTopN > 10 {
			fetchTopN = 10
		}
		maxChars := args.MaxChars
		if maxChars <= 0 && deps.Config != nil {
			maxChars = deps.Config.MaxCharsPerPage
		}

		res, err := deps.Search.Search(ctx, gemini.SearchRequest{
			Query:          args.Query,
			Domains:        args.Domains,
			ExcludeDomains: args.ExcludeDomains,
			Recency:        args.Recency,
			FetchTopN:      fetchTopN,
			MaxChars:       maxChars,
			Model:          args.Model,
		})
		if err != nil {
			return nil, nil, err
		}

		md := formatSearchMarkdown(res)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: md}},
		}, res, nil
	})

	// 2. read_url
	mcp.AddTool(server, &mcp.Tool{
		Name: "read_url",
		Description: "Fetch and extract the full readable Markdown content of a specific web page. " +
			"Uses direct SSRF-safe HTTP + readability extraction by default, supports offset pagination for long pages, " +
			"and can fall back to or explicitly use Gemini's URL Context tool (e.g., for PDFs or restricted pages).",
	}, func(
		ctx context.Context,
		req *mcp.CallToolRequest,
		args ReadURLArgs,
	) (*mcp.CallToolResult, *fetch.PageResult, error) {
		if strings.TrimSpace(args.URL) == "" {
			return nil, nil, errors.New("url is required")
		}
		maxChars := args.MaxChars
		if maxChars <= 0 && deps.Config != nil {
			maxChars = deps.Config.MaxCharsPerPage
		}
		if maxChars <= 0 {
			maxChars = config.DefaultMaxCharsPerPage
		}
		offset := args.Offset
		if offset < 0 {
			offset = 0
		}

		mode := strings.ToLower(strings.TrimSpace(args.Mode))
		if mode == "" {
			mode = "auto"
		}

		var page *fetch.PageResult
		var err error
		pageReq := fetch.PageRequest{
			URL:      args.URL,
			Offset:   offset,
			MaxChars: maxChars,
		}
		urlCtxParams := urlContextReadParams{
			search:   deps.Search,
			rawURL:   args.URL,
			model:    args.Model,
			offset:   offset,
			maxChars: maxChars,
		}

		switch mode {
		case "http":
			page, err = deps.Fetcher.FetchPage(ctx, pageReq)
		case "gemini_url_context":
			page, err = readViaGeminiURLContext(ctx, urlCtxParams)
		case "auto":
			page, err = deps.Fetcher.FetchPage(ctx, pageReq)
			if err != nil && !errors.Is(err, fetch.ErrBlockedScheme) && !errors.Is(err, fetch.ErrBlockedHost) {
				logger.Debug("direct HTTP fetch failed, falling back to Gemini URL Context", "url", args.URL, "error", err)
				fbPage, fbErr := readViaGeminiURLContext(ctx, urlCtxParams)
				if fbErr == nil {
					page = fbPage
					err = nil
				}
			}
		default:
			return nil, nil, fmt.Errorf("invalid mode %q: must be auto, http, or gemini_url_context", mode)
		}

		if err != nil {
			return nil, nil, err
		}

		md := formatPageMarkdown(page)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: md}},
		}, page, nil
	})

	// 3. deep_research
	mcp.AddTool(server, &mcp.Tool{
		Name: "deep_research",
		Description: "Run a structured multi-step web research workflow powered by ADK-Go (Planner -> Parallel Search/Fetch -> Gap-Fill -> Synthesizer). " +
			"Emits MCP progress notifications and returns a comprehensive citation-grounded report.",
	}, func(
		ctx context.Context,
		req *mcp.CallToolRequest,
		args DeepResearchArgs,
	) (*mcp.CallToolResult, *research.Result, error) {
		if strings.TrimSpace(args.Query) == "" {
			return nil, nil, errors.New("query is required")
		}

		var token any
		if req != nil && req.Params != nil {
			token = req.Params.GetProgressToken()
		}

		onProgress := func(
			step float64,
			total float64,
			message string,
		) {
			if token == nil || req == nil || req.Session == nil {
				return
			}
			if err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
				ProgressToken: token,
				Progress:      step,
				Total:         total,
				Message:       message,
			}); err != nil {
				logger.Debug("failed to send progress notification", "error", err)
			}
		}

		res, err := deps.Research.Run(ctx, research.Request{
			Query:          args.Query,
			Depth:          args.Depth,
			Domains:        args.Domains,
			ExcludeDomains: args.ExcludeDomains,
			Model:          args.Model,
		}, onProgress)
		if err != nil {
			return nil, nil, err
		}

		md := formatResearchMarkdown(res)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: md}},
		}, res, nil
	})

	return server
}

type urlContextReadParams struct {
	search   SearchService
	rawURL   string
	model    string
	offset   int
	maxChars int
}

func readViaGeminiURLContext(ctx context.Context, p urlContextReadParams) (*fetch.PageResult, error) {
	if p.search == nil {
		return nil, errors.New("gemini URL context service is not configured")
	}
	res, err := p.search.ReadURLContext(ctx, p.rawURL, p.model)
	if err != nil {
		return nil, err
	}
	slice, total, truncated, nextOffset := fetch.SliceText(res.Content, p.offset, p.maxChars)
	return &fetch.PageResult{
		URL:        p.rawURL,
		FinalURL:   p.rawURL,
		Content:    slice,
		TotalChars: total,
		Offset:     p.offset,
		Returned:   utf8.RuneCountInString(slice),
		Truncated:  truncated,
		NextOffset: nextOffset,
		Source:     "gemini_url_context",
		Cached:     res.Cached,
	}, nil
}

// BearerAuthMiddleware protects an HTTP handler with a static Bearer token.
// When token is empty, requests pass through unmodified.
func BearerAuthMiddleware(token string, next http.Handler) http.Handler {
	token = strings.TrimSpace(token)
	if token == "" {
		return next
	}
	expected := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := []byte(r.Header.Get("Authorization"))
		if len(got) != len(expected) || subtle.ConstantTimeCompare(got, expected) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="mcp"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func formatSearchMarkdown(res *gemini.SearchResult) string {
	var sb strings.Builder
	sb.WriteString("## Summary\n\n")
	sb.WriteString(res.Summary)
	sb.WriteString("\n")

	if len(res.Citations) > 0 {
		sb.WriteString("\n## Sources\n\n")
		for _, c := range res.Citations {
			title := c.Title
			if title == "" {
				title = c.URL
			}
			sb.WriteString(fmt.Sprintf("%d. [%s](%s)\n", c.Index, title, c.URL))
		}
	}

	if len(res.Pages) > 0 {
		sb.WriteString("\n## Fetched Page Context\n")
		for _, p := range res.Pages {
			sb.WriteString("\n")
			sb.WriteString(formatPageMarkdown(p))
		}
	}

	if len(res.FetchErrors) > 0 {
		sb.WriteString("\n## Page Fetch Errors\n\n")
		for _, fe := range res.FetchErrors {
			sb.WriteString(fmt.Sprintf("- %s: %s\n", fe.URL, fe.Error))
		}
	}
	return strings.TrimSpace(sb.String())
}

func formatPageMarkdown(p *fetch.PageResult) string {
	var sb strings.Builder
	title := p.Title
	if title == "" {
		title = p.FinalURL
	}
	sb.WriteString(fmt.Sprintf("### %s\n\n", title))
	sb.WriteString(fmt.Sprintf("- URL: %s\n", p.FinalURL))
	sb.WriteString(fmt.Sprintf("- Source: %s (cached: %v)\n", p.Source, p.Cached))
	sb.WriteString(fmt.Sprintf("- Characters: %d-%d of %d\n\n", p.Offset, p.Offset+p.Returned, p.TotalChars))
	sb.WriteString(p.Content)
	sb.WriteString("\n")
	if p.Truncated {
		sb.WriteString(fmt.Sprintf("\n[Truncated: %d characters remaining. Call read_url with offset=%d to continue.]\n", p.TotalChars-p.NextOffset, p.NextOffset))
	}
	return strings.TrimSpace(sb.String())
}

func formatResearchMarkdown(res *research.Result) string {
	var sb strings.Builder
	sb.WriteString(res.Report)
	sb.WriteString("\n")

	if len(res.Citations) > 0 {
		sb.WriteString("\n## Sources\n\n")
		for _, c := range res.Citations {
			title := c.Title
			if title == "" {
				title = c.URL
			}
			sb.WriteString(fmt.Sprintf("%d. [%s](%s)\n", c.Index, title, c.URL))
		}
	}

	sb.WriteString(fmt.Sprintf("\n---\nDepth: %s | Sub-queries: %d | Pages read: %d | Gap-fill rounds: %d | Model: %s\n",
		res.Depth, len(res.SubQueries), res.PagesRead, res.GapRounds, res.Model))
	return strings.TrimSpace(sb.String())
}
