FROM docker.io/library/golang:1.27 AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/gemini-web-search-mcp ./cmd/gemini-web-search-mcp

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /out/gemini-web-search-mcp /usr/local/bin/gemini-web-search-mcp

EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/gemini-web-search-mcp"]
CMD ["--transport=http", "--addr=0.0.0.0:8080"]
