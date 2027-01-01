PROJECT_NAME := homeplane-allocator
VERSION ?= v0.1.0

GO ?= go
GOLANGCI_LINT ?= golangci-lint
GOLANGCILINT_VERSION ?= 2.15.0
DOCKER ?= docker

PLATFORM_OS ?= linux
PLATFORM_ARCH ?= arm64
PLATFORMS ?= linux/amd64,linux/arm64
# Images are published to ghcr.io. Override REGISTRY to build against
# another one.
REGISTRY ?= ghcr.io/homeplaneio
IMAGE ?= $(REGISTRY)/$(PROJECT_NAME):$(VERSION)
IMAGE_DIR := cluster/images/$(PROJECT_NAME)
BIN_DIR := $(IMAGE_DIR)/bin/$(PLATFORM_OS)_$(PLATFORM_ARCH)

.PHONY: all build test vet lint run reviewable image image.push clean

all: build

build:
	$(GO) build ./...

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

lint:
	$(GOLANGCI_LINT) run

reviewable: vet lint test
	$(GO) mod tidy

# Run locally against the current kubeconfig (MVP: no in-cluster deployment).
run:
	$(GO) run ./cmd/allocator

# Local single-arch image, loaded into the docker daemon.
image:
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 GOOS=$(PLATFORM_OS) GOARCH=$(PLATFORM_ARCH) $(GO) build -o $(BIN_DIR)/allocator ./cmd/allocator
	$(DOCKER) buildx build --platform=$(PLATFORM_OS)/$(PLATFORM_ARCH) --load -t $(IMAGE) $(IMAGE_DIR)

# Multi-arch build + push (CI): one binary per target platform, one manifest.
image.push:
	@for p in $$(echo $(PLATFORMS) | tr ',' ' '); do \
		os=$${p%/*}; arch=$${p#*/}; \
		mkdir -p $(IMAGE_DIR)/bin/$${os}_$${arch}; \
		echo "building $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -o $(IMAGE_DIR)/bin/$${os}_$${arch}/allocator ./cmd/allocator; \
	done
	$(DOCKER) buildx build --platform=$(PLATFORMS) --push -t $(IMAGE) $(IMAGE_DIR)

clean:
	rm -rf $(IMAGE_DIR)/bin
