package metrics

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	// durationBuckets covers fast local cache hits (10ms) through long deep_research runs (3m).
	durationBuckets = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 180}
	// resultSizeBuckets covers response payloads from 256 B up to 1 MiB.
	resultSizeBuckets = []float64{256, 1024, 4096, 16384, 65536, 262144, 1048576}

	toolMetricLabels = []string{"tool", "status", "model", "thinking_level", "cached"}
)

// ToolCallRecord captures a single MCP tool invocation for metrics aggregation.
// Query text is intentionally excluded to keep metric label cardinality bounded.
type ToolCallRecord struct {
	Tool          string
	Status        string // "ok" or "error"
	Model         string
	ThinkingLevel string
	Cached        bool
	Duration      time.Duration
	ResultBytes   int
}

// Registry wraps a dedicated Prometheus registry for MCP tool metrics.
type Registry struct {
	reg         *prometheus.Registry
	calls       *prometheus.CounterVec
	durations   *prometheus.HistogramVec
	resultBytes *prometheus.HistogramVec
}

// NewRegistry creates a new Prometheus metrics Registry with MCP tool collectors registered.
func NewRegistry() *Registry {
	reg := prometheus.NewRegistry()

	calls := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "mcp_tool_calls_total",
		Help: "Total number of MCP tool calls.",
	}, toolMetricLabels)

	durations := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "mcp_tool_duration_seconds",
		Help:    "Elapsed duration of MCP tool calls in seconds.",
		Buckets: durationBuckets,
	}, toolMetricLabels)

	resultBytes := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "mcp_tool_result_bytes",
		Help:    "Size of MCP tool results in bytes.",
		Buckets: resultSizeBuckets,
	}, toolMetricLabels)

	reg.MustRegister(calls, durations, resultBytes)

	return &Registry{
		reg:         reg,
		calls:       calls,
		durations:   durations,
		resultBytes: resultBytes,
	}
}

// RecordToolCall records an MCP tool execution into Prometheus counters and histograms.
func (r *Registry) RecordToolCall(rec ToolCallRecord) {
	if r == nil {
		return
	}
	labels := prometheus.Labels{
		"tool":           nonEmptyOr(rec.Tool, "unknown"),
		"status":         nonEmptyOr(rec.Status, "ok"),
		"model":          nonEmptyOr(rec.Model, "none"),
		"thinking_level": nonEmptyOr(rec.ThinkingLevel, "none"),
		"cached":         strconv.FormatBool(rec.Cached),
	}

	r.calls.With(labels).Inc()
	r.durations.With(labels).Observe(math.Max(0, rec.Duration.Seconds()))
	r.resultBytes.With(labels).Observe(math.Max(0, float64(rec.ResultBytes)))
}

// Handler returns an http.Handler that serves metrics via promhttp.
func (r *Registry) Handler() http.Handler {
	return promhttp.HandlerFor(r.reg, promhttp.HandlerOpts{})
}

func nonEmptyOr(val, fallback string) string {
	if s := strings.TrimSpace(val); s != "" {
		return s
	}
	return fallback
}
