# ====================================================================
# -- STAGE 1: STATIC BINARY COMPILATION (ZERO CGO) --
# ====================================================================
FROM golang:1.27-alpine AS builder

WORKDIR /src

# Cache Go module downloads across rebuilds
COPY go.mod go.sum* ./
RUN go mod download

COPY . .

# Build stripped, static pure-Go binary
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/pressure-sentinel ./cmd/main.go

# ====================================================================
# -- STAGE 2: MINIMAL NON-ROOT RUNTIME IMAGE --
# ====================================================================
FROM alpine:3.21

RUN apk --no-cache add ca-certificates tzdata \
    && addgroup -S sentinel \
    && adduser -S -G sentinel sentinel \
    && mkdir -p /app/data \
    && chown -R sentinel:sentinel /app

WORKDIR /app
COPY --from=builder /out/pressure-sentinel /app/pressure-sentinel

USER sentinel

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/app/pressure-sentinel", "--healthcheck"]

ENTRYPOINT ["/app/pressure-sentinel"]