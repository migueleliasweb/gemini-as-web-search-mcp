package mcpserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/config"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/fetch"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/gemini"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/research"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type stubSearch struct{}

func (stubSearch) Search(_ context.Context, req gemini.SearchRequest) (*gemini.SearchResult, error) {
	return &gemini.SearchResult{
		Query:   req.Query,
		Model:   "gemini-4-hydrogen",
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
		Model:      "gemini-4-hydrogen",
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
	srv := New(Dependencies{
		Config:   &config.Config{MaxCharsPerPage: 20000},
		Search:   stubSearch{},
		Fetcher:  stubFetcher{failHTTP: true},
		Research: stubResearch{},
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
