GO ?= go
BINARY := gemini-web-search-mcp
CMD := ./cmd/gemini-web-search-mcp
CHART := ./charts/gemini-as-web-search-mcp
CONTAINER_ENGINE ?= $(shell command -v podman >/dev/null 2>&1 && echo podman || echo docker)
HELM_IMAGE ?= docker.io/alpine/helm:latest

.PHONY: build test vet tidy clean container-build docker podman helm-lint helm-template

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

container-build:
	$(CONTAINER_ENGINE) build -t $(BINARY):latest .

docker:
	docker build -t $(BINARY):latest .

podman:
	podman build -t $(BINARY):latest .

helm-lint:
	@if command -v helm >/dev/null 2>&1; then \
		helm lint $(CHART); \
	else \
		$(CONTAINER_ENGINE) run --rm -v "$(CURDIR):/workspace:ro,Z" -w /workspace $(HELM_IMAGE) lint $(CHART); \
	fi

helm-template:
	@if command -v helm >/dev/null 2>&1; then \
		helm template $(BINARY) $(CHART); \
	else \
		$(CONTAINER_ENGINE) run --rm -v "$(CURDIR):/workspace:ro,Z" -w /workspace $(HELM_IMAGE) template $(BINARY) $(CHART); \
	fi
