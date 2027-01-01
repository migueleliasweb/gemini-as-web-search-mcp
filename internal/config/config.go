package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

const (
	DefaultSearchModel             = "gemini-helium"
	DefaultURLContextModel         = "gemini-helium"
	DefaultResearchModel           = "gemini-4-neon"
	DefaultSearchThinkingLevel     = "minimal"
	DefaultURLContextThinkingLevel = "minimal"
	DefaultVertexLocation          = "us-central1"
	DefaultUserAgent               = "gemini-as-web-search-mcp/1.0"

	DefaultHTTPAddr        = "127.0.0.1:8080"
	DefaultCacheTTL        = 15 * time.Minute
	DefaultCacheMaxBytes   = 256 * 1024 * 1024 // 256 MiB
	DefaultFetchTimeout    = 15 * time.Second
	DefaultFetchMaxBytes   = 5 * 1024 * 1024 // 5 MiB
	DefaultMaxCharsPerPage = 20000
	DefaultResearchTimeout = 3 * time.Minute
	DefaultTransport       = "stdio"
	DefaultLogLevel        = "info"
	DefaultLogFormat       = "text"
	DefaultCacheSubdirName = "gemini-web-search-mcp"
)

// Config holds all runtime configuration for the MCP server.
type Config struct {
	// Gemini backend configuration
	APIKey         string
	UseVertexAI    bool
	VertexProject  string
	VertexLocation string

	// Per-capability default models
	SearchModel             string
	SearchThinkingLevel     string
	URLContextModel         string
	URLContextThinkingLevel string
	ResearchModel           string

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

	// Logging & observability settings (logs always written to stderr)
	LogLevel       string // "debug", "info", "warn", "error"
	LogFormat      string // "text" or "json"
	MetricsEnabled bool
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

// BindFlags registers all CLI flags on the given FlagSet.
func BindFlags(flags *pflag.FlagSet) {
	flags.String("transport", DefaultTransport, "MCP transport: stdio or http")
	flags.String("addr", DefaultHTTPAddr, "Listen address for Streamable HTTP transport")
	flags.String("auth-token", "", "Optional Bearer token for Streamable HTTP transport")
	flags.Bool("vertex-ai", false, "Use Vertex AI backend instead of Gemini Developer API")
	flags.String("vertex-project", "", "GCP project ID for Vertex AI")
	flags.String("vertex-location", DefaultVertexLocation, "GCP location for Vertex AI")
	flags.String("search-model", DefaultSearchModel, "Default Gemini model for web_search")
	flags.String("search-thinking-level", DefaultSearchThinkingLevel, "Thinking level for web_search: minimal, low, medium, high, xhigh (empty for model default)")
	flags.String("url-context-model", DefaultURLContextModel, "Default Gemini model for read_url URL Context mode")
	flags.String("url-context-thinking-level", DefaultURLContextThinkingLevel, "Thinking level for read_url URL Context mode: minimal, low, medium, high, xhigh (empty for model default)")
	flags.String("research-model", DefaultResearchModel, "Default Gemini model for deep_research")
	flags.Bool("cache", true, "Enable disk-backed cache")
	flags.String("cache-dir", DefaultCacheDir(), "Directory for disk-backed cache")
	flags.Duration("cache-ttl", DefaultCacheTTL, "Default TTL for cached entries")
	flags.Int64("cache-max-bytes", DefaultCacheMaxBytes, "Maximum disk cache size in bytes")
	flags.Duration("fetch-timeout", DefaultFetchTimeout, "HTTP fetch timeout per URL")
	flags.Int64("fetch-max-bytes", DefaultFetchMaxBytes, "Maximum HTTP response body size in bytes")
	flags.Int("max-chars", DefaultMaxCharsPerPage, "Default maximum characters returned per fetched page")
	flags.Bool("allow-private-ips", false, "Allow fetching private/loopback IPs (for local development only)")
	flags.Duration("research-timeout", DefaultResearchTimeout, "Maximum wall-clock timeout for deep_research")
	flags.String("log-level", DefaultLogLevel, "Log level: debug, info, warn, error")
	flags.String("log-format", DefaultLogFormat, "Log format: text or json")
	flags.Bool("metrics", false, "Enable Prometheus metrics endpoint (/metrics in HTTP mode)")
}

// envBindings maps Viper config keys to their corresponding environment variable names.
// When multiple env vars are listed, the first non-empty one wins.
var envBindings = map[string][]string{
	"api-key":                    {"GEMINI_API_KEY", "GOOGLE_API_KEY"},
	"vertex-ai":                  {"GOOGLE_GENAI_USE_VERTEXAI"},
	"vertex-project":             {"GOOGLE_CLOUD_PROJECT"},
	"vertex-location":            {"GOOGLE_CLOUD_LOCATION"},
	"search-model":               {"GEMINI_SEARCH_MODEL"},
	"search-thinking-level":      {"GEMINI_SEARCH_THINKING_LEVEL"},
	"url-context-model":          {"GEMINI_URL_CONTEXT_MODEL"},
	"url-context-thinking-level": {"GEMINI_URL_CONTEXT_THINKING_LEVEL"},
	"research-model":             {"GEMINI_RESEARCH_MODEL"},
	"transport":                  {"MCP_TRANSPORT"},
	"addr":                       {"MCP_ADDR"},
	"auth-token":                 {"MCP_AUTH_TOKEN"},
	"cache":                      {"CACHE_ENABLED"},
	"cache-dir":                  {"CACHE_DIR"},
	"cache-ttl":                  {"CACHE_TTL"},
	"cache-max-bytes":            {"CACHE_MAX_BYTES"},
	"fetch-timeout":              {"FETCH_TIMEOUT"},
	"fetch-max-bytes":            {"FETCH_MAX_BYTES"},
	"max-chars":                  {"MAX_CHARS_PER_PAGE"},
	"allow-private-ips":          {"ALLOW_PRIVATE_IPS"},
	"fetch-user-agent":           {"FETCH_USER_AGENT"},
	"research-timeout":           {"RESEARCH_TIMEOUT"},
	"log-level":                  {"LOG_LEVEL"},
	"log-format":                 {"LOG_FORMAT"},
	"metrics":                    {"METRICS_ENABLED"},
}

// Load binds CLI flags and environment variables into Viper, builds a Config,
// and validates it. CLI flags take precedence over environment variables.
func Load(v *viper.Viper, flags *pflag.FlagSet) (*Config, error) {
	v.SetDefault("fetch-user-agent", DefaultUserAgent)

	if err := v.BindPFlags(flags); err != nil {
		return nil, fmt.Errorf("bind flags: %w", err)
	}

	for key, envVars := range envBindings {
		args := append([]string{key}, envVars...)
		if err := v.BindEnv(args...); err != nil {
			return nil, fmt.Errorf("bind env %s: %w", key, err)
		}
	}

	cfg := &Config{
		APIKey:                  strings.TrimSpace(v.GetString("api-key")),
		UseVertexAI:             v.GetBool("vertex-ai"),
		VertexProject:           strings.TrimSpace(v.GetString("vertex-project")),
		VertexLocation:          strings.TrimSpace(v.GetString("vertex-location")),
		SearchModel:             strings.TrimSpace(v.GetString("search-model")),
		SearchThinkingLevel:     strings.TrimSpace(v.GetString("search-thinking-level")),
		URLContextModel:         strings.TrimSpace(v.GetString("url-context-model")),
		URLContextThinkingLevel: strings.TrimSpace(v.GetString("url-context-thinking-level")),
		ResearchModel:           strings.TrimSpace(v.GetString("research-model")),
		Transport:               strings.TrimSpace(v.GetString("transport")),
		Addr:                    strings.TrimSpace(v.GetString("addr")),
		AuthToken:               strings.TrimSpace(v.GetString("auth-token")),
		CacheEnabled:            v.GetBool("cache"),
		CacheDir:                strings.TrimSpace(v.GetString("cache-dir")),
		CacheTTL:                v.GetDuration("cache-ttl"),
		CacheMaxBytes:           v.GetInt64("cache-max-bytes"),
		FetchTimeout:            v.GetDuration("fetch-timeout"),
		FetchMaxBytes:           v.GetInt64("fetch-max-bytes"),
		MaxCharsPerPage:         v.GetInt("max-chars"),
		AllowPrivateIPs:         v.GetBool("allow-private-ips"),
		UserAgent:               strings.TrimSpace(v.GetString("fetch-user-agent")),
		ResearchTimeout:         v.GetDuration("research-timeout"),
		LogLevel:                strings.TrimSpace(v.GetString("log-level")),
		LogFormat:               strings.TrimSpace(v.GetString("log-format")),
		MetricsEnabled:          v.GetBool("metrics"),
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
	var err error
	if c.SearchThinkingLevel, err = validateThinkingLevel("search", c.SearchThinkingLevel); err != nil {
		return err
	}
	if c.URLContextThinkingLevel, err = validateThinkingLevel("url context", c.URLContextThinkingLevel); err != nil {
		return err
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

func validateThinkingLevel(name, level string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(level))
	switch normalized {
	case "", "minimal", "low", "medium", "high", "xhigh":
		return normalized, nil
	default:
		return "", fmt.Errorf("invalid %s thinking level %q: must be one of minimal, low, medium, high, xhigh, or empty", name, level)
	}
}
