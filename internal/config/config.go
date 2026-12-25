package config

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultSearchModel     = "gemini-2.5-flash"
	DefaultURLContextModel = "gemini-2.5-flash"
	DefaultResearchModel   = "gemini-2.5-pro"

	DefaultHTTPAddr         = "127.0.0.1:8080"
	DefaultCacheTTL         = 15 * time.Minute
	DefaultCacheMaxBytes    = 256 * 1024 * 1024 // 256 MiB
	DefaultFetchTimeout     = 15 * time.Second
	DefaultFetchMaxBytes    = 5 * 1024 * 1024 // 5 MiB
	DefaultMaxCharsPerPage  = 20000
	DefaultResearchTimeout  = 3 * time.Minute
	DefaultTransport        = "stdio"
	DefaultLogLevel         = "info"
	DefaultLogFormat        = "text"
	DefaultCacheSubdirName  = "gemini-web-search-mcp"
)

// Config holds all runtime configuration for the MCP server.
type Config struct {
	// Gemini backend configuration
	APIKey         string
	UseVertexAI    bool
	VertexProject  string
	VertexLocation string

	// Per-capability default models
	SearchModel     string
	URLContextModel string
	ResearchModel   string

	// Transport & HTTP settings
	Transport string // "stdio" or "http"
	Addr      string
	AuthToken string

	// Disk cache settings
	CacheEnabled  bool
	CacheDir      string
	CacheTTL      time.Duration
	CacheMaxBytes int64

	// Fetch & SSRF settings
	FetchTimeout    time.Duration
	FetchMaxBytes   int64
	MaxCharsPerPage int
	AllowPrivateIPs bool
	UserAgent       string

	// Research workflow settings
	ResearchTimeout time.Duration

	// Logging settings (always written to stderr)
	LogLevel  string // "debug", "info", "warn", "error"
	LogFormat string // "text" or "json"
}

// DefaultCacheDir returns the XDG-compliant cache directory path.
func DefaultCacheDir() string {
	if xdg := os.Getenv("XDG_CACHE_HOME"); xdg != "" {
		return filepath.Join(xdg, DefaultCacheSubdirName)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", DefaultCacheSubdirName)
	}
	return filepath.Join(os.TempDir(), DefaultCacheSubdirName)
}

