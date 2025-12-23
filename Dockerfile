# -------- Stage 1: Build --------
FROM golang:1.24-bookworm AS builder
WORKDIR /app

# Cache module deps
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go mod download

# Copy source
COPY . .

# Build static binary
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /go-api ./cmd/server

# -------- Stage 2: Runtime (distroless) --------
FROM gcr.io/distroless/base-debian12
WORKDIR /app
COPY --from=builder /go-api /app/go-api

EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/app/go-api"]


