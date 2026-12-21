VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
GO ?= go
IMAGE ?= t3-usage-hub:local
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildDate=$(BUILD_DATE)

.PHONY: build test vet fmt run docker-build docker-up docker-down docker-logs test-docker

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/t3-usage-hub ./cmd/t3-usage-hub

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w .

run:
	$(GO) run ./cmd/t3-usage-hub serve --config config/config.yaml

docker-build:
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILD_DATE=$(BUILD_DATE) -t $(IMAGE) .

docker-up:
	docker compose up -d --build

docker-down:
	docker compose down

docker-logs:
	docker compose logs -f --tail=100

test-docker:
	docker run --rm -v "$(CURDIR)":/src -v t3-usage-hub-gomod:/go/pkg/mod -v t3-usage-hub-gocache:/root/.cache/go-build -w /src golang:1.25-alpine sh -c 'go test ./...'
