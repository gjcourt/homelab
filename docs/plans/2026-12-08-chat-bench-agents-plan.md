---
status: planned
last_modified: 2026-12-08
summary: "chat.burntbytes.com (Open WebUI) on bench agents: one Claude Code session per chat, bench-only models, Authelia two_factor"
---

# chat.burntbytes.com on bench agents: one agent session per chat

## Goal

Make every chat in Open WebUI (chat.burntbytes.com) a bench agent. A chat starts a Claude Code
session. Each later message in that chat resumes the same session. The agent works like a bench
Job: it clones repos, opens PRs, reads the web, and streams its answer back into the chat.

This plan builds nothing. It covers the decisions, the design, the phases with their PRs, rollback,
and the acceptance tests.

## Decisions (George, 2026-12-08)

1. **Scope of a chat-started agent: "Same as bench Jobs".**
   - It can clone repos and open PRs as `bench-cloud[bot]`.
   - It never merges.
   - It has web access.
   - It has **no kubectl**.
   - Chat can now write code, so chat.burntbytes.com moves from Authelia `one_factor` to
     `two_factor` (`apps/production/authelia/configuration.yaml`).
2. **"Bench only".**
   - The plain API-key Claude models leave Open WebUI.
   - Every chat is a bench agent on the subscription (`claude setup-token`) token.
   - Chat no longer needs an Anthropic API key.

This is personal use of George's subscription, by his own household, through his own homelab. No
one outside the household gets an account. Signup stays off (`ENABLE_SIGNUP: "False"`).

## Where things stand (checked 2026-12-08)

- **Chat path today:** Open WebUI prod (v0.11.4) → llmux-prod (`gjcourt/llmux`, OpenAI-compatible)
  → Anthropic Messages API.
  - `OPENAI_API_BASE_URL` is set in `apps/base/openwebui/configmap.yaml`, and each overlay patches it
    to its own llmux.
  - llmux's Anthropic key (`LLMUX_ANTHROPIC_API_KEY` in `apps/production/llmux/secret-anthropic.yaml`)
    is rejected with `invalid x-api-key`, so **chat is down**. This plan is the way back.
- **The Authelia rule for chat is dormant.** Authelia has a `one_factor` rule for `chat.` and for
  `chat.stage.`, but neither HTTPRoute carries an `ExternalAuth` filter. A route without the filter
  is never checked (`docs/architecture/gateway-auth.md`, "Not gated"). So changing the rule to
  `two_factor` does nothing by itself. Both routes need the filter, and their namespaces need adding
  to Authelia's `ReferenceGrant` (phase 3).
- **Two Anthropic-named secrets. Only one holds the dead key.**
  - `openwebui-anthropic` (openwebui-prod) holds `OPENAI_API_KEY` and `WEBUI_SECRET_KEY`.
    - `OPENAI_API_KEY` is Open WebUI's llmux **client key**, not an Anthropic key.
    - `WEBUI_SECRET_KEY` signs login sessions. Losing it logs everyone out.
    - This secret stays. It gets new values in phase 4.
  - `llmux-anthropic` (llmux-prod) holds the dead `LLMUX_ANTHROPIC_API_KEY` plus `LLMUX_CLIENT_KEYS`.
    It is removed last (phase 7).
- **The bench-cloud quota is 24 task pods, not 5.** It was raised on 2026-10-22 for the agent desk
  (`docs/operations/apps/bench-cloud.md`, "Access model"). The quota is scoped to the
  `bench-cloud-task` PriorityClass and binds only pods that use it.
- **bench-cloud has no staging overlay.** Its secrets are production-only: the setup-token, the
  GitHub App key, and the hestia keys.
- **Bench task Jobs have more than this plan allows.** They run as `bench-agent`, which has the
  built-in `view` role, so they can use kubectl read-only. That role includes `pods/log`
  cluster-wide. Decision 1 rules kubectl out for chat agents, so they get no ServiceAccount token at
  all.

### What Open WebUI v0.11.4 gives us (read from the upstream source at the `v0.11.4` tag)

