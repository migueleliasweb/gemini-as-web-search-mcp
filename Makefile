GO ?= go
BINARY := gemini-web-search-mcp
CMD := ./cmd/gemini-web-search-mcp

.PHONY: build test vet tidy clean docker

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o bin/$(BINARY) $(CMD)

test:
	$(GO) test -race -v ./...

vet:
	$(GO) vet ./...

tidy:
	$(GO) mod tidy

clean:
	rm -rf bin/

docker:
	docker build -t $(BINARY):latest .
