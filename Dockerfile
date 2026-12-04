# ---------- go builder layer ----------
FROM golang:1.26-bookworm AS go-builder

WORKDIR /src
ENV CGO_ENABLED=0
ENV GOTOOLCHAIN=auto

COPY packages/backend/go-native/go.mod packages/backend/go-native/go.sum ./
RUN go mod download

COPY packages/backend/go-native/ ./
RUN mkdir -p /out \
    && go build -ldflags="-s -w" -o /out/nexio-native-go ./cmd/daemon \
    && go build -ldflags="-s -w" -o /out/nexio-server-go ./cmd/server

# ---------- deps layer ----------
FROM node:22-bookworm-slim AS deps

WORKDIR /app

ENV DEBIAN_FRONTEND=noninteractive
ENV CI=true
ENV ELECTRON_SKIP_BINARY_DOWNLOAD=1
ENV YARN_ENABLE_IMMUTABLE_INSTALLS=false
ENV GITHUB_SHA="83a648d4"
ENV NEXIO_PRO_PUBLIC_KEY="-----BEGIN PUBLIC KEY-----\nMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEObwJiTmbui7rkWfPJ7Lozvuy2Rcl\notcrb0V6dlS2ijKEShm7ZttTwQn08xzesdjX/\nAxpoR5X9yfoHkauIBuuMQ==\n-----END PUBLIC KEY-----"

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        curl \
        git \
        ca-certificates \
        python3 \
        make \
        g++ \
    && rm -rf /var/lib/apt/lists/*

RUN curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | sh -s -- -y --default-toolchain stable
ENV PATH="/root/.cargo/bin:${PATH}"

RUN corepack enable

# Copy monorepo
COPY . .

RUN rustup show

# Install dependencies
RUN node .yarn/releases/yarn-4.9.1.cjs install \
    --network-timeout 600000

# ---------- builder layer ----------
FROM deps AS builder

ENV NODE_OPTIONS="--max-old-space-size=4096"

# Build backend
RUN node .yarn/releases/yarn-4.9.1.cjs nexio build \
    -p server --deps \
    && test -f packages/backend/server/dist/main.js

# Build web
RUN node .yarn/releases/yarn-4.9.1.cjs nexio bundle \
    -p web \
    && test -d packages/frontend/apps/web/dist

# Build admin
RUN node .yarn/releases/yarn-4.9.1.cjs nexio bundle \
    -p admin \
    && test -d packages/frontend/admin/dist

# Assemble static assets
RUN rm -rf static packages/backend/server/static \
    && mkdir -p packages/backend/server/static/admin static/admin \
    && cp -a packages/frontend/apps/web/dist/. packages/backend/server/static/ \
    && cp -a packages/frontend/admin/dist/. packages/backend/server/static/admin/ \
    && cp -a packages/backend/server/static/. static/ \
    && rm -rf target

# Prune development dependencies and monorepo bloat for compact runner image
RUN rm -rf static \
    && ln -s /app/packages/backend/server/static /app/static \
    && node .yarn/releases/yarn-4.9.1.cjs workspaces focus --production @nexio/server \
    && rm -rf .kilo \
              blocksuite \
              tests \
              packages/frontend \
              packages/backend/native/src \
              packages/backend/native/benchmark \
              packages/backend/native/fixtures \
              packages/backend/go-native/bin/*.exe \
              .husky docs tools .devcontainer .vscode .qodo .github .codesandbox .cargo


# ---------- runner layer ----------
FROM node:22-bookworm-slim AS runner

WORKDIR /app

ENV DEBIAN_FRONTEND=noninteractive

# ---------- PostgreSQL + Redis ----------
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        curl \
        ca-certificates \
        gnupg \
        lsb-release \
    && install -d /usr/share/postgresql-common/pgdg \
    && curl -fsSL \
        https://www.postgresql.org/media/keys/ACCC4CF8.asc \
        -o /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc \
    && echo "deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc] http://apt.postgresql.org/pub/repos/apt $(lsb_release -cs)-pgdg main" \
        > /etc/apt/sources.list.d/pgdg.list \
    && apt-get update \
    && apt-get install -y --no-install-recommends \
        postgresql-15 \
        redis-server \
    && rm -rf /var/lib/apt/lists/*

RUN corepack enable

ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
ENV NEXIO_PRO_PUBLIC_KEY="-----BEGIN PUBLIC KEY-----\nMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEObwJiTmbui7rkWfPJ7Lozvuy2Rcl\notcrb0V6dlS2ijKEShm7ZttTwQn08xzesdjX/\nAxpoR5X9yfoHkauIBuuMQ==\n-----END PUBLIC KEY-----"
ENV NODE_ENV=production
ENV NEXIO_ENV=production
ENV CAPTCHA_ENABLED=true
ENV NEXIO_SERVER_PORT=3010
ENV NEXIO_NATIVE_PORT=3015
ENV NEXIO_GO_PORT=3020
ENV NEXIO_USE_GO_NATIVE=true

ENV POSTGRES_USER=nexio
ENV POSTGRES_PASSWORD=nexio
ENV POSTGRES_DB=nexio

ENV DATABASE_URL="postgres://nexio:nexio@localhost:5432/nexio"

ENV REDIS_SERVER_HOST=localhost

ENV MAILER_HOST=127.0.0.1
ENV MAILER_PORT=1025

# Copy built application
COPY --from=builder /app /app

# Copy compiled Go binaries (native daemon + Huly workspace server)
COPY --from=go-builder /out/ /app/packages/backend/go-native/bin/

# Setup script
COPY setup.sh /setup.sh

RUN chmod +x /setup.sh \
    && chmod +x /app/packages/backend/go-native/bin/nexio-native-go \
    && chmod +x /app/packages/backend/go-native/bin/nexio-server-go \
    && mkdir -p /var/lib/postgresql/data \
    && chown -R postgres:postgres /var/lib/postgresql/data

EXPOSE 3010 5432 6379

VOLUME ["/var/lib/postgresql/data"]

ENTRYPOINT ["/setup.sh"]