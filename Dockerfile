# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS=linux
ARG TARGETARCH
ARG PIIN_VERSION=""
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN VER="${PIIN_VERSION#v}" && \
    LDFLAGS="-s -w" && \
    if [ -n "$VER" ]; then LDFLAGS="$LDFLAGS -X github.com/piin-dev/piin/internal/piin.ServerVersion=$VER"; fi && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="$LDFLAGS" -o /out/piin .

FROM alpine:3.21
RUN apk add --no-cache ca-certificates su-exec \
    && mkdir -p /data \
    && chown 65532:65532 /data \
    && chmod 700 /data
WORKDIR /app
COPY --from=builder /out/piin /usr/local/bin/piin
COPY scripts/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN sed -i 's/\r$//' /usr/local/bin/docker-entrypoint.sh \
    && chmod +x /usr/local/bin/docker-entrypoint.sh
# Use PORT (not PIIN_ADDR) so PaaS providers (Render, Railway, Fly, Cloud Run)
# can inject their own PORT cleanly while plain Docker still binds :8765.
ENV PORT=8765 \
    PIIN_DATA=/data
VOLUME ["/data"]
EXPOSE 8765
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
CMD ["serve"]
