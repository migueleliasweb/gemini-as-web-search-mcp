package research

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/fetch"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/gemini"
)

type mockBackend struct {
	searchCalls atomic.Int32
	jsonCalls   atomic.Int32
}

func (m *mockBackend) Search(_ context.Context, req gemini.SearchRequest) (*gemini.SearchResult, error) {
	n := m.searchCalls.Add(1)
	return &gemini.SearchResult{
		Query:   req.Query,
		Model:   req.Model,
		Summary: "Grounded summary for " + req.Query,
		Citations: []gemini.Citation{
			{Index: 1, Title: "Source for " + req.Query, URL: "https://example.com/source-" + string(rune('a'+n-1))},
		},
		Pages: []*fetch.PageResult{
			{
				URL:      "https://example.com/source-" + string(rune('a'+n-1)),
				FinalURL: "https://example.com/source-" + string(rune('a'+n-1)),
				Title:    "Source " + req.Query,
				Content:  "Full page text for " + req.Query,
			},
		},
	}, nil
}

func (m *mockBackend) GenerateText(_ context.Context, req gemini.GenerateRequest) (string, error) {
	if !strings.Contains(req.Prompt, "Numbered Sources") {
		return "", nil
	}
	return "# Research Report\n\nSynthesized findings citing [1] and [2].", nil
}

func (m *mockBackend) GenerateJSON(
	_ context.Context,
	_ gemini.GenerateRequest,
	out any,
) error {
	call := m.jsonCalls.Add(1)
	if call == 1 {
		// Planner output
		raw := `{"sub_queries": ["query one", "query two"]}`
		return json.Unmarshal([]byte(raw), out)
	}
	// Gap analysis output: request one follow-up query on first round
	raw := `{"sufficient": false, "follow_up_queries": ["gap query three"]}`
	return json.Unmarshal([]byte(raw), out)
}

func TestADKResearchWorkflowStandardDepth(t *testing.T) {
	backend := &mockBackend{}
	wf := NewWorkflow(WorkflowConfig{
		Backend:      backend,
		DefaultModel: "gemini-4-neon",
		SearchModel:  "gemini-4-hydrogen",
		Timeout:      30 * time.Second,
	})

	var progressSteps []float64
	res, err := wf.Run(context.Background(), Request{
		Query: "How does MCP work in Go?",
		Depth: "standard",
	}, func(
		step float64,
		total float64,
		message string,
	) {
		progressSteps = append(progressSteps, step)
	})
	if err != nil {
		t.Fatalf("Workflow.Run: %v", err)
	}

	if res.Depth != "standard" {
		t.Errorf("got depth %q, want standard", res.Depth)
	}
	if len(res.SubQueries) != 3 {
		t.Errorf("expected 3 sub-queries (2 planned + 1 gap-fill), got %v", res.SubQueries)
	}
	if res.GapRounds != 1 {
		t.Errorf("expected 1 gap round, got %d", res.GapRounds)
	}
	if len(res.Citations) != 3 {
		t.Errorf("expected 3 deduplicated citations, got %d", len(res.Citations))
	}
	if res.PagesRead != 3 {
		t.Errorf("expected 3 pages read, got %d", res.PagesRead)
	}
	if !strings.Contains(res.Report, "Synthesized findings") {
		t.Errorf("unexpected report: %q", res.Report)
	}
	if len(progressSteps) < 4 {
		t.Errorf("expected progress updates across all 4 phases, got %v", progressSteps)
	}
}
