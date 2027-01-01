package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/cache"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/config"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/fetch"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/gemini"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/mcpserver"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/metrics"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/research"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cmd := newRootCmd()
	if err := cmd.ExecuteContext(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	v := viper.New()

	cmd := &cobra.Command{
		Use:           "gemini-web-search-mcp",
		Short:         "MCP server exposing web search, URL reading, and deep research via Gemini",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(v, cmd.Flags())
			if err != nil {
				return err
			}
			return run(cmd.Context(), cfg)
		},
	}

	config.BindFlags(cmd.Flags())
	return cmd
}

func run(ctx context.Context, cfg *config.Config) error {
	logger := newLogger(cfg.LogLevel, cfg.LogFormat)

	var store cache.Store = cache.NopCache{}
	if cfg.CacheEnabled {
		dc, err := cache.NewDiskCache(cfg.CacheDir, cfg.CacheTTL, cfg.CacheMaxBytes)
		if err != nil {
			return fmt.Errorf("initialize disk cache: %w", err)
		}
		store = dc
		stats := dc.Stats()
		logger.Info("disk cache initialized",
			"dir", cfg.CacheDir,
			"entries", stats.Entries,
			"bytes", stats.TotalBytes,
			"max_bytes", stats.MaxBytes,
		)
	}

	fetcher := fetch.New(fetch.Config{
		Timeout:         cfg.FetchTimeout,
		MaxBytes:        cfg.FetchMaxBytes,
		DefaultMaxChars: cfg.MaxCharsPerPage,
		AllowPrivateIPs: cfg.AllowPrivateIPs,
		UserAgent:       cfg.UserAgent,
		CacheTTL:        cfg.CacheTTL,
	}, store, logger)

	geminiClient, err := gemini.NewClient(ctx, gemini.ClientOptions{
		Config:  cfg,
		Fetcher: fetcher,
		Cache:   store,
		Logger:  logger,
	})
	if err != nil {
		return err
	}

	researchWorkflow := research.NewWorkflow(research.WorkflowConfig{
		Backend:      geminiClient,
		DefaultModel: cfg.ResearchModel,
		SearchModel:  cfg.SearchModel,
		Timeout:      cfg.ResearchTimeout,
		Logger:       logger,
	})

	var reg *metrics.Registry
	if cfg.MetricsEnabled {
		reg = metrics.NewRegistry()
	}

	server := mcpserver.New(mcpserver.Dependencies{
		Config:   cfg,
		Search:   geminiClient,
		Fetcher:  fetcher,
		Research: researchWorkflow,
		Metrics:  reg,
		Logger:   logger,
	})

	switch cfg.Transport {
	case "stdio":
		logger.Info("starting MCP server over stdio",
			"search_model", cfg.SearchModel,
			"search_thinking_level", thinkingLevelDisplay(cfg.SearchThinkingLevel),
			"url_context_model", cfg.URLContextModel,
			"url_context_thinking_level", thinkingLevelDisplay(cfg.URLContextThinkingLevel),
			"research_model", cfg.ResearchModel,
			"vertex_ai", cfg.UseVertexAI,
		)
		return server.Run(ctx, &mcp.StdioTransport{})

	case "http":
		return runHTTP(ctx, httpServerOptions{
			cfg:     cfg,
			server:  server,
			metrics: reg,
			logger:  logger,
		})

	default:
		return fmt.Errorf("unsupported transport: %s", cfg.Transport)
	}
}

type httpServerOptions struct {
	cfg     *config.Config
	server  *mcp.Server
	metrics *metrics.Registry
	logger  *slog.Logger
}

func runHTTP(ctx context.Context, opts httpServerOptions) error {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return opts.server
	}, &mcp.StreamableHTTPOptions{})

	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpserver.BearerAuthMiddleware(opts.cfg.AuthToken, mcpHandler))
	if opts.metrics != nil {
		mux.Handle("/metrics", opts.metrics.Handler())
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})

	httpServer := &http.Server{
		Addr:              opts.cfg.Addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		opts.logger.Info("starting MCP server over Streamable HTTP",
			"addr", opts.cfg.Addr,
			"auth_enabled", opts.cfg.AuthToken != "",
			"metrics_enabled", opts.cfg.MetricsEnabled,
			"search_model", opts.cfg.SearchModel,
			"search_thinking_level", thinkingLevelDisplay(opts.cfg.SearchThinkingLevel),
			"url_context_model", opts.cfg.URLContextModel,
			"url_context_thinking_level", thinkingLevelDisplay(opts.cfg.URLContextThinkingLevel),
			"research_model", opts.cfg.ResearchModel,
			"vertex_ai", opts.cfg.UseVertexAI,
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		opts.logger.Info("shutting down HTTP server")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpServer.Shutdown(shutdownCtx)
	}
}

func newLogger(levelStr, formatStr string) *slog.Logger {
	var level slog.Level
	switch strings.ToLower(strings.TrimSpace(levelStr)) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{Level: level}
	// Always write logs to stderr so stdout stays clean for stdio JSON-RPC frames.
	var handler slog.Handler
	if strings.ToLower(strings.TrimSpace(formatStr)) == "json" {
		handler = slog.NewJSONHandler(os.Stderr, opts)
	} else {
		handler = slog.NewTextHandler(os.Stderr, opts)
	}
	return slog.New(handler)
}

func thinkingLevelDisplay(level string) string {
	if level == "" {
		return "default"
	}
	return level
}
