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

## Quick Start

```bash
make build
GEMINI_API_KEY="your-gemini-api-key" ./bin/gemini-web-search-mcp
```

To run in Streamable HTTP mode locally:

```bash
GEMINI_API_KEY="your-gemini-api-key" \
MCP_AUTH_TOKEN="your-bearer-token" \
./bin/gemini-web-search-mcp --transport=http --addr=127.0.0.1:8080
```

### Key Configuration

All options can be set via environment variables or CLI flags (flags take precedence):

| Environment Variable | Flag | Default | Description |
| --- | --- | --- | --- |
| `GEMINI_API_KEY` | - | - | API key for Gemini Developer API (also reads `GOOGLE_API_KEY`) |
| `GOOGLE_GENAI_USE_VERTEXAI` | `--vertex-ai` | `false` | Use Vertex AI with Application Default Credentials |
| `GOOGLE_CLOUD_PROJECT` | `--vertex-project` | - | GCP project ID when Vertex AI is enabled |
| `GOOGLE_CLOUD_LOCATION` | `--vertex-location` | `us-central1` | GCP region when Vertex AI is enabled |
| `GEMINI_SEARCH_MODEL` | `--search-model` | `gemini-4-hydrogen` | Default model for `web_search` |
| `GEMINI_URL_CONTEXT_MODEL` | `--url-context-model` | `gemini-4-hydrogen` | Default model for `read_url` URL Context mode |
| `GEMINI_RESEARCH_MODEL` | `--research-model` | `gemini-4-neon` | Default model for `deep_research` |
| `MCP_TRANSPORT` | `--transport` | `stdio` | Transport mode: `stdio` or `http` |
| `MCP_ADDR` | `--addr` | `127.0.0.1:8080` | Listen address for Streamable HTTP mode |
| `MCP_AUTH_TOKEN` | `--auth-token` | - | Optional static Bearer token for `/mcp` |
| `CACHE_DIR` | `--cache-dir` | `$XDG_CACHE_HOME/gemini-web-search-mcp` | Directory for gzipped disk cache files |
| `CACHE_TTL` | `--cache-ttl` | `15m` | Cache entry TTL |
| `CACHE_MAX_BYTES` | `--cache-max-bytes` | `268435456` | Maximum disk cache size in bytes (256 MiB) |
| `LOG_LEVEL` / `LOG_FORMAT` | `--log-level` / `--log-format` | `info` / `text` | Structured logging to `stderr` (`text` or `json`) |

## Deploying to Kubernetes

To run the MCP server as an internal service in Kubernetes, start it in Streamable HTTP mode bound to `0.0.0.0:8080`, inject credentials via a `Secret`, and mount an `emptyDir` volume for the disk cache.

### 1. Create the Secret

```bash
kubectl create secret generic gemini-web-search-mcp-secrets \
  --from-literal=GEMINI_API_KEY="your-gemini-api-key" \
  --from-literal=MCP_AUTH_TOKEN="your-bearer-token"
```

### 2. Apply Deployment and Service

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: gemini-web-search-mcp
  labels:
    app: gemini-web-search-mcp
spec:
  replicas: 2
  selector:
    matchLabels:
      app: gemini-web-search-mcp
  template:
    metadata:
      labels:
        app: gemini-web-search-mcp
    spec:
      securityContext:
        runAsNonRoot: true
        runAsUser: 65532
        runAsGroup: 65532
        fsGroup: 65532
      containers:
        - name: mcp-server
          image: ghcr.io/your-org/gemini-as-web-search-mcp:latest
          args:
            - "--transport=http"
            - "--addr=0.0.0.0:8080"
          ports:
            - name: http
              containerPort: 8080
              protocol: TCP
          readinessProbe:
            httpGet:
              path: /healthz
              port: http
            initialDelaySeconds: 2
            periodSeconds: 10
          livenessProbe:
            httpGet:
              path: /healthz
              port: http
            initialDelaySeconds: 5
            periodSeconds: 20
          env:
            - name: GEMINI_API_KEY
              valueFrom:
                secretKeyRef:
                  name: gemini-web-search-mcp-secrets
                  key: GEMINI_API_KEY
            - name: MCP_AUTH_TOKEN
              valueFrom:
                secretKeyRef:
                  name: gemini-web-search-mcp-secrets
                  key: MCP_AUTH_TOKEN
            - name: CACHE_DIR
              value: "/var/cache/gemini-web-search-mcp"
            - name: LOG_FORMAT
              value: "json"
          volumeMounts:
            - name: cache
              mountPath: /var/cache/gemini-web-search-mcp
          resources:
            requests:
              cpu: "100m"
              memory: "128Mi"
            limits:
              cpu: "500m"
              memory: "512Mi"
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities:
              drop:
                - ALL
      volumes:
        - name: cache
          emptyDir:
            sizeLimit: 512Mi
---
apiVersion: v1
kind: Service
metadata:
  name: gemini-web-search-mcp
  labels:
    app: gemini-web-search-mcp
spec:
  type: ClusterIP
  selector:
    app: gemini-web-search-mcp
  ports:
    - name: http
      port: 80
      targetPort: http
      protocol: TCP
```

MCP clients inside the cluster can connect to `http://gemini-web-search-mcp.<namespace>.svc.cluster.local/mcp` with `Authorization: Bearer <MCP_AUTH_TOKEN>`. For Vertex AI instead of `GEMINI_API_KEY`, configure Workload Identity on the Pod's `ServiceAccount` and set `GOOGLE_GENAI_USE_VERTEXAI=true`, `GOOGLE_CLOUD_PROJECT`, and `GOOGLE_CLOUD_LOCATION`.
