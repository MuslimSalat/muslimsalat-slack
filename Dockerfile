# Build stage: compiles on this machine's own processor and cross-compiles for the target (no emulation)
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETARCH
ARG VERSION=dev
RUN apk add --no-cache git ca-certificates
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go vet ./... && CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o main .

# Production stage
FROM alpine:latest AS production
# tzdata: every place's own time zone; curl: the health check
RUN apk --no-cache add ca-certificates tzdata curl
RUN addgroup -g 1001 -S appuser && \
    adduser -S -D -H -u 1001 -h /app -s /sbin/nologin -G appuser -g appuser appuser
WORKDIR /app
COPY --from=builder /app/main .
# /data holds the SQLite database (installs with encrypted tokens, settings, cached timetables) and the lock that lets one
# container at a time post reminders; mount a volume there
RUN mkdir -p /data && chown -R appuser:appuser /app /data
USER appuser
ENV DATA_DIR=/data PORT=8080
VOLUME ["/data"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD curl -f http://localhost:8080/health || exit 1
CMD ["./main"]
