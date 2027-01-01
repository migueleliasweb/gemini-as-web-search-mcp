package config_test

import (
	"testing"
	"time"

	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/config"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

func loadConfig(
	t *testing.T,
	args []string,
) (*config.Config, error) {
	t.Helper()

	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	config.BindFlags(fs)
	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	return config.Load(viper.New(), fs)
}

func TestLoad_DefaultsAndAPIKey(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "test-gemini-key")
	t.Setenv("GOOGLE_API_KEY", "")

	cfg, err := loadConfig(t, nil)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if cfg.APIKey != "test-gemini-key" {
		t.Errorf("APIKey = %q, want %q", cfg.APIKey, "test-gemini-key")
	}
	if cfg.Transport != config.DefaultTransport {
		t.Errorf("Transport = %q, want %q", cfg.Transport, config.DefaultTransport)
	}
	if cfg.Addr != config.DefaultHTTPAddr {
		t.Errorf("Addr = %q, want %q", cfg.Addr, config.DefaultHTTPAddr)
	}
	if cfg.SearchModel != config.DefaultSearchModel {
		t.Errorf("SearchModel = %q, want %q", cfg.SearchModel, config.DefaultSearchModel)
	}
	if cfg.SearchThinkingLevel != config.DefaultSearchThinkingLevel {
		t.Errorf("SearchThinkingLevel = %q, want %q", cfg.SearchThinkingLevel, config.DefaultSearchThinkingLevel)
	}
	if cfg.URLContextThinkingLevel != config.DefaultURLContextThinkingLevel {
		t.Errorf("URLContextThinkingLevel = %q, want %q", cfg.URLContextThinkingLevel, config.DefaultURLContextThinkingLevel)
	}
	if !cfg.CacheEnabled {
		t.Errorf("CacheEnabled = false, want true")
	}
	if cfg.MetricsEnabled {
		t.Errorf("MetricsEnabled = true, want false")
	}
	if cfg.UserAgent != config.DefaultUserAgent {
		t.Errorf("UserAgent = %q, want %q", cfg.UserAgent, config.DefaultUserAgent)
	}
}

func TestLoad_GoogleAPIKeyFallback(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "fallback-google-key")

	cfg, err := loadConfig(t, nil)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if cfg.APIKey != "fallback-google-key" {
		t.Errorf("APIKey = %q, want %q", cfg.APIKey, "fallback-google-key")
	}
}

func TestLoad_EnvAndFlagPrecedence(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "test-key")
	t.Setenv("MCP_TRANSPORT", "http")
	t.Setenv("MCP_ADDR", "0.0.0.0:9090")
	t.Setenv("MCP_AUTH_TOKEN", "env-token")
	t.Setenv("CACHE_ENABLED", "false")
	t.Setenv("CACHE_TTL", "30m")
	t.Setenv("FETCH_USER_AGENT", "custom-agent/2.0")

	cfg, err := loadConfig(t, []string{
		"--addr=127.0.0.1:7070",
		"--log-level=debug",
		"--metrics",
	})
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if cfg.Transport != "http" {
		t.Errorf("Transport = %q, want %q", cfg.Transport, "http")
	}
	if cfg.Addr != "127.0.0.1:7070" {
		t.Errorf("Addr = %q, want %q (flag should override env)", cfg.Addr, "127.0.0.1:7070")
	}
	if cfg.AuthToken != "env-token" {
		t.Errorf("AuthToken = %q, want %q", cfg.AuthToken, "env-token")
	}
	if cfg.CacheEnabled {
		t.Errorf("CacheEnabled = true, want false")
	}
	if cfg.CacheTTL != 30*time.Minute {
		t.Errorf("CacheTTL = %v, want %v", cfg.CacheTTL, 30*time.Minute)
	}
	if cfg.UserAgent != "custom-agent/2.0" {
		t.Errorf("UserAgent = %q, want %q", cfg.UserAgent, "custom-agent/2.0")
	}
	if cfg.LogLevel != "debug" {
		t.Errorf("LogLevel = %q, want %q", cfg.LogLevel, "debug")
	}
	if !cfg.MetricsEnabled {
		t.Errorf("MetricsEnabled = false, want true")
	}
}

func TestLoad_VertexAIValidation(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")

	if _, err := loadConfig(t, []string{"--vertex-ai"}); err == nil {
		t.Fatal("expected error when --vertex-ai is set without project")
	}

	cfg, err := loadConfig(t, []string{
		"--vertex-ai",
		"--vertex-project=my-gcp-project",
	})
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if !cfg.UseVertexAI || cfg.VertexProject != "my-gcp-project" || cfg.VertexLocation != config.DefaultVertexLocation {
		t.Errorf("unexpected vertex config: %+v", cfg)
	}
}

func TestLoad_ThinkingLevels(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "test-key")
	t.Setenv("GEMINI_SEARCH_THINKING_LEVEL", "low")
	t.Setenv("GEMINI_URL_CONTEXT_THINKING_LEVEL", "medium")

	cfg, err := loadConfig(t, nil)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if cfg.SearchThinkingLevel != "low" {
		t.Errorf("SearchThinkingLevel = %q, want %q", cfg.SearchThinkingLevel, "low")
	}
	if cfg.URLContextThinkingLevel != "medium" {
		t.Errorf("URLContextThinkingLevel = %q, want %q", cfg.URLContextThinkingLevel, "medium")
	}

	if _, err := loadConfig(t, []string{"--search-thinking-level=invalid"}); err == nil {
		t.Fatal("expected error for invalid --search-thinking-level")
	}
	if _, err := loadConfig(t, []string{"--url-context-thinking-level=invalid"}); err == nil {
		t.Fatal("expected error for invalid --url-context-thinking-level")
	}
}
