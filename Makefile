VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
BIN_DIR ?= bin
WEBDIST_DIR := internal/api/webdist

SERVER_LDFLAGS := -s -w
AGENT_LDFLAGS := -s -w -X main.version=$(VERSION)

.DEFAULT_GOAL := build-all
.PHONY: build-ui build-agent build-server build-all test clean

## Build the React + TypeScript + ECharts SPA and sync cleanly into internal/api/webdist/
build-ui:
	npm --prefix web run build
	rm -rf $(WEBDIST_DIR)
	mkdir -p $(WEBDIST_DIR)
	cp -R web/dist/. $(WEBDIST_DIR)/

## Cross-compile static zero-dependency Linux push agent binaries (amd64 and arm64)
build-agent:
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="$(AGENT_LDFLAGS)" -o $(BIN_DIR)/servermonitor-agent-linux-amd64 ./cmd/agent
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="$(AGENT_LDFLAGS)" -o $(BIN_DIR)/servermonitor-agent-linux-arm64 ./cmd/agent

## Build the static control server binary with the freshly built SPA embedded via go:embed
build-server: build-ui
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -trimpath -ldflags="$(SERVER_LDFLAGS)" -o $(BIN_DIR)/servermonitor-server ./cmd/server

## Build UI, Linux agent binaries, and embedded control server binary
build-all: build-ui build-agent build-server

## Run all Go tests (with race detector) and Vitest frontend tests
test:
	go test -race ./...
	npm --prefix web test -- --run

## Remove build artifacts and restore minimal SPA embed placeholder if internal/api exists
clean:
	rm -rf $(BIN_DIR) web/dist
	@if [ -d internal/api ]; then \
		rm -rf $(WEBDIST_DIR) && mkdir -p $(WEBDIST_DIR) && \
		printf '<!DOCTYPE html>\n<html lang="zh-CN">\n<head>\n  <meta charset="UTF-8" />\n  <meta name="viewport" content="width=device-width, initial-scale=1.0" />\n  <title>ServerMonitor</title>\n</head>\n<body>\n  <div id="root">ServerMonitor UI bundle not built yet. Run <code>make build-ui</code>.</div>\n</body>\n</html>\n' > $(WEBDIST_DIR)/index.html; \
	fi
