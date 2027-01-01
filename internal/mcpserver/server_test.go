package mcpserver

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/config"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/fetch"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/gemini"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/metrics"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/research"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type stubSearch struct{}

func (stubSearch) Search(_ context.Context, req gemini.SearchRequest) (*gemini.SearchResult, error) {
	return &gemini.SearchResult{
		Query:   req.Query,
		Model:   "gemini-helium",
		Summary: "Summary for " + req.Query,
		Citations: []gemini.Citation{
			{Index: 1, Title: "Example", URL: "https://example.com"},
		},
	}, nil
}

func (stubSearch) ReadURLContext(
	_ context.Context,
	targetURL string,
	model string,
) (*gemini.URLContextResult, error) {
	return &gemini.URLContextResult{
		URL:        targetURL,
		Model:      "gemini-helium",
		Content:    "Extracted via Gemini URL Context from " + targetURL,
		TotalChars: 42,
	}, nil
}

type stubFetcher struct {
	failHTTP bool
}

func (s stubFetcher) FetchPage(_ context.Context, req fetch.PageRequest) (*fetch.PageResult, error) {
	if s.failHTTP {
		return nil, errors.New("403 forbidden")
	}
	return &fetch.PageResult{
		URL:        req.URL,
		FinalURL:   req.URL,
		Title:      "Stub Page",
		Content:    "Stub markdown content",
		TotalChars: 21,
		Offset:     req.Offset,
		Returned:   21,
		Source:     "http",
	}, nil
}

type stubResearch struct{}

func (stubResearch) Run(
	_ context.Context,
	req research.Request,
	onProgress research.ProgressFunc,
) (*research.Result, error) {
	if onProgress != nil {
		onProgress(1, 4, "Planning")
		onProgress(4, 4, "Done")
	}
	return &research.Result{
		Query:      req.Query,
		Depth:      "quick",
		Model:      "gemini-4-neon",
		Report:     "Deep research report for " + req.Query,
		SubQueries: []string{req.Query},
		Citations:  []gemini.Citation{{Index: 1, Title: "Ref", URL: "https://example.com/ref"}},
		PagesRead:  1,
	}, nil
}

func TestMCPServerToolsEndToEnd(t *testing.T) {
	ctx := context.Background()
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	reg := metrics.NewRegistry()

	srv := New(Dependencies{
		Config: &config.Config{
			MaxCharsPerPage:         20000,
			SearchModel:             "gemini-helium",
			SearchThinkingLevel:     "minimal",
			URLContextModel:         "gemini-helium",
			URLContextThinkingLevel: "minimal",
			ResearchModel:           "gemini-4-neon",
		},
		Search:   stubSearch{},
		Fetcher:  stubFetcher{failHTTP: true},
		Research: stubResearch{},
		Metrics:  reg,
		Logger:   logger,
	})

	t1, t2 := mcp.NewInMemoryTransports()
	serverSession, err := srv.Connect(ctx, t1, nil)
	if err != nil {
		t.Fatalf("server.Connect: %v", err)
	}
	defer serverSession.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v1"}, nil)
	clientSession, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer clientSession.Close()

	// 1. List tools
	listed, err := clientSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(listed.Tools) != 3 {
		t.Fatalf("expected 3 tools, got %d", len(listed.Tools))
	}

	// 2. Call web_search
	searchRes, err := clientSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "golang mcp"},
	})
	if err != nil {
		t.Fatalf("CallTool web_search: %v", err)
	}
	if searchRes.StructuredContent == nil {
		t.Error("expected StructuredContent from web_search")
	}
	text := searchRes.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "Summary for golang mcp") {
		t.Errorf("unexpected web_search text: %q", text)
	}

	// 3. Call read_url (auto mode falls back to Gemini URL Context when HTTP fails)
	readRes, err := clientSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "read_url",
		Arguments: map[string]any{"url": "https://example.com/paper.pdf"},
	})
	if err != nil {
		t.Fatalf("CallTool read_url: %v", err)
	}
	readText := readRes.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(readText, "Extracted via Gemini URL Context") {
		t.Errorf("expected URL Context fallback, got %q", readText)
	}

	// 4. Call deep_research
	resRes, err := clientSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "deep_research",
		Arguments: map[string]any{"query": "ADK Go workflows", "depth": "quick"},
	})
	if err != nil {
		t.Fatalf("CallTool deep_research: %v", err)
	}
	resText := resRes.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(resText, "Deep research report for ADK Go workflows") {
		t.Errorf("unexpected deep_research text: %q", resText)
	}

	// 5. Verify per-call logs include query_type, query, result_bytes, and elapsed
	logs := logBuf.String()
	for _, want := range []string{
		`query_type=web_search`,
		`query="golang mcp"`,
		`query_type=read_url`,
		`query=https://example.com/paper.pdf`,
		`query_type=deep_research`,
		`query="ADK Go workflows"`,
		`result_bytes=`,
		`elapsed_ms=`,
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs missing %q\nlogs:\n%s", want, logs)
		}
	}

	// 6. Verify Prometheus metrics record tool/model/thinking_level and exclude query text
	mReq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	mRec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(mRec, mReq)
	metricsBody := mRec.Body.String()
	for _, want := range []string{
		`mcp_tool_calls_total{cached="false",model="gemini-helium",status="ok",thinking_level="minimal",tool="web_search"} 1`,
		`mcp_tool_calls_total{cached="false",model="gemini-helium",status="ok",thinking_level="minimal",tool="read_url"} 1`,
		`mcp_tool_calls_total{cached="false",model="gemini-4-neon",status="ok",thinking_level="default",tool="deep_research"} 1`,
	} {
		if !strings.Contains(metricsBody, want) {
			t.Errorf("metrics missing %q\nbody:\n%s", want, metricsBody)
		}
	}
	if strings.Contains(metricsBody, "golang mcp") || strings.Contains(metricsBody, "paper.pdf") {
		t.Errorf("metrics must not contain query text:\n%s", metricsBody)
	}
}

func TestBearerAuthMiddleware(t *testing.T) {
	h := BearerAuthMiddleware("secret-token", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req1 := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	rr1 := httptest.NewRecorder()
	h.ServeHTTP(rr1, req1)
	if rr1.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rr1.Code)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req2.Header.Set("Authorization", "Bearer secret-token")
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req2)
	if rr2.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid token, got %d", rr2.Code)
	}
}
