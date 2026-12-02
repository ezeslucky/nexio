# ---------- build stage ----------
FROM golang:1.26-bookworm AS builder

WORKDIR /src

ENV CGO_ENABLED=0
ENV GOTOOLCHAIN=auto

# Cache Go module downloads
COPY go.mod go.sum ./
RUN go mod download

# Copy Go source and compile both binaries statically
COPY . ./
RUN mkdir -p /out \
    && go build -ldflags="-s -w" -o /out/nexio-server-go ./cmd/server \
    && go build -ldflags="-s -w" -o /out/nexio-native-go ./cmd/daemon

# ---------- runtime stage ----------
FROM alpine:3.21 AS runner

WORKDIR /app

RUN apk add --no-cache ca-certificates tzdata curl

ENV NEXIO_HOST=0.0.0.0
ENV NEXIO_NATIVE_PORT=3015
ENV NEXIO_STORAGE_PATH=/app/data

# Copy compiled Go binaries and runtime assets
COPY --from=builder /out/nexio-server-go /app/bin/nexio-server-go
COPY --from=builder /out/nexio-native-go /app/bin/nexio-native-go
COPY --from=builder /src/downloads /app/downloads

RUN mkdir -p /app/data \
    && chmod +x /app/bin/nexio-server-go /app/bin/nexio-native-go

EXPOSE 3010 3015

VOLUME ["/app/data"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD sh -c 'curl -fsS "http://127.0.0.1:${NEXIO_SERVER_PORT:-${PORT:-3010}}/health" >/dev/null || exit 1'

ENTRYPOINT ["/bin/sh", "-c", "/app/bin/nexio-native-go >/tmp/nexio-native-go.log 2>&1 & exec /app/bin/nexio-server-go"]
