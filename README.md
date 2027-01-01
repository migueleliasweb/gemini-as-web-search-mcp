# gemini-as-web-search-mcp

A Go Model Context Protocol (MCP) server that exposes web search, full-page context fetching, and multi-step research to AI agents using Gemini models, Google's GenAI SDK, and ADK-Go.

## Features

- **Tools**
  - `web_search`: Grounded web search using Gemini with Google Search, canonical redirect URL resolution, optional domain/recency filters, and optional concurrent fetching of the top N cited pages.
  - `read_url`: Full-context page fetcher using direct HTTP + readability HTML-to-Markdown extraction with pagination (`offset` and `max_chars`), plus Gemini URL Context fallback/mode for PDFs or restricted pages.
  - `deep_research`: Structured ADK-Go research workflow (Planner, parallel Search/Fetch, optional Gap-Fill loop, Synthesizer) with MCP progress notifications and configurable depth presets (`quick`, `standard`, `deep`).
- **Dual Output Format**: Returns readable Markdown with resolved citations in `TextContent` alongside typed JSON in MCP `structuredContent`.
- **Flexible Backends & Models**: Supports both the Gemini Developer API (`GEMINI_API_KEY`) and Vertex AI (ADC), with per-capability default models and optional per-call overrides.
- **Transports & Auth**: Runs over `stdio` by default for local clients, or Streamable HTTP (`--transport http`) with optional Bearer token authentication (`MCP_AUTH_TOKEN`).
- **Security & Caching**: Built-in SSRF protection (blocks non-HTTP(S) schemes and private/loopback/metadata IP ranges at dial time), response size/timeout limits, and a gzipped disk-backed cache with a slim in-memory pointer index (TTL + LRU disk size eviction).
- **Observability**: Structured per-call logs to `stderr` (tool type, query/URL, model, thinking level, result size, and elapsed time) and Prometheus metrics (`mcp_tool_calls_total`, `mcp_tool_duration_seconds`, `mcp_tool_result_bytes` labeled by tool, model, thinking level, status, and cache hit) exposed at `/metrics` in HTTP mode.

## Dependencies

This project intentionally relies on minimal external dependencies, keeping the binary small and easy to audit. Its main direct dependencies are:

