package metrics_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/metrics"
)

func TestRegistry_RecordAndRenderPrometheus(t *testing.T) {
	reg := metrics.NewRegistry()

	reg.RecordToolCall(metrics.ToolCallRecord{
		Tool:          "web_search",
		Status:        "ok",
		Model:         "gemini-helium",
		ThinkingLevel: "minimal",
		Cached:        false,
		Duration:      350 * time.Millisecond,
		ResultBytes:   2048,
	})
	reg.RecordToolCall(metrics.ToolCallRecord{
		Tool:          "web_search",
		Status:        "ok",
		Model:         "gemini-helium",
		ThinkingLevel: "minimal",
		Cached:        false,
		Duration:      150 * time.Millisecond,
		ResultBytes:   512,
	})

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}

	body := rec.Body.String()
	expectedSubstrings := []string{
		`mcp_tool_calls_total{cached="false",model="gemini-helium",status="ok",thinking_level="minimal",tool="web_search"} 2`,
		`mcp_tool_duration_seconds_count{cached="false",model="gemini-helium",status="ok",thinking_level="minimal",tool="web_search"} 2`,
		`mcp_tool_duration_seconds_sum{cached="false",model="gemini-helium",status="ok",thinking_level="minimal",tool="web_search"} 0.5`,
		`mcp_tool_result_bytes_count{cached="false",model="gemini-helium",status="ok",thinking_level="minimal",tool="web_search"} 2`,
		`mcp_tool_result_bytes_sum{cached="false",model="gemini-helium",status="ok",thinking_level="minimal",tool="web_search"} 2560`,
	}
	for _, want := range expectedSubstrings {
		if !strings.Contains(body, want) {
			t.Errorf("rendered metrics missing %q\nfull output:\n%s", want, body)
		}
	}
}
