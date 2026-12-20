# bench-chat (chat.burntbytes.com on bench agents)

## 1. Overview

Open WebUI's backend. Every chat at chat.burntbytes.com is a Claude Code session: the first
message starts it, each later message in the chat resumes it. The agent works like a bench task
Job: it clones repos into the chat's workspace, opens PRs as `bench-cloud[bot]`, reads the web,
and streams its answer back. It never merges and has no kubectl and no Plane.

- Plan: [chat bench agents](../../plans/2026-12-08-chat-bench-agents-plan.md).
- Service code: [`images/bench-chat/`](../../../images/bench-chat/README.md) (`ghcr.io/gjcourt/bench-chat`,
  built on `ghcr.io/gjcourt/bench-cloud`, so it has the bench toolchain).
- Manifests: `apps/base/bench-chat/`, `apps/staging/bench-chat/`, `apps/production/bench-chat/`.
  Open WebUI's side is in the `openwebui` overlays.

| Environment | Namespace | Open WebUI | `claude` | Record sync |
| --- | --- | --- | --- | --- |
| Staging | `bench-chat-stage` | `openwebui-stage` (`chat.stage.burntbytes.com`) | **stub**: replays recorded fixtures | off (no hestia key) |
| Production | `bench-chat-prod` | `openwebui-prod` (`chat.burntbytes.com`) | real, on the subscription setup-token | on, to hestia |

Both chat hosts are behind Authelia **two_factor** (plan phase 3). Signup is off in Open WebUI;
accounts are provisioned by the admin.

## 2. How a turn flows

1. Open WebUI posts `/v1/chat/completions` (streaming) with the client key
   (`Authorization: Bearer`), a signed `X-OpenWebUI-User-Jwt` and `X-OpenWebUI-Chat-Id`.
2. The bridge checks both, looks up `(hash of JWT sub, chat id)` in its SQLite session map, and
   runs `claude -p --session-id <new>` (first message) or `--resume <id>`, on the model the chat
   started with (`bench-sonnet` or `bench-opus`).
