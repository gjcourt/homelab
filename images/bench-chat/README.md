# bench-chat

Open WebUI's backend for chat.burntbytes.com: an OpenAI-compatible API in which
every chat is a Claude Code session. Plan:
[`docs/plans/2026-12-08-chat-bench-agents-plan.md`](../../docs/plans/2026-12-08-chat-bench-agents-plan.md)
(PR #2068). This directory is phase 1, the service; the manifests come in phase 2.

## What it does

- `GET /v1/models`: `bench-opus`, `bench-sonnet` (chat agents) and `bench-task`
  (the background-task decoy). Needs the client key only, because Open WebUI
  also refreshes the model list without a user.
- `POST /v1/chat/completions`: needs the client key (`Authorization: Bearer`)
  **and** a valid `X-OpenWebUI-User-Jwt` (HS256, `iss=open-webui`, unexpired,
  non-empty `sub`; Open WebUI v0.11.4 `utils/headers.py`). Otherwise 401, and no
  process starts.
  - `bench-task` is answered locally with `{}`. No agent runs.
  - The chat models only stream; `stream: false` is a 400.
  - The chat is `X-OpenWebUI-Chat-Id`. A missing id, a temporary chat
    (`temporary:` / `local:`) or an id that isn't a plain token is refused with a
    message.
- **Sessions.** The map (SQLite, `<data>/bench-chat.db`) is keyed on
  (hash of the JWT `sub`, chat id). The first message runs
  `claude -p --session-id <new uuid>`; later ones `--resume <uuid>`, on the model
  the chat started with. Only the newest user message is sent.
- **Divergence.** The map keeps a hash of each user message the session has seen.
  If the history Open WebUI sends no longer starts with those (an edit, a
  regenerate), the turn starts a new session seeded with the visible history and
  says so; the old row stays, superseded. The hash ignores the RAG template
  Open WebUI wraps around the newest message when a turn has sources (files,
  web search); the agent still gets the wrapped text.
- **Model switch.** A request naming the other chat model runs on the stored one,
  and the reply starts with "This chat runs on Sonnet; start a new chat to use
  Opus." (or the reverse).
- **Streaming.** Answer text is `delta.content`; each tool call is one line of
  `delta.reasoning_content` (`Bash: go test ./...`, `WebFetch: example.com`); the
  `result` event becomes `usage`. An SSE comment (`: keepalive`) goes out whenever
  nothing was sent for 15 s.
- **Limits.** 3 turns at once across all chats, 1 per chat (a second is refused);
  a turn over the cap waits, says its place in line, and gives up after
  10 min. While TTL cleanup archives a chat, a message to it is refused with a
  try-again-in-a-minute message. Each turn has a 30 min wall clock and `--max-turns`. A cap or a closed
  stream sends SIGINT, SIGTERM, then SIGKILL to the turn's process group, even
  while a write to a stalled client is blocked (each SSE write has a 30 s
  deadline, `BENCH_CHAT_WRITE_TIMEOUT`). A usage
  limit is streamed as Claude Code words it.
- **Restarts.** Turns left running are marked interrupted at startup; the next
  message resumes with a notice. If the CLI no longer has a session the map
  points to, the turn reseeds instead.
- **Cleanup.** A chat idle for 30 days gets a final record sync, then its
  workspace is deleted and its row tombstoned. Its transcripts are deleted only
  if they reached the record.
- **Record.** After each turn the chat's transcripts and a `meta.json` go to
  `<BENCH_CHAT_SYNC_DEST>chats/<user-hash>/<chat-id>/` with rsync. Off unless
  `BENCH_CHAT_SYNC_DEST` is set and the `BENCH_CHAT_SYNC_KEY` file exists; that
  file only switches the sync on, and the ssh config's `IdentityFile` supplies
  the key. Each rsync runs in its own process group under
  `BENCH_CHAT_SYNC_TIMEOUT` (2 min), with `--timeout=60` and ssh connect and
  keep-alive timeouts. With
  it on, a chat with history but no row (a lost volume) is restored from there.
- **Logs.** One JSON line per turn: user hash, chat id, session id, model, start,
  duration, exit reason (`ok`, `capped`, `stopped`, `error`, `limit`), tool calls,
  tokens and cost. Never message text or tool input/output.
- **Metrics** on `:9090/metrics`: `bench_chat_turns_total{model,outcome}`,
  `bench_chat_turns_running`, `bench_chat_turns_queued`,
  `bench_chat_turn_duration_seconds`, `bench_chat_tokens_total`,
  `bench_chat_cost_usd_total`, `bench_chat_refused_total{reason}`,
  `bench_chat_auth_failures_total{reason}`, and more (see `internal/bridge/metrics.go`).

Layout on the data volume: `bench-chat.db`, `chats/<user-hash>/<chat-id>/` (each
chat's cwd) and `tmp/`. Transcripts are where Claude Code keeps them,
`$CLAUDE_CONFIG_DIR` or `~/.claude`, under `projects/`; point `HOME` (or
`BENCH_CHAT_CLAUDE_HOME`) at the volume too.

## Configuration

All `BENCH_CHAT_*` variables are listed on `FromEnv` in
[`internal/bridge/config.go`](internal/bridge/config.go). Required:
`BENCH_CHAT_CLIENT_KEYS` (comma-separated, for rotation) and
`BENCH_CHAT_JWT_SECRET` (Open WebUI's `FORWARD_USER_INFO_HEADER_JWT_SECRET`);
both also take `_FILE`. Neither is passed on to the agent's environment.

The pod's termination grace period should exceed twice `BENCH_CHAT_KILL_GRACE`
(10 s), so a stopped turn reaches SIGKILL before the kubelet does.

## Stub mode (staging)

`BENCH_CHAT_STUB=1` runs `bench-chat stub-claude` instead of `claude`: a fake
CLI that replays the stream-json fixtures in
[`internal/stub/fixtures/`](internal/stub/fixtures/), picked by a
`[fixture:NAME]` marker in the message (default `text`):

| Fixture    | Source                                   | Shows                                       |
| ---------- | ---------------------------------------- | ------------------------------------------- |
| `text`     | recorded, claude 2.1.339, scrubbed       | a plain answer                              |
| `tools`    | recorded, scrubbed                       | Bash and Read tool lines, then the answer   |
| `maxturns` | recorded, scrubbed                       | `error_max_turns`                           |
| `long`     | synthesized from the recordings          | 30 tool steps 20 s apart (10 min), a child process left in the group |
| `limit`    | synthesized                              | a rejected rate limit and the limit message |
| `error`    | synthesized                              | an API 500                                  |

`BENCH_CHAT_STUB_TIME_SCALE` scales the fixture's pauses (the tests use 0.01).
The stub keeps transcripts where Claude Code would, so resume, reseed, cleanup
and the record behave as with the real CLI. Scrubbing replaced the session id
and cwd with `{{SESSION_ID}}` / `{{CWD}}`, cut the init event down to generic
fields, and redacted thinking signatures.

## Development

```bash
go test -race ./...
golangci-lint run ./...   # v2.15.0; older versions can't read Go 1.27 export data
```

The tests replay the same fixtures through the real HTTP handler: the test
binary doubles as the stub CLI (`TestMain`). Each staging acceptance test in the
plan that doesn't need the cluster has a test in
[`internal/bridge/bridge_test.go`](internal/bridge/bridge_test.go), named in its
comment.