- [`google.golang.org/genai`](https://pkg.go.dev/google.golang.org/genai) — Google GenAI Go SDK for Gemini search grounding and URL Context
- [`google.golang.org/adk/v2`](https://pkg.go.dev/google.golang.org/adk/v2) — Agent Development Kit (ADK-Go) for the multi-step `deep_research` workflow
- [`github.com/modelcontextprotocol/go-sdk`](https://pkg.go.dev/github.com/modelcontextprotocol/go-sdk) — Official Go MCP SDK (`stdio` and Streamable HTTP transports)
- [`codeberg.org/readeck/go-readability/v2`](https://codeberg.org/readeck/go-readability) & [`github.com/JohannesKaufmann/html-to-markdown/v2`](https://github.com/JohannesKaufmann/html-to-markdown) — Readable article extraction and HTML-to-Markdown conversion for `read_url`
- [`github.com/spf13/cobra`](https://github.com/spf13/cobra) & [`github.com/spf13/viper`](https://github.com/spf13/viper) — CLI flag and environment variable management
- [`github.com/prometheus/client_golang`](https://github.com/prometheus/client_golang) — Prometheus metrics exposition (`/metrics`)

## Quick Start

### Using `go install`

```bash
go install github.com/migueleliasweb/gemini-as-web-search-mcp/cmd/gemini-web-search-mcp@latest
GEMINI_API_KEY="your-gemini-api-key" gemini-web-search-mcp
```

Ensure `$(go env GOPATH)/bin` (or `$GOBIN`) is in your `PATH`.

To force an upgrade to the latest commit (bypassing the Go module proxy cache):

```bash
GOPROXY=direct go install github.com/migueleliasweb/gemini-as-web-search-mcp/cmd/gemini-web-search-mcp@latest
```

### Using `make`

```bash
make build
GEMINI_API_KEY="your-gemini-api-key" ./bin/gemini-web-search-mcp
```

### Streamable HTTP Mode

To run in Streamable HTTP mode locally (replace `gemini-web-search-mcp` with `./bin/gemini-web-search-mcp` if built with `make`):

```bash
GEMINI_API_KEY="your-gemini-api-key" \
MCP_AUTH_TOKEN="your-bearer-token" \
gemini-web-search-mcp --transport=http --addr=127.0.0.1:8080
```

### Key Configuration

All options can be set via environment variables or CLI flags (flags take precedence):

| Environment Variable | Flag | Default | Description |
| --- | --- | --- | --- |
| `GEMINI_API_KEY` | - | - | API key for Gemini Developer API (also reads `GOOGLE_API_KEY`) |
| `GOOGLE_GENAI_USE_VERTEXAI` | `--vertex-ai` | `false` | Use Vertex AI with Application Default Credentials |
| `GOOGLE_CLOUD_PROJECT` | `--vertex-project` | - | GCP project ID when Vertex AI is enabled |
| `GOOGLE_CLOUD_LOCATION` | `--vertex-location` | `us-central1` | GCP region when Vertex AI is enabled |
| `GEMINI_SEARCH_MODEL` | `--search-model` | `gemini-helium` | Default model for `web_search` |
| `GEMINI_SEARCH_THINKING_LEVEL` | `--search-thinking-level` | `minimal` | Thinking level for `web_search` (`minimal`, `low`, `medium`, `high`, `xhigh`, or empty for model default) |
| `GEMINI_URL_CONTEXT_MODEL` | `--url-context-model` | `gemini-helium` | Default model for `read_url` URL Context mode |
| `GEMINI_URL_CONTEXT_THINKING_LEVEL` | `--url-context-thinking-level` | `minimal` | Thinking level for `read_url` URL Context mode (`minimal`, `low`, `medium`, `high`, `xhigh`, or empty for model default) |
| `GEMINI_RESEARCH_MODEL` | `--research-model` | `gemini-4-neon` | Default model for `deep_research` |
| `MCP_TRANSPORT` | `--transport` | `stdio` | Transport mode: `stdio` or `http` |
| `MCP_ADDR` | `--addr` | `127.0.0.1:8080` | Listen address for Streamable HTTP mode |
| `MCP_AUTH_TOKEN` | `--auth-token` | - | Optional static Bearer token for `/mcp` |
| `CACHE_DIR` | `--cache-dir` | `$XDG_CACHE_HOME/gemini-web-search-mcp` | Directory for gzipped disk cache files |
| `CACHE_TTL` | `--cache-ttl` | `15m` | Cache entry TTL |
| `CACHE_MAX_BYTES` | `--cache-max-bytes` | `268435456` | Maximum disk cache size in bytes (256 MiB) |
| `LOG_LEVEL` / `LOG_FORMAT` | `--log-level` / `--log-format` | `info` / `text` | Structured logging to `stderr` (`text` or `json`) |
| `METRICS_ENABLED` | `--metrics` | `false` | Enable Prometheus metrics exposition at `/metrics` in HTTP mode |

### Metrics

Prometheus metrics are disabled by default and can be enabled with `--metrics` (or `METRICS_ENABLED=true`) when running in HTTP mode (`--transport=http`), exposing a `/metrics` endpoint:

| Metric | Type | Description |
| --- | --- | --- |
| `mcp_tool_calls_total` | Counter | Total number of MCP tool calls |
| `mcp_tool_duration_seconds` | Histogram | Elapsed duration of MCP tool calls in seconds |
| `mcp_tool_result_bytes` | Histogram | Size of MCP tool results in bytes |

All metrics carry the labels `tool`, `status` (`ok` / `error`), `model`, `thinking_level`, and `cached` (`true` / `false`). Query text and URLs are intentionally excluded from metric labels to keep cardinality bounded (they are logged to `stderr` instead).

## Deploying to Kubernetes

### Using Helm (Recommended)

A Helm v3 chart is available in [charts/gemini-as-web-search-mcp](charts/gemini-as-web-search-mcp) with hardened defaults, pluggable cache storage (`emptyDir`, `existingClaim`, `custom`, or `none`), and optional, independent integrations for **Cilium** and **Istio** (which can be enabled individually or together).

```bash
kubectl create secret generic gemini-web-search-mcp-secrets \
  --from-literal=GEMINI_API_KEY="your-gemini-api-key" \
  --from-literal=MCP_AUTH_TOKEN="your-bearer-token"

helm upgrade --install gemini-web-search-mcp ./charts/gemini-as-web-search-mcp \
  --set secrets.existingSecret=gemini-web-search-mcp-secrets
```

Enable optional **Cilium** (`CiliumNetworkPolicy` + Gateway API `HTTPRoute`) and/or **Istio** (`VirtualService`, `DestinationRule`, `PeerAuthentication`, `AuthorizationPolicy`, `ServiceEntry`):

```bash
helm upgrade --install gemini-web-search-mcp ./charts/gemini-as-web-search-mcp \
  --set secrets.existingSecret=gemini-web-search-mcp-secrets \
  --set cilium.networkPolicy.enabled=true \
  --set istio.enabled=true \
  --set istio.peerAuthentication.enabled=true \
  --set istio.destinationRule.enabled=true \
  --set istio.virtualService.enabled=true
```

When both Cilium and Istio are enabled, `CiliumNetworkPolicy` automatically allows `istiod` xDS (`15012`) and Envoy sidecar probe/metrics ports (`15021`, `15090`).

### Using Plain Manifests

An example `Deployment` and `Service` manifest (Streamable HTTP mode, non-root container, `/healthz` probes, and `emptyDir` cache volume) is available in [docs/kubernetes.yaml](docs/kubernetes.yaml).

```bash
kubectl create secret generic gemini-web-search-mcp-secrets \
  --from-literal=GEMINI_API_KEY="your-gemini-api-key" \
  --from-literal=MCP_AUTH_TOKEN="your-bearer-token"

kubectl apply -f docs/kubernetes.yaml
```

MCP clients inside the cluster can connect to `http://gemini-web-search-mcp.<namespace>.svc.cluster.local/mcp` with `Authorization: Bearer <MCP_AUTH_TOKEN>`. For Vertex AI instead of `GEMINI_API_KEY`, configure Workload Identity on the Pod's `ServiceAccount` and set `GOOGLE_GENAI_USE_VERTEXAI=true`, `GOOGLE_CLOUD_PROJECT`, and `GOOGLE_CLOUD_LOCATION` (or `config.vertexAI.enabled=true` in the Helm chart).