// Parse parses configuration from environment variables and CLI flags.
// CLI flags take precedence over environment variables.
func Parse(args []string) (*Config, error) {
	fs := flag.NewFlagSet("gemini-web-search-mcp", flag.ContinueOnError)

	cfg := &Config{
		APIKey:          envOr("GEMINI_API_KEY", os.Getenv("GOOGLE_API_KEY")),
		UseVertexAI:     envBool("GOOGLE_GENAI_USE_VERTEXAI", false),
		VertexProject:   os.Getenv("GOOGLE_CLOUD_PROJECT"),
		VertexLocation:  envOr("GOOGLE_CLOUD_LOCATION", "us-central1"),
		SearchModel:     envOr("GEMINI_SEARCH_MODEL", DefaultSearchModel),
		URLContextModel: envOr("GEMINI_URL_CONTEXT_MODEL", DefaultURLContextModel),
		ResearchModel:   envOr("GEMINI_RESEARCH_MODEL", DefaultResearchModel),
		Transport:       envOr("MCP_TRANSPORT", DefaultTransport),
		Addr:            envOr("MCP_ADDR", DefaultHTTPAddr),
		AuthToken:       os.Getenv("MCP_AUTH_TOKEN"),
		CacheEnabled:    envBool("CACHE_ENABLED", true),
		CacheDir:        envOr("CACHE_DIR", DefaultCacheDir()),
		CacheTTL:        envDuration("CACHE_TTL", DefaultCacheTTL),
		CacheMaxBytes:   envInt64("CACHE_MAX_BYTES", DefaultCacheMaxBytes),
		FetchTimeout:    envDuration("FETCH_TIMEOUT", DefaultFetchTimeout),
		FetchMaxBytes:   envInt64("FETCH_MAX_BYTES", DefaultFetchMaxBytes),
		MaxCharsPerPage: envInt("MAX_CHARS_PER_PAGE", DefaultMaxCharsPerPage),
		AllowPrivateIPs: envBool("ALLOW_PRIVATE_IPS", false),
		UserAgent:       envOr("FETCH_USER_AGENT", "gemini-as-web-search-mcp/1.0"),
		ResearchTimeout: envDuration("RESEARCH_TIMEOUT", DefaultResearchTimeout),
		LogLevel:        envOr("LOG_LEVEL", DefaultLogLevel),
		LogFormat:       envOr("LOG_FORMAT", DefaultLogFormat),
	}

	fs.StringVar(&cfg.Transport, "transport", cfg.Transport, "MCP transport: stdio or http")
	fs.StringVar(&cfg.Addr, "addr", cfg.Addr, "Listen address for Streamable HTTP transport")
	fs.StringVar(&cfg.AuthToken, "auth-token", cfg.AuthToken, "Optional Bearer token for Streamable HTTP transport")
	fs.BoolVar(&cfg.UseVertexAI, "vertex-ai", cfg.UseVertexAI, "Use Vertex AI backend instead of Gemini Developer API")
	fs.StringVar(&cfg.VertexProject, "vertex-project", cfg.VertexProject, "GCP project ID for Vertex AI")
	fs.StringVar(&cfg.VertexLocation, "vertex-location", cfg.VertexLocation, "GCP location for Vertex AI")
	fs.StringVar(&cfg.SearchModel, "search-model", cfg.SearchModel, "Default Gemini model for web_search")
	fs.StringVar(&cfg.URLContextModel, "url-context-model", cfg.URLContextModel, "Default Gemini model for read_url URL Context mode")
	fs.StringVar(&cfg.ResearchModel, "research-model", cfg.ResearchModel, "Default Gemini model for deep_research")
	fs.BoolVar(&cfg.CacheEnabled, "cache", cfg.CacheEnabled, "Enable disk-backed cache")
	fs.StringVar(&cfg.CacheDir, "cache-dir", cfg.CacheDir, "Directory for disk-backed cache")
	fs.DurationVar(&cfg.CacheTTL, "cache-ttl", cfg.CacheTTL, "Default TTL for cached entries")
	fs.Int64Var(&cfg.CacheMaxBytes, "cache-max-bytes", cfg.CacheMaxBytes, "Maximum disk cache size in bytes")
	fs.DurationVar(&cfg.FetchTimeout, "fetch-timeout", cfg.FetchTimeout, "HTTP fetch timeout per URL")
	fs.Int64Var(&cfg.FetchMaxBytes, "fetch-max-bytes", cfg.FetchMaxBytes, "Maximum HTTP response body size in bytes")
	fs.IntVar(&cfg.MaxCharsPerPage, "max-chars", cfg.MaxCharsPerPage, "Default maximum characters returned per fetched page")
	fs.BoolVar(&cfg.AllowPrivateIPs, "allow-private-ips", cfg.AllowPrivateIPs, "Allow fetching private/loopback IPs (for local development only)")
	fs.DurationVar(&cfg.ResearchTimeout, "research-timeout", cfg.ResearchTimeout, "Maximum wall-clock timeout for deep_research")
	fs.StringVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "Log level: debug, info, warn, error")
	fs.StringVar(&cfg.LogFormat, "log-format", cfg.LogFormat, "Log format: text or json")

	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

// Validate checks configuration invariants.
func (c *Config) Validate() error {
	c.Transport = strings.ToLower(strings.TrimSpace(c.Transport))
	if c.Transport != "stdio" && c.Transport != "http" {
		return fmt.Errorf("invalid transport %q: must be \"stdio\" or \"http\"", c.Transport)
	}
	if c.UseVertexAI {
		if strings.TrimSpace(c.VertexProject) == "" {
			return errors.New("GOOGLE_CLOUD_PROJECT (--vertex-project) is required when Vertex AI is enabled")
		}
		if strings.TrimSpace(c.VertexLocation) == "" {
			return errors.New("GOOGLE_CLOUD_LOCATION (--vertex-location) is required when Vertex AI is enabled")
		}
	} else if strings.TrimSpace(c.APIKey) == "" {
		return errors.New("GEMINI_API_KEY (or GOOGLE_API_KEY) is required when using the Gemini Developer API")
	}
	if c.FetchTimeout <= 0 {
		return errors.New("fetch timeout must be positive")
	}
	if c.FetchMaxBytes <= 0 {
		return errors.New("fetch max bytes must be positive")
	}
	if c.MaxCharsPerPage <= 0 {
		return errors.New("max chars per page must be positive")
	}
	if c.CacheEnabled && c.CacheMaxBytes <= 0 {
		return errors.New("cache max bytes must be positive when cache is enabled")
	}
	return nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envInt64(key string, fallback int64) int64 {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return fallback
	}
	return n
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}
