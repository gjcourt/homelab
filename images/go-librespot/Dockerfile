# Multi-arch go-librespot image (no runtime GitHub dependency)
# Downloads a pinned release binary at build time.

FROM alpine:3.25 AS fetch

ARG GO_LIBRESPOT_VERSION="v0.10.8"

# Release checksums from https://api.github.com/repos/devgianlu/go-librespot/releases/latest
ARG GO_LIBRESPOT_SHA256_AMD64="e6998d8b8f37d759f649677f67559988e6a1bef858b7ed16a1efb9cb2e6c817e"
ARG GO_LIBRESPOT_SHA256_ARM64="eb479598e2fc42654c10541621bb4762d20f3af751d9fe528836b63faa0a6444"

# Provided automatically by buildx, but optional for plain `docker build`
ARG TARGETARCH

RUN apk add --no-cache ca-certificates curl tar

RUN set -eu; \
  arch="${TARGETARCH:-}"; \
  if [ -z "${arch}" ]; then \
    apk_arch="$(apk --print-arch)"; \
    case "${apk_arch}" in \
      x86_64) arch="amd64" ;; \
      aarch64) arch="arm64" ;; \
      *) echo "Unsupported apk arch: ${apk_arch}" >&2; exit 1 ;; \
    esac; \
  fi; \
  case "${arch}" in \
    amd64) file="go-librespot_linux_x86_64.tar.gz"; sha256="${GO_LIBRESPOT_SHA256_AMD64}" ;; \
    arm64) file="go-librespot_linux_arm64.tar.gz"; sha256="${GO_LIBRESPOT_SHA256_ARM64}" ;; \
    *) echo "Unsupported arch: ${arch}" >&2; exit 1 ;; \
  esac; \
  url="https://github.com/devgianlu/go-librespot/releases/download/${GO_LIBRESPOT_VERSION}/${file}"; \
  curl -fsSL -o /tmp/go-librespot.tgz "${url}"; \
  echo "${sha256}  /tmp/go-librespot.tgz" | sha256sum -c -; \
  mkdir -p /out; \
  tar -xzf /tmp/go-librespot.tgz -C /out; \
  chmod +x /out/go-librespot

FROM debian:bookworm-slim

# go-librespot release binaries are dynamically linked against glibc and ALSA.
# Use a glibc-based runtime to avoid Alpine/gcompat loader issues on amd64.
RUN apt-get update \
  && apt-get install -y --no-install-recommends ca-certificates libasound2 \
  && rm -rf /var/lib/apt/lists/*

COPY --from=fetch /out/go-librespot /usr/local/bin/go-librespot

ENTRYPOINT ["/usr/local/bin/go-librespot"]