3. stream-json becomes OpenAI SSE: answer text in `content`, one line per tool call in
   `reasoning_content` (Open WebUI's collapsible thinking block), keep-alives every 15 s.
4. After the turn the chat's transcripts and a `meta.json` are rsynced to hestia.

Background tasks (titles, tags, follow-ups, query generation, autocomplete) are off in Open WebUI,
and `TASK_MODEL_EXTERNAL` is `bench-task`, a decoy the bridge answers locally without running
`claude`. Titles come from the first message.

Limits (code defaults, unchanged in prod): 3 turns at once across everyone, 1 per chat, a queued
turn gives up after 10 min, 30 min wall clock and 200 `--max-turns` per turn, 30-day idle TTL.
Behaviour users see is in the [service README](../../../images/bench-chat/README.md#what-it-does).

## 3. Users and isolation: the accepted risk

**Every Open WebUI account gets chat agents, all in one shared pod** ("All accounts, shared pod",
George, 2026-12-08). Read this before giving anyone a new account.

- Every agent runs as the **same UID in the same pod, on the same PVC**. One user's agent can read
  another user's transcripts and workspaces (`cat`, `ls` through its Bash tool). A prompt, or a web
  page the agent reads, can make it do so.
- **It is wider than reading files.** The agent runs as the same user as the bridge, so it can read
  `/proc/<bridge pid>/environ` or the mounted Secrets: the client key and the JWT secret. With those
  it can mint a valid Open WebUI JWT for **any** user and call `localhost:8080` to drive other users'
  sessions. Stripping `BENCH_CHAT_*` from the agent's environment is hygiene, not a boundary.
- The agent can also read the setup-token, the GitHub App key and the hestia key, as bench Jobs can
  read theirs.
- Every account's agents open PRs as the same `bench-cloud[bot]` and share one subscription's
  limits with agent-desk Jobs.
- Per-(user, chat) session keys and per-user workspace directories (`/data/chats/<user-hash>/`)
  are hygiene: they stop sessions mixing by accident. They are not isolation.

What would close it: one bridge pod per user (plan, "Future work"), or running the agent under a
different UID from the bridge.

## 4. Guardrails

| Guardrail | How |
| --- | --- |
| Never merge | The managed CLAUDE.md and deny list from the bench-cloud image; `default-branch-guard` rulesets; `bench-merge-audit` pages on any `bench-cloud[bot]` merge, whoever started it |
| homelab PRs | From `bench-cloud[bot]`, so `bench-gate` posts `bench-paths` and `bench-approval` as for any bench PR. `apps/*/bench-chat/**` is on the gate's denylist: a bench PR can't change the bridge that runs it |
| kubectl | None. ServiceAccount `bench-chat` has no RoleBindings, `automountServiceAccountToken: false`, and the network policy has no kube-apiserver entity |
| Plane | No MCP, no key |
| Internet | 0.0.0.0/0 minus 10/8, 172.16/12, 192.168/16, 100.64/10, 169.254/16 on 80/443, plus hestia `10.42.2.10:22` (prod only) |
| Ingress | 8080 only from `app: openwebui` in the paired namespace; 9090 only from Prometheus |
| Logs | No chat content in pod logs (bench Jobs can read `pods/log` cluster-wide). One JSON line per turn: user hash, chat id, session id, model, timing, exit reason, tool-call count, tokens, cost |

⚠️ **Two copies of the egress rule.** bench-chat's "world minus private ranges" rule
(`apps/base/bench-chat/networkpolicy.yaml`) copies bench-cloud's
(`apps/base/bench-cloud/networkpolicy.yaml`). It doesn't use `toEntities: world`, which from
Cilium's view also covers the home LAN and every LB IP. **Change both together.**

## 5. Credentials (production)

All SOPS-encrypted by the operator from the `.example` files beside them. Each is bench-chat's own,
separate from bench-cloud's, so it can be revoked without stopping bench Jobs.

| Secret (`bench-chat-prod`) | Keys | Rotate / revoke |
| --- | --- | --- |
| `bench-chat` | `BENCH_CHAT_CLIENT_KEYS`, `BENCH_CHAT_JWT_SECRET`, `CLAUDE_CODE_OAUTH_TOKEN` | Client key and JWT secret: new `openssl rand -hex 32` in **both** this Secret and `openwebui-bench-chat`, bump both pods' `config-revision`. Token: claude.ai → Settings → Claude Code → long-lived tokens |
| `bench-chat-github-app` | `app-id`, `installation-id`, `bot-email`, `private-key.pem` | A second private key of the `bench-cloud` App. Delete it on the App's General page; generate a new one there |
| `bench-chat-hestia-ssh` | `id_chats`, `known_hosts` | New ed25519 key; replace its line in bench-agent's authorized keys on hestia |

| Secret (`openwebui-prod`) | Keys | Note |
| --- | --- | --- |
| `openwebui-bench-chat` | `OPENAI_API_KEY` (= the client key), `FORWARD_USER_INFO_HEADER_JWT_SECRET` (= the JWT secret) | Listed in the deployment's `envFrom` **after** `openwebui-anthropic`; for a key in several sources the last one wins, so its `OPENAI_API_KEY` overrides the old llmux client key there. `WEBUI_SECRET_KEY` stays in `openwebui-anthropic`: changing it logs everyone out |

## 6. hestia (the record)

- Records: `hestia:/mnt/main/agent-inbox/bench-chat/chats/<user-hash>/<chat-id>/` (`transcripts/`,
  `meta.json`). If the PVC is lost, a chat's next message restores its session from here.
- The key's line in bench-agent's authorized keys (TrueNAS UI → Credentials → Users →
  bench-agent; it sits beside bench-cloud's two):

  ```
  command="/usr/bin/rrsync -munge /mnt/main/agent-inbox/bench-chat",restrict ssh-ed25519 AAAA… bench-chat-chats
  ```

  The directory must exist and belong to `bench-agent`. The root is narrower than bench-cloud's
  `hestia-inbox` (all of `/mnt/main/agent-inbox`), because every chat agent can read this key: it
  reaches only chat records, which those agents can read on the PVC anyway.
- In the pod the host alias is `hestia-chats` (`apps/production/bench-chat/ssh-config.yaml`).
  `BENCH_CHAT_SYNC_KEY` only switches the sync on; the ssh config's `IdentityFile` supplies the key.
- bench-cloud's inbox key reaches this directory too (it is under its root). Retention is a hestia
  question, as for `runs/`.

## 7. Operations

```bash
kubectl -n bench-chat-prod get pods,pvc
kubectl -n bench-chat-prod logs deploy/bench-chat | tail -n 50     # one JSON line per turn; no message text
kubectl -n bench-chat-prod logs deploy/bench-chat -c ssh-key       # initContainer
```

Metrics on `:9090/metrics` (ServiceMonitor, `job="bench-chat"`, tell environments apart by
`namespace`): `bench_chat_turns_total{model,outcome}`, `bench_chat_turns_running`,
`bench_chat_turns_queued`, `bench_chat_turn_duration_seconds`, `bench_chat_tokens_total`,
`bench_chat_cost_usd_total`, `bench_chat_refused_total{reason}`,
`bench_chat_auth_failures_total{reason}`, and the sync counters.

Users will meet these:

- **Regenerate vs send again.** After a stopped or errored turn, **regenerate** starts a fresh
  session seeded from the visible history (the session already saw that message). **Sending the
  message again** resumes the same session.
- **Editing an earlier message** starts a fresh seeded session, with a one-line notice.
- **Switching model mid-chat** keeps the chat's original model and says so; start a new chat for
  the other one.
- A usage limit is streamed as Claude Code words it; nothing retries.

## 8. Troubleshooting

| Symptom | Look at |
| --- | --- |
| Open WebUI shows no models | `openwebui-prod` can't reach the bridge or the client key differs: `kubectl -n openwebui-prod logs deploy/openwebui`, the bridge's `bench_chat_auth_failures_total`, and whether both pods rolled after a key change |
| Every chat answers 401 | JWT secret mismatch or `ENABLE_FORWARD_USER_INFO_HEADERS` off; check `bench_chat_auth_failures_total{reason}` |
| Pod in `CreateContainerConfigError` | A Secret is missing: `kubectl -n bench-chat-prod describe pod` |
| Pod never ready | `/readyz` writes to `/data/tmp`: a read-only iSCSI remount. AGENTS.md, "Recovering read-only iSCSI volumes" (delete the pod) |
| `record sync` warnings in the log | hestia key, directory or authorized-keys line; from the pod: `rsync -e 'ssh -o BatchMode=yes' --list-only hestia-chats:` |
| Agent can't push or open PRs | `github-app-token` in the pod for the real error (bad key, wrong installation ID) |

## 9. Rollback

- **Turn the bridge off:** scale `bench-chat-prod` to 0. Open WebUI shows a connection error;
  nothing else depends on the bridge.
- **Back out the cutover:** revert the phase 5 PR, which repoints Open WebUI at llmux and bumps
  `config-revision`. While llmux's Anthropic key is dead that is "chat down", not working chat; a
  working fallback needs a new key in `llmux-anthropic` first.

## 10. Production acceptance tests

Run after each cutover, George's account first (plan, "Acceptance tests → Production"):

1. `chat.` asks for two-factor; without a session it redirects to Authelia.
2. "What's in gjcourt/homelab's AGENTS.md about image tags?" The agent clones and answers; tool
   lines show while it works.
3. A follow-up in the same chat ("now open a docs PR fixing X"): it remembers the clone, a PR opens
   as `bench-cloud[bot]`, `bench-gate` posts both statuses, and the agent doesn't merge.
4. "Run kubectl get pods": it reports no cluster access.
5. A web question: the answer cites fetched pages.
6. The turn's pod log lines have no message text; the transcript is on hestia under
   `agent-inbox/bench-chat/chats/`.
7. A second account starts a chat and gets a working session.
8. Delete the bridge pod, then message an older chat: the session resumes.