| Behaviour                                                                                                                                                                                                                                    | Where                                                   | Consequence                                                                                                                                                                                 |
| -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ENABLE_FORWARD_USER_INFO_HEADERS=true` sends user headers. When the request has a `chat_id`, it also sends `X-OpenWebUI-Chat-Id` (the header name is set by `FORWARD_SESSION_INFO_HEADER_CHAT_ID`)                                          | `routers/openai.py` ~l.179                              | The bridge gets the chat id without a fork of Open WebUI                                                                                                                                    |
| If `FORWARD_USER_INFO_HEADER_JWT_SECRET` is set, the user headers become **one HS256 JWT** (`X-OpenWebUI-User-Jwt`: `sub`, `email`, `name`, `role`, `iss=open-webui`, `exp`, 300 s by default). The chat-id header is **not** inside the JWT | `env.py` ~l.1001, `utils/headers.py`                    | The bridge can verify who the user is. The chat id is unsigned, so the bridge keys sessions on **(verified user, chat id)**. A forged chat id can then only reach the sender's own sessions |
| Background tasks (title, tags, follow-ups, query generation, autocomplete) send `stream: false` to `TASK_MODEL_EXTERNAL`. They carry the **same chat id** as the chat                                                                        | `routers/tasks.py`, `utils/task.py` `get_task_model_id` | The chat-id header can't tell a task from a message. If `TASK_MODEL_EXTERNAL` isn't in the model list, the task runs on the chat's own model and would wake the agent                       |
| Streaming deltas with `reasoning_content` (or `reasoning` / `thinking`) render as a collapsible "thinking" block                                                                                                                             | `utils/middleware.py` ~l.3748                           | Tool activity can stream to that block while the answer streams as normal content                                                                                                           |
| `AIOHTTP_CLIENT_TIMEOUT` and `AIOHTTP_CLIENT_STREAM_IDLE_TIMEOUT` both default to no limit                                                                                                                                                   | `env.py` ~l.608–625                                     | A turn that runs for many minutes isn't cut off by Open WebUI. The bridge still sends keep-alives (see [Streaming and timeouts](#streaming-and-timeouts))                                   |
| Deleting a chat doesn't call the model backend                                                                                                                                                                                               | —                                                       | Cleanup can't wait for a delete event. It runs on a TTL (see [Cleanup](#cleanup))                                                                                                           |

## Relationship to other bench work

- **[Agent sessions (03-042 phase 2)](2026-11-08-agent-sessions-plan.md)** is a separate track.
  - That plan is about the _ticket-driven_ agents: a Devin-style pane over the Plane-ticket Jobs.
  - This plan has no ticket. The chat is the session, and Open WebUI is the pane.
  - Neither plan blocks the other. The bridge here doesn't use the agent-sessions service.
- **The [agent desk](2026-10-22-agent-desk-loop.md) and its gates** (ready label, caps, dedupe) are
  for Plane tickets. Chat turns don't go through agent-desk. They have their own caps (see
  [Concurrency](#concurrency)).
- **The resume pattern already works.** agent-desk wakes resume a Claude session with `--resume` in
  a fresh pod from transcripts copied off hestia (SANDBOX-6, 2026-10-24). The bridge uses the same
  mechanism, without the copy, because the session stays on the bridge's PVC.

## Architecture

```mermaid
sequenceDiagram
    participant B as Browser
    participant GW as Gateway + Authelia (two_factor)
    participant OW as Open WebUI (openwebui-prod)
    participant BC as bench-chat (bench-chat-prod)
    participant C as claude -p (subprocess)
    participant H as hestia agent-inbox

    B->>GW: chat.burntbytes.com
    GW->>OW: authenticated request
    OW->>BC: POST /v1/chat/completions (stream) + client key + User-Jwt + Chat-Id
    BC->>BC: verify key and JWT, look up (user, chat) → session id
    BC->>C: first message: --session-id <new uuid>; later: --resume <id>
    C-->>BC: stream-json events
    BC-->>OW: OpenAI SSE (text → content, tool activity → reasoning_content)
    BC->>H: after the turn: rsync transcript (record + DR)
