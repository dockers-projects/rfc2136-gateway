REPO ?= ghcr.io/dockers-projects
PRJ ?= rfc2136-gateway
GATEWAY ?= gateway
TAG ?= 0.3.0
RUNTIME ?= podman
DEV_BUILD_IMG ?= golang:1.27.4-bookworm
IMAGE ?= $(REPO)/$(PRJ):$(TAG)

.PHONY: help tidy build test race coverage vet lint golangci-lint gateway-image image push-images chart

help: ## Display available targets
	@awk 'BEGIN {FS = ":.*##"; print "Usage: make <target>"} /^[a-zA-Z_0-9-]+:.*##/ {printf "  %-20s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

tidy: ## Resolve and vendor Go dependencies
	go mod tidy
	go mod download
	go mod vendor

build: tidy ## Build the Gateway binary
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -o bin/$(GATEWAY) ./cmd/gateway

test: ## Run tests with coverage
	go test ./... -coverprofile=coverage.out -covermode=atomic

race: ## Test with the race detector
	go test -race ./...

coverage: test ## Print coverage
	go tool cover -func=coverage.out

vet: ## Run go vet
	go vet ./...

lint: vet ## Run Go checks

golangci-lint: ## Run golangci-lint
	golangci-lint run

gateway-image: ## Build the Gateway container image
	$(RUNTIME) build -f $(GATEWAY).Dockerfile -t $(IMAGE) . --build-arg build_img=$(DEV_BUILD_IMG)

image: gateway-image ## Alias for gateway-image

push-images: ## Push a previously built image
	$(RUNTIME) push $(IMAGE)

chart: ## Lint the optional Helm chart
	helm lint chart/gateway
