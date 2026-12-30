# Stage 1: Build React + TypeScript + ECharts SPA
FROM node:24-alpine AS ui-builder

WORKDIR /src/web

COPY web/package.json web/package-lock.json ./
RUN npm ci

COPY web/index.html web/tsconfig.json web/vite.config.ts ./
COPY web/src/ ./src/
RUN npm run build

# Stage 2: Build static Go control server (with embedded SPA) and static Linux agents
FROM golang:1.26-alpine AS go-builder

ARG VERSION=dev

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/

RUN rm -rf internal/api/webdist && mkdir -p internal/api/webdist
COPY --from=ui-builder /src/web/dist/ ./internal/api/webdist/

RUN mkdir -p /out/bin && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" \
      -o /out/servermonitor-server ./cmd/server && \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/bin/servermonitor-agent-linux-amd64 ./cmd/agent && \
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/bin/servermonitor-agent-linux-arm64 ./cmd/agent

# Stage 3: Minimal non-root runtime image
FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata && \
    addgroup -S servermonitor && \
    adduser -S -G servermonitor -h /app -s /sbin/nologin servermonitor && \
    mkdir -p /app/bin /data && \
    chown -R servermonitor:servermonitor /app /data

WORKDIR /app

COPY --from=go-builder --chown=servermonitor:servermonitor /out/servermonitor-server /app/servermonitor-server
COPY --from=go-builder --chown=servermonitor:servermonitor /out/bin/ /app/bin/

ENV DATA_DIR=/data \
    PORT=8080 \
    AGENT_BIN_DIR=/app/bin \
    TZ=Asia/Shanghai

VOLUME ["/data"]
EXPOSE 8080

USER servermonitor

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -q -O /dev/null "http://127.0.0.1:${PORT}/api/health" || exit 1

ENTRYPOINT ["/app/servermonitor-server"]
