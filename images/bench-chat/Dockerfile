# bench-chat — Open WebUI's OpenAI-compatible backend, one Claude Code session
# per chat (docs/plans/2026-12-08-chat-bench-agents-plan.md, phase 1).
#
# The service is one static Go binary added to the bench-cloud image, so a chat
# agent gets exactly the bench toolchain: claude, git, gh and the GitHub App
# token helper, Go/Node/Python, bench-agents-sync, the managed deny list and
# CLAUDE.md. Both bases are pinned by digest; bump them deliberately, in a PR.
FROM golang:1.27.1-bookworm@sha256:8d48e12ec56735e9358640898b9d9b9fcca110612ed8a5567438c0a1baa24e66 AS build
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/bench-chat ./cmd/bench-chat

FROM ghcr.io/gjcourt/bench-cloud:2026-11-25-277d33c@sha256:cf8c22fd85575d8833b904491a3d0eba2ab3e3b47df69e9fb0154c5bb596442e

# tini as PID 1: the agent's Bash tool leaves background processes behind, and
# whatever outlives its turn is reparented to PID 1, which must reap it. The
# bridge kills each turn's process group, but a process that left the group
# would otherwise stay a zombie.
USER root
RUN apt-get update \
 && apt-get install -y --no-install-recommends tini \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/bench-chat /usr/local/bin/bench-chat
RUN /usr/local/bin/bench-chat version && tini --version

ENV BENCH_CHAT_DATA_DIR=/data
USER 1000:1000
EXPOSE 8080 9090
# bench-entrypoint (from bench-cloud) runs bench-agents-sync, then execs the CMD.
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/bench-entrypoint"]
CMD ["/usr/local/bin/bench-chat", "serve"]
