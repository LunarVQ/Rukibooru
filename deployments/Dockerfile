FROM golang:1.26-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /rukibooru-server ./cmd/server

FROM alpine:3.21
RUN apk --no-cache add ca-certificates \
    && mkdir -p /var/cache/rukibooru/thumbs

COPY --from=builder /rukibooru-server /usr/local/bin/rukibooru-server

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- "http://127.0.0.1:${PORT:-8080}/healthz" >/dev/null 2>&1 || exit 1

CMD ["rukibooru-server"]