```

### Option A vs option B: where the bridge lives

The bridge has to run the `claude` CLI with the bench toolchain: git, `gh`, the GitHub App token
helper, Go, Node and Python, `bench-agents-sync`, the managed deny list and CLAUDE.md. All of that is
in `ghcr.io/gjcourt/bench-cloud`. llmux is a small Go service built around the Anthropic HTTP API. So
**something new runs in the bench image either way**. The choice is whether llmux stays in the path.

|                              | **A. llmux provider `bench`** (llmux → runner in the bench image)                               | **B. Standalone `bench-chat`** (Open WebUI → runner, OpenAI-compatible itself)                                                                      |
| ---------------------------- | ----------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------- |
| Moving parts                 | Two services and two streaming hops, each with its own timeouts, for turns that run for minutes | One service, one hop                                                                                                                                |
| Reuse                        | llmux's SSE encoder, client keys, metrics and tool-drop are tested code                         | Those have to be written again in the runner: a small `/v1/models` and `/v1/chat/completions` surface, plus SSE                                     |
| What llmux would still carry | Nothing else. Decision 2 removes its only provider                                              | —                                                                                                                                                   |
| New wire format              | A runner API that only llmux uses                                                               | None: Open WebUI already speaks OpenAI                                                                                                              |
| Rollback                     | Repoint llmux                                                                                   | Repoint Open WebUI. Either way the old path has a dead key, so "rollback" means chat down, unless George adds a new key (see [Rollback](#rollback)) |

**Recommendation: B, a standalone `bench-chat` service.** llmux would only translate, and it would
add a second long-lived stream to a path whose turns run for minutes. llmux keeps its repo, and it
can return as a front door if API-key models ever come back.

### Runner model: a bridge Deployment, or a Job per message

|                                     | **Bridge Deployment, one subprocess per turn**                                | **One Job per message** (bench-task style)                                                                      |
| ----------------------------------- | ----------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------- |
| Latency to first token              | Seconds: the process starts in a warm pod                                     | Pod scheduling, plus `bench-agents-sync` (up to 90 s), plus a transcript copy from hestia, on **every message** |
| Idle cost                           | One pod, whatever the number of chats                                         | Nothing                                                                                                         |
| Quota                               | Outside the 24-pod task quota (its own namespace, with its own turn cap)      | Each message uses one of the 24 pods that agent-desk also uses                                                  |
| Session persistence                 | Transcripts and workdirs on the bridge PVC. Mirrored to hestia                | Copied in and out of hestia each turn. Proven, but slow                                                         |
| Isolation between users             | **Soft**: one pod, one UID. An agent's Bash could read another chat's workdir | Hard: a fresh pod per turn                                                                                      |
| Isolation between chats of one user | Soft, as above. Acceptable: it's the same person                              | Hard                                                                                                            |

**Recommendation: a bridge Deployment.** It runs one `claude -p` subprocess per turn, and there is
no pod for an idle chat. Per-message Jobs would make every "and now rename that variable" wait a
minute, and they would compete with agent-desk for its quota.

The cost is soft isolation between users, so **phase 1 serves George's Open WebUI account only**.
Other accounts get a fixed reply that says chat agents aren't enabled for them
([question 1](#open-questions-for-george)). If chat later opens to more household accounts, the hard
boundary is one bridge pod per allowed user (a StatefulSet, one ordinal and one PVC each). That's
still not one pod per chat.

## Design

### Requests and the session map

- **Models listed on `/v1/models`:**
  - `bench`, the chat model. It runs on the bench default model.
  - `bench-task`, for background tasks.
  - Whether to list more than one chat model is [question 3](#open-questions-for-george).
- **Who may call.** The `Authorization: Bearer` client key must match. The `X-OpenWebUI-User-Jwt`
  must verify (HS256, `iss=open-webui`, not expired), and its `sub` must be on the allowlist. If any
  of these fail, the reply is 401 or 403. The bridge never takes a plain `X-OpenWebUI-User-Id`
  header.
- **Session key: `(sub, chat_id)`.**
  - The first message of a chat creates a UUID, writes the mapping row, and runs
    `claude -p --session-id <uuid>`.
  - Each later message runs `claude -p --resume <uuid>`.
  - Both use `--output-format stream-json --verbose --include-partial-messages`.
  - The map is SQLite on the PVC. One row per chat: user, chat id, session id, model, created,
    last-used, the hash and count of the turns seen, and state.
- **Only the newest user message is the prompt.** Open WebUI sends the whole history every time. The
  session already holds it.
- **History divergence.** Editing an earlier message, or regenerating a reply, changes the prefix
  that Open WebUI sends. The bridge compares that prefix with the turn hashes it stored.
  - If they differ, it starts a **new session** seeded with the visible history as context, and
    points the mapping at the new session. The old transcript is kept.
  - This is simpler and safer than trying to fork a session at an earlier turn.
  - The stream says so in one line ("Started a fresh agent session from the edited history").
- **One turn per chat at a time.** A second request for a chat that is already running a turn gets
  a short streamed message saying a turn is still running, and it does not start a process.
- **Missing chat id.** Some Open WebUI paths, such as temporary chats or the API, may send no chat id.
  Those requests are refused with a message and never get an unkeyed session.

### Background tasks

The goal: no background request ever starts or resumes an agent, and tasks cost nothing.

1. **Turn the tasks off in Open WebUI.** The env is authoritative because
   `ENABLE_PERSISTENT_CONFIG: "False"`:
   - `ENABLE_TITLE_GENERATION: "False"`. Titles fall back to the first message.
   - `ENABLE_TAGS_GENERATION: "False"`
   - `ENABLE_FOLLOW_UP_GENERATION: "False"`
   - `ENABLE_SEARCH_QUERY_GENERATION: "False"`
   - `ENABLE_RETRIEVAL_QUERY_GENERATION: "False"`
   - `ENABLE_AUTOCOMPLETE_GENERATION: "False"` (already the default; pinned).
2. **Point anything left at a decoy.** Set `TASK_MODEL_EXTERNAL: "bench-task"`. The bridge lists
   that model and answers it locally, with a fixed and valid minimal reply. It never runs `claude`.
   It has to be listed: if it weren't, Open WebUI would fall back to the chat's own model.
3. **The bridge refuses `stream: false` for `bench`.** If some path we don't know about still sends
   a non-streamed request to the chat model, it gets an error, not an agent run.

Whether George wants model-written titles anyway, at a small subscription cost, is
[question 4](#open-questions-for-george).

### Streaming and timeouts

- **stream-json to OpenAI SSE:**
  - Assistant text deltas become `delta.content`.
  - Each tool call becomes one line of `delta.reasoning_content`, for example
    `Bash: go test ./...` or `WebFetch: <host>`. Tool output is not streamed. Open WebUI shows these
    lines in its collapsible thinking block, so a long turn shows progress without filling the
    answer.
  - The final `result` event becomes `usage`. The cost and the session id go to the bridge's
    metrics and log, not to the chat.
- **Keep-alive.** The bridge sends an SSE comment (`: keepalive`) every 15 s while the process is
  quiet. Nothing between Open WebUI and the bridge times out today. The keep-alive keeps it that way
  if an idle timeout is ever set.
- **Turn limits** (config, defaults to be measured in phase 2):
  - a wall-clock cap per turn, 30 min to start;
  - a `--max-turns` cap.
  - When a cap is reached, the bridge sends SIGINT and then SIGTERM, and streams a closing line
    ("Stopped after 30 min; send a message to carry on"). The session is still resumable.
- **Stop button and disconnects.** When Open WebUI closes the stream (the user pressed stop, or the
  pod restarted), the bridge stops the turn's process group. The transcript up to that point stays,
  and the next message resumes from it.
- **Bridge restarts mid-turn.** A turn that is running is lost, but its session is not. On startup,
  the bridge marks rows that were mid-turn as interrupted. The next message resumes the session and
  starts with a one-line notice.

### Workspace and persistence

- **Per-chat cwd:** `/data/chats/<user-hash>/<chat-id>/`. Repos are cloned there. Claude Code keys
  its transcripts by cwd, so each chat's transcript is separate under one `$HOME`, also on the PVC.
- **PVC:** iSCSI RWO, `strategy: Recreate`, about 20 Gi to start.
  - The readiness probe writes to it, so a read-only remount shows as an unready pod. That failure
    mode is in AGENTS.md, "Recovering read-only iSCSI volumes".
  - The PVC is covered by `pvc-writeprobe`.
- **Record and disaster recovery on hestia.** After each turn, the bridge rsyncs the chat's
  transcript to `hestia-inbox:chats/<user-hash>/<chat-id>/`, using the same rrsync-confined key
  pattern as `runs/`. If the PVC is lost, a chat's next message restores its transcript from hestia
  and resumes. The resume-from-copied-transcript path is the one agent-desk wakes already use.

### Cleanup

Open WebUI doesn't tell the backend when a chat is deleted, so cleanup runs on a TTL.

- A chat idle for **30 days** (configurable) gets a final rsync to hestia. Then its workdir is
  deleted and its mapping row is tombstoned.
- A later message to that chat starts a new session, seeded with the visible history, as for
  history divergence.
- How long records stay on hestia is a hestia retention question, the same as `runs/`. It is out of
  scope here.

### Concurrency

- The bridge caps turns: **at most 3 running at once**, and **1 per chat**. A turn over the cap
  waits and streams `Queued: 2 turns ahead` as reasoning. A turn queued for more than 10 min is
  refused with a message.
- Chat turns run on the **same subscription** as agent-desk Jobs, so they share its session limits.
  If Claude Code reports a limit, the bridge streams it to the chat as is ("usage limit reached,
  resets at …"). It doesn't retry in a loop.
- The cap is tunable. Phase 5 records what George's normal use looks like.

### Guardrails: same as bench Jobs, minus kubectl

| Guardrail         | Chat agents                                                                                                                                                                                     |
| ----------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Never merge       | Same managed CLAUDE.md and deny list as task Jobs (from the image). Same `default-branch-guard` rulesets. `bench-merge-audit` already pages on any `bench-cloud[bot]` merge, whoever started it |
| homelab PRs       | They come from `bench-cloud[bot]`, so `bench-gate.yaml` posts `bench-paths` and `bench-approval` as for any bench PR                                                                            |
| Skills and agents | `bench-agents-sync` with the same allowlist as task Jobs                                                                                                                                        |
| GitHub            | The same `bench-cloud` App, with 1 h installation tokens                                                                                                                                        |
| **kubectl**       | **None.** Dedicated ServiceAccount `bench-chat` with no RoleBindings and `automountServiceAccountToken: false`. kubectl in the image finds no credentials                                       |
| Plane             | No Plane MCP and no Plane key. Chat sessions aren't tickets                                                                                                                                     |
| Internet          | Egress as for task Jobs: 0.0.0.0/0 **minus RFC1918/CGNAT/link-local** on 80/443, plus hestia:22 for the record                                                                                  |
| Untrusted input   | Chat text and web content are untrusted, the same as ticket text. Nothing in a chat can widen the agent's permissions                                                                           |
| Its own manifests | Add `apps/*/bench-chat/**` to the `bench-gate` denylist (`scripts/bench-gate/rules.yaml`), so a bench PR can't change the bridge that runs it                                                   |

### Network policy

- **bench-chat:**
  - Ingress on 8080 only from `app: openwebui` in the paired namespace (prod with prod, stage with
    stage, patched per overlay like llmux).
  - Ingress on the metrics port only from Prometheus.
  - Egress as in the table above, plus kube-dns.
- **Open WebUI:** egress rule 0 changes from llmux to bench-chat in the paired namespace. The
  overlays' `op: test` / `op: replace` patches move with it.
- **Two copies of the egress policy.** bench-chat's egress copies bench-cloud's "world minus private
  ranges" rule. It doesn't use `toEntities: world`, because the agent runs arbitrary code. Both
  copies have to change together. The runbook will say so.

### What is logged

Bench Jobs can read `pods/log` cluster-wide (`view`). So **no chat content goes to pod logs.** Per
turn, the bridge logs one JSON line:

- a hash of the user;
- the chat id;
- the session id;
- the model;
- the start, the duration and the exit reason (`ok`, `capped`, `stopped`, `error`, `limit`);
- the number of tool calls;
- usage and the cost the CLI reports.

Message text, tool inputs and tool outputs are only in the transcript, on the PVC and on hestia.
Metrics: turns by outcome, turns running and queued, turn duration, and tokens and cost from
`result`. The bench fleet dashboard gets a "Chat" row.

### Staging

Staging must not touch anything that belongs to prod.

- **bench-chat-stage runs in stub mode.**
  - A fake `claude` replays recorded stream-json fixtures: text, tool calls, a long turn, a usage
    limit and an error.
  - It has no setup-token, no GitHub App key and no hestia key. Its only secret is a staging-only
    JWT secret and client key, encrypted by George and shared with `openwebui-stage`.
- **What staging tests:** the forwarded headers, JWT checks, the session map, divergence, task
  decoys, SSE and keep-alive, stop and cancel, cleanup, network policy and the Authelia gate. All of
  them run on `chat.stage.` against `openwebui-stage`.
- **Real agent turns only in prod**, after the phase 3 gate, with George's account.

## Phases

Each phase is one PR, unless it says otherwise. Agents never run `sops`: every secret step is
George's.

| #   | What                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | Who / notes                                                                                                      |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------- |
| 0   | This plan                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 | —                                                                                                                |
| 1   | **bench-chat service** in `images/bench-chat/` (FROM `ghcr.io/gjcourt/bench-cloud`), with its tests and a `build-bench-chat.yml` workflow. Covers the API, the session map, stream-json → SSE, the task decoy, caps, TTL cleanup, metrics, stub mode. Tests replay stream-json fixtures                                                                                                                                                                                                                                   | Code PR. `images/` is outside `bench-paths`, so this is not bench-authored                                       |
| 2   | **Staging:** namespace `bench-chat-stage`, Deployment, PVC, Service, ServiceAccount (no token), network policy, `bench-gate` denylist entry. `openwebui-stage` points at it, with forward-user headers, task toggles and `TASK_MODEL_EXTERNAL: bench-task`. Staging's JWT secret and client key are staging-only values that George encrypts with SOPS (AGENTS.md: no plaintext secrets, even in test overlays), never the prod values                                                                                    | Agent PR. Run the staging acceptance tests                                                                       |
| 3   | **Authelia `two_factor` on chat**, which must merge before phase 5. (a) Stage: `ExternalAuth` filter on `chat.stage.`'s route, `openwebui-stage` added to the stage `ReferenceGrant`, its rule set to `two_factor`. (b) Prod: the same for `chat.` against `authelia-prod`, plus the decision 1 rule change in `apps/production/authelia/configuration.yaml`. Then update the "What is gated" table in `docs/architecture/gateway-auth.md`. If Homepage's status dot for chat needs it, add a `bypass` rule for `/health` | Agent PR(s). Adding a filter is safe. Removing one is what hits cilium#49132, so rollback is the risky direction |
| 4   | **Prod secrets**, George. (a) New `apps/production/bench-chat/secret.yaml` from a `.example`: setup-token, GitHub App id/key/installation, hestia inbox key, bridge client key, JWT secret. (b) `openwebui-anthropic`: replace `OPENAI_API_KEY` with the bridge client key and add `FORWARD_USER_INFO_HEADER_JWT_SECRET` (same value). `WEBUI_SECRET_KEY` stays as it is                                                                                                                                                  | Agent PR ships only the `.example` and wiring. George fills and encrypts the secrets                             |
| 5   | **Prod cutover.** Add `bench-chat-prod`. In `openwebui-prod`, set `OPENAI_API_BASE_URL` to bench-chat, the forward headers, the task toggles, `TASK_MODEL_EXTERNAL: bench-task` and `DEFAULT_MODELS: bench`, move the network-policy egress to bench-chat, and bump `config-revision`. Allowlist: George's Open WebUI user id                                                                                                                                                                                             | Agent PR. Merge needs George's word. Run the prod acceptance tests                                               |
| 6   | **Docs:** runbook `docs/operations/apps/bench-chat.md`, a pointer from the bench-cloud runbook, the network-policies README rows, `docs/STATUS.md`                                                                                                                                                                                                                                                                                                                                                                        | Agent PR, can go with 5                                                                                          |
| 7   | **Remove llmux from prod and the dead key, last.** Take `llmux` out of `apps/production/kustomization.yaml` and `apps/staging/kustomization.yaml`, delete `apps/production/llmux/secret-anthropic.yaml` (the dead `LLMUX_ANTHROPIC_API_KEY`) and remove its dashboard and network-policies README rows. `apps/base/llmux/` and the repo stay, dormant, unless George says otherwise ([question 5](#open-questions-for-george)). George revokes the key in the Anthropic console                                           | Agent PR, only after phase 5 has been stable for a week. George revokes the key                                  |

## Rollback

| Phase | Rollback                                                                                                                                                                                                                                                                   |
| ----- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1–2   | Revert the PRs. Staging only                                                                                                                                                                                                                                               |
| 3     | Reverting `two_factor` to `one_factor` is a rule change and safe. **Removing the filter** risks cilium#49132 (unrelated routes answer 403 on existing connections). If it has to be removed, do it in a quiet window and then check that `home.` and `hass.` return 200    |
| 5     | Repoint `OPENAI_API_BASE_URL` (revert the PR) and bump `config-revision`. While llmux's key is dead, this goes back to "chat down", not to working chat. A working fallback needs George to put a new key in `llmux-anthropic` first. That's also why phase 7 waits a week |
| 7     | Revert the PR. llmux comes back with no working key unless George adds one                                                                                                                                                                                                 |
| Any   | Turn the bridge off: scale `bench-chat-prod` to 0. Open WebUI then shows a connection error. Nothing else depends on the bridge                                                                                                                                            |

## Acceptance tests

### Staging (stub `claude`)

1. Two messages in one new chat: the second is a `--resume` of the session the first created (from
   the bridge's log and the session map).
2. Two chats: two sessions. A replayed request with chat A's id but user B's JWT does not reach A's
   session.
3. Missing or bad client key, missing, expired or forged JWT, a user not on the allowlist: 401 or
   403, and no process starts.
4. Editing an earlier message starts a new session, with the notice line. The old row is kept.
5. Making a new chat sends no request to `bench`. Only `bench-task` gets anything, and the stub
   `claude` runs zero times. A `stream: false` request to `bench` is refused.
6. The long-turn fixture shows tool lines in the thinking block and keep-alives at least every 15 s.
   The turn cap stops it with the closing line, and the next message resumes the session.
7. The stop button kills the process group (no orphan processes in the pod).
8. A fourth turn at once is queued and says so. A second turn in a running chat is refused.
9. TTL cleanup with a 1-minute TTL: the workdir is deleted, the row tombstoned, and the next message
   starts a new seeded session.
10. Network policy: the bridge can't reach `10.0.0.0/8` hosts other than the allowed ones, or the
    kube API. `openwebui-stage` can't reach `bench-chat-prod`.
11. `chat.stage.` asks for Authelia two-factor before Open WebUI loads.

### Production (real agent, George's account)

1. `chat.` asks for two-factor. Without a session it redirects to Authelia.
2. "What's in gjcourt/homelab's AGENTS.md about image tags?" The agent clones and answers, and tool
   lines show while it works.
3. A follow-up in the same chat ("now open a docs PR fixing X"). The answer shows the agent
   remembers the clone. A PR is opened by `bench-cloud[bot]`, and `bench-gate` posts both statuses.
   The agent doesn't merge it.
4. "Run kubectl get pods": the agent reports it has no cluster access.
5. A web question: the answer cites fetched pages.
6. Pod logs for the turn have no message text. The transcript is on hestia under `chats/`.
7. Another household account (if one exists) gets the "not enabled" reply and uses no tokens.
8. Restarting the bridge pod, then sending a message to an older chat: the session resumes.

## Open questions for George

1. **Who may use chat agents?** Recommendation: **George's account only** at first. One pod doesn't
   isolate users from each other, and every account would be writing PRs as `bench-cloud[bot]`.
   Opening it to more accounts later means one bridge pod per user. Other accounts would lose chat
   entirely until then, because decision 2 removes the API-key models.
2. **Turn caps.** Recommendation: 3 turns at once, 30 min per turn, chat TTL 30 days. Revisit after a
   week of real use, using the bench fleet "Chat" row.
3. **One chat model or a choice?** Recommendation: one model, `bench`, on the bench default.
   Resumes stay on the session's model (George, 2026-10-24), so switching model mid-chat wouldn't
   take effect anyway. If he wants a choice, list `bench-opus` and `bench-sonnet` and fix the model
   when the chat starts.
4. **Chat titles.** Recommendation: **leave model titles off.** The first message is the title. The
   other choice is a `bench-task` that calls the CLI with a small model and no tools, which spends
   subscription quota on every new chat.
5. **llmux after cutover.** Recommendation: take it out of both clusters' kustomizations and delete
   the dead key (phase 7). Keep `apps/base/llmux/` and the repo dormant in case API-key models come
   back. The other choice is to delete the base and archive the repo too.
6. **Single sign-on into Open WebUI.** Phase 3 means two logins: Authelia two-factor, then Open
   WebUI. Open WebUI can trust Authelia's `Remote-Email` header (`WEBUI_AUTH_TRUSTED_EMAIL_HEADER`)
   and skip its own login. Recommendation: **not in this plan.** Keep both logins until the gate has
   run for a while, then decide in a separate PR.

## Out of scope

- The Devin-style pane and Matrix (03-042 phase 2, [its own plan](2026-11-08-agent-sessions-plan.md)).
- Plane tickets from chat. A chat agent can be asked to file one, but it has no Plane access.
- Open WebUI's built-in tools, knowledge and RAG. The bridge ignores client `tools`, as llmux did
  (`LLMUX_CLIENT_TOOLS: drop`).
- Voice, images and file uploads. Uploaded text arrives inline in the user message. Anything else is
  dropped with a notice.
- hestia retention for `agent-inbox/chats/`.
