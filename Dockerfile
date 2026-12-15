# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183

# Build taki, which includes godeez, as a static binary. Keep in sync with the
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

# Same flags as the release binaries built with the Makefile.
RUN GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" make compile VERSION="${VERSION}" OUTPUT=/out/taki

# The runtime: taki, flac and metaflac, and nothing to log in
# with. Downloads and the library are volumes; everything else is read-only.
FROM alpine:3.24.3@sha256:be2656061b536c1883c4034790e21d0a09c5aaaf51968b89368a3c0371ea2c9a
RUN apk add --no-cache ca-certificates flac tzdata \
 && addgroup -S -g 1000 taki \
 && adduser -S -D -H -u 1000 -G taki -h /nonexistent -s /sbin/nologin taki
COPY --from=build /out/taki /usr/local/bin/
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
