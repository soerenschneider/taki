# syntax=docker/dockerfile:1

# Build taki and godeez as static binaries. Keep in sync with the
# toolchain in go.mod, otherwise the build downloads that toolchain. The build
# stage runs on the build host and cross-compiles, so no emulation is needed.
FROM --platform=$BUILDPLATFORM golang:1.27.4 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH

# renovate: datasource=github-releases depName=mathismqn/godeez
ARG GODEEZ_VERSION=v1.5.1
# Same flags as the release binaries built with the Makefile.
RUN GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" make compile VERSION="${VERSION}" OUTPUT=/out/taki \
 && GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" make compile-godeez GODEEZ_VERSION="${GODEEZ_VERSION}" OUTPUT=/out

# The runtime: the two binaries, flac and metaflac, and nothing to log in
# with. Downloads and the library are volumes; everything else is read-only.
FROM alpine:3.24.3
RUN apk add --no-cache ca-certificates flac tzdata \
 && addgroup -S -g 1000 taki \
 && adduser -S -D -H -u 1000 -G taki -h /nonexistent -s /sbin/nologin taki
COPY --from=build /out/taki /out/godeez /usr/local/bin/
COPY deploy/docker/config.yaml /etc/taki/config.yaml
USER taki:taki
VOLUME ["/downloads", "/library"]
# The UI and API, and Prometheus metrics.
EXPOSE 8080 9090
# /readyz fails only when taki cannot work at all, e.g. without its
# download folder; a missing library or ARL is reported, not fatal.
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s \
  CMD wget -q -O /dev/null http://127.0.0.1:8080/readyz || exit 1
ENTRYPOINT ["taki", "-config", "/etc/taki/config.yaml"]
