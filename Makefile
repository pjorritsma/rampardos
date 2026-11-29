.PHONY: build run test test-integration test-coverage clean tidy fmt lint \
       docker-build docker-push docker-compose-up docker-compose-down \
       docker-compose-logs setup-dirs help fetch-ffi build-go-renderer clean-ffi

# Binary name
BINARY_NAME=rampardos
BUILD_DIR=bin
GO_DIR=rampardos

# Go parameters
GOCMD=go
GOBUILD=$(GOCMD) build
GOTEST=$(GOCMD) test
GOCLEAN=$(GOCMD) clean
GOMOD=$(GOCMD) mod
GOFMT=gofmt

# Build flags
GIT_COMMIT=$(shell git rev-parse HEAD 2>/dev/null || echo "unknown")
LDFLAGS=-ldflags="-w -s -X github.com/lenisko/rampardos/internal/version.gitCommitFromLdflags=$(GIT_COMMIT)"

# Docker
DOCKER_IMAGE=ghcr.io/lenisko/rampardos
DOCKER_TAG=latest
# linux/arm64 disabled while the FFI build runs under QEMU emulation —
# see comment in .github/workflows/docker-build.yml.
DOCKER_PLATFORMS=linux/amd64

# In-process Go renderer — see plan in
# docs/superpowers/plans/2026-05-01-in-process-go-renderer.md.
# MLN_FFI_VERSION is the upstream release the native library comes from.
# It MUST stay in sync with the ARG in the Dockerfile and with the binding
# version in rampardos/go.mod — the Docker build asserts the go.mod side,
# so a drift fails the build rather than linking a library the binding was
# not built against. It defaults to the binding version in go.mod, so the
# library fetch-ffi downloads always matches the binding that links it.
MLN_FFI_VERSION ?= $(shell sed -n 's/.*maplibre-native-ffi v//p' $(GO_DIR)/go.mod)
MLN_FFI_DIR_HOST ?= $(HOME)/dev/maplibre-native-ffi

# Default target
all: build

## build: Build the binary. On Linux this is build-go-renderer (run fetch-ffi
##        first); elsewhere it builds without the renderer, which is Linux-only.
ifeq ($(shell uname -s),Linux)
build: build-go-renderer
else
build:
	@echo "Building $(BINARY_NAME) without the renderer (Linux only; serve maps from Docker)..."
	@mkdir -p $(BUILD_DIR)
	cd $(GO_DIR) && $(GOBUILD) -trimpath $(LDFLAGS) -o ../$(BUILD_DIR)/$(BINARY_NAME) ./cmd/server
	@echo "Binary: $(BUILD_DIR)/$(BINARY_NAME)"
endif

## build-fast: Same as build
build-fast: build

## build-linux, build-all: Not supported. A cross-compile cannot link the
##        renderer, which needs CGO and the target's libmaplibre-native-c.so.
build-linux build-all:
	@echo "$@: the renderer needs CGO and libmaplibre-native-c.so for the target." >&2
	@echo "Use 'make docker-build', or 'make fetch-ffi build-go-renderer' on Linux." >&2
	@exit 1

## run: Build and run locally with sensible defaults
run: build
	./start.sh

## test: Run Go tests (no Node/maplibre required)
test:
	cd $(GO_DIR) && $(GOTEST) -tags mln_pkgconfig ./...

## test-integration: Run integration tests (needs the FFI and Mesa; see fetch-ffi, or scripts/rtest.sh for Docker)
test-integration:
	cd $(GO_DIR) && PKG_CONFIG_PATH=$(MLN_FFI_DIR_HOST)/install/share/pkgconfig CGO_ENABLED=1 \
	  $(GOTEST) -tags renderer_integration,mln_pkgconfig ./internal/services/renderer/ -v -timeout 60s

## test-coverage: Run tests with coverage report
test-coverage:
	cd $(GO_DIR) && $(GOTEST) -tags mln_pkgconfig -coverprofile=coverage.out ./...
	cd $(GO_DIR) && $(GOCMD) tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report: $(GO_DIR)/coverage.html"

## clean: Remove build artifacts and caches
clean:
	$(GOCLEAN)
	rm -rf $(BUILD_DIR)
	rm -f $(GO_DIR)/coverage.out $(GO_DIR)/coverage.html

## fetch-ffi: Download upstream's published libmaplibre-native-c.so (Linux only)
fetch-ffi:
	MLN_FFI_VERSION=$(MLN_FFI_VERSION) MLN_FFI_DIR_HOST=$(MLN_FFI_DIR_HOST) ./scripts/fetch-mln-ffi.sh

## build-go-renderer: Build rampardos against the fetched FFI (Linux only). Run fetch-ffi first.
build-go-renderer:
	@test -f $(MLN_FFI_DIR_HOST)/install/lib/libmaplibre-native-c.so || \
	  (echo "FFI not present. Run 'make fetch-ffi' first." >&2 && exit 1)
	@mkdir -p $(BUILD_DIR)
	cd $(GO_DIR) && \
	  PKG_CONFIG_PATH=$(MLN_FFI_DIR_HOST)/install/share/pkgconfig \
	  CGO_ENABLED=1 \
	  $(GOBUILD) -trimpath $(LDFLAGS) -tags nodynamic,mln_pkgconfig -o ../$(BUILD_DIR)/$(BINARY_NAME) ./cmd/server

## clean-ffi: Remove the host FFI build directory ($MLN_FFI_DIR_HOST)
clean-ffi:
	rm -rf $(MLN_FFI_DIR_HOST)

## tidy: Tidy and verify Go dependencies
tidy:
	cd $(GO_DIR) && $(GOMOD) tidy
	cd $(GO_DIR) && $(GOMOD) verify

## fmt: Format Go code
fmt:
	$(GOFMT) -s -w $(GO_DIR)

## lint: Run golangci-lint. Must run on Linux with CGO — see .golangci.yml.
lint:
	@which golangci-lint > /dev/null || (echo "Install: brew install golangci-lint" && exit 1)
	@[ "$$(go env GOOS)" = "linux" ] || echo "WARNING: not Linux — GOOS-constrained files are not analysed, and helpers they use are reported as unused."
	cd $(GO_DIR) && CGO_ENABLED=1 golangci-lint run

## docker-build: Build multi-arch Docker image locally
docker-build:
	docker buildx build \
		--platform $(DOCKER_PLATFORMS) \
		--tag $(DOCKER_IMAGE):$(DOCKER_TAG) \
		.

## docker-build-local: Build for current platform only (faster)
docker-build-local:
	docker build -t $(DOCKER_IMAGE):local .

## docker-push: Build and push multi-arch image to registry
docker-push:
	docker buildx build \
		--platform $(DOCKER_PLATFORMS) \
		--tag $(DOCKER_IMAGE):$(DOCKER_TAG) \
		--push \
		.

## docker-compose-up: Start with docker-compose
docker-compose-up:
	docker compose up -d

## docker-compose-down: Stop docker-compose
docker-compose-down:
	docker compose down

## docker-compose-logs: View docker-compose logs
docker-compose-logs:
	docker compose logs -f

## setup-dirs: Create required directories
setup-dirs:
	@mkdir -p Cache/Tile Cache/Static Cache/StaticMulti Cache/Marker Cache/Regeneratable
	@mkdir -p TileServer/Fonts TileServer/Styles TileServer/Datasets
	@mkdir -p Templates Markers Temp

## help: Show this help
help:
	@echo "Usage: make [target]"
	@echo ""
	@echo "Targets:"
	@sed -n 's/^##//p' $(MAKEFILE_LIST) | column -t -s ':' | sed -e 's/^/ /'
