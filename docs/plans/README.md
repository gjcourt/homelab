# Plans

This directory contains planning documents for features, migrations, and operational improvements in the homelab.

## File Naming

Plan filenames follow the format:

```
YYYY-MM-DD-<slug>.md
```

The date prefix is the **filing date** — when the plan was first written, not the latest edit. It does not change when the plan is updated; that's what `last_modified` in the front-matter is for. The prefix exists so the filesystem listing and the index below sort chronologically without ambiguity.

The slug is kebab-case and describes the work in 2–6 words.

## Front-Matter Convention

Every plan document **must** include YAML front-matter at the top of the file with the following fields:

```yaml
---
status: <value>
last_modified: YYYY-MM-DD
summary: "One line (<120 chars) describing the work — feeds the generated index below"
---
```

### `status` values

| Value | Description |
| :--- | :--- |
| `planned` | Work has not yet started. The plan exists for future reference. |
| `in-progress` | Actively being worked on; some steps may be complete. |
| `complete` | All steps are done and the feature/change is live in production. |
| `superseded` | This plan was replaced or made obsolete by a different approach. |
| `abandoned` | Decided not to pursue; kept for historical reference. |

### `last_modified`

Use `YYYY-MM-DD` format. Update this field whenever the document is meaningfully changed.

### Optional fields

| Field | Use |
| :--- | :--- |
| `blocked_on: "<reason>"` | An `in-progress` plan that cannot advance — say what unblocks it. |
| `superseded_by: docs/plans/<file>` | Required on `superseded` plans; points at the replacement. |

When a plan's status changes, update `docs/STATUS.md` in the same PR.
(The dashboard lands with Phase B of
[2026-06-10-docs-reorg-status-dashboard.md](2026-06-10-docs-reorg-status-dashboard.md);
until then this step is a no-op.)

## Document Index

Grouped by status, newest filing date first. **Generated — do not edit by
hand.** Edit plan frontmatter and run `make plans-index` (CI fails on drift;
see `scripts/plans-index/`).

<!-- BEGIN PLANS INDEX -->

### In progress (27)

| File | Last modified | Summary |
| :--- | :--- | :--- |
| [2026-12-08-chat-bench-agents-plan.md](2026-12-08-chat-bench-agents-plan.md) | 2026-12-16 | chat.burntbytes.com (Open WebUI) on bench agents: one Claude Code session per chat, bench-only models, two_factor + Authelia SSO |
| [2026-11-14-switch-update-observability-plan.md](2026-11-14-switch-update-observability-plan.md) | 2026-11-15 | Let UniFi auto-update the Rack Switch and gateway unattended: raise the iSCSI replacement_timeout so a reboot can't remount volumes read-only, then detect each reboot, verify recovery automatically, and email only on failure |
| [2026-11-09-hestia-pull-deployer-plan.md](2026-11-09-hestia-pull-deployer-plan.md) | 2026-11-09 | Replace the hestia self-hosted GitHub runner with a hestia-side Git-pull deployer (gha-runner-watchdog generalised to hestia-deployer); shadow, cut over, then retire the runner, its token, deploy-hestia.yml and the runner canary |
| [2026-11-09-alcatraz-pull-deployer-plan.md](2026-11-09-alcatraz-pull-deployer-plan.md) | 2026-11-09 | Give alcatraz the hestia pull model: the same hestia-deployer image with a docker-compose backend (one commit per tick, config-hash diff, compose up -d per project), dry-run beside hestia's, a 24h evidence-gated soak, cutover about a week after hestia's (HOMELAB-112), then delete the never-registered alcatraz runner path (HOMELAB-118) |
| [2026-11-04-accuraterip-on-import-plan.md](2026-11-04-accuraterip-on-import-plan.md) | 2026-11-04 | AccurateRip-check every CD at import time, record results in the rip ledger, archive EAC logs, and generate a bad-disc tally from the ledger |
| [2026-11-02-media-load-entrypoints-plan.md](2026-11-02-media-load-entrypoints-plan.md) | 2026-11-03 | One load.ps1 entry point per media type on daedalus, a generated video queue, and Radarr-correct ownership on new movie dirs |
| [2026-11-01-bench-homelab-paths-plan.md](2026-11-01-bench-homelab-paths-plan.md) | 2026-11-02 | agent-desk Jobs may open homelab PRs in apps/** and docs/**; a required check holds them until George approves the head |
| [2026-10-22-agent-desk-loop.md](2026-10-22-agent-desk-loop.md) | 2026-11-02 | The agent desk loop (lab 03-042 phase 1): a stateless in-cluster dispatcher turns ready Plane tickets into bench-cloud Jobs (up to 24 pods, 6 per playbook without asking), links each PR back to its ticket, and carries questions and mid-run comments through the ticket; sandbox repo first; docs-fix, dep-hold and main-ci playbooks |
| [2026-10-21-plane-lab-project-sync.md](2026-10-21-plane-lab-project-sync.md) | 2026-10-21 | Track lab briefs and repo plans in production Plane: a project per lab category and per repo, a one-time import, then an in-cluster plane-sync CronJob. Briefs: Plane owns status, synced back by PR. Plans (incl. open plan PRs): the repo owns status, Plane mirrors |
| [2026-10-18-plane-staging.md](2026-10-18-plane-staging.md) | 2026-11-02 | Self-hosted Plane CE (the tracker for lab 03-042's agent desk) on staging: Flux HelmRelease of plane-ce with post-render fixes, CNPG Postgres, LAN/VPN only, in-cluster webhooks to the dispatcher, restore drill before production |
| [2026-10-12-music-assistant.md](2026-10-12-music-assistant.md) | 2026-11-06 | Music Assistant replaces the Mopidy/Iris sidecar: play Navidrome to chosen speakers, and per-speaker TTS announcements from HA |
| [2026-10-06-obsidian-livesync.md](2026-10-06-obsidian-livesync.md) | 2026-10-10 | Self-hosted Obsidian sync: one CouchDB in the cluster for the LiveSync plugin, one database per vault, E2EE, S3 backups with a restore drill |
| [2026-09-25-bench-cloud-agent.md](2026-09-25-bench-cloud-agent.md) | 2026-11-02 | bench-cloud: up to 5 parallel Claude Code agents in-cluster — push PRs via a GitHub App, run tests, write to hestia |
| [2026-09-04-hestia-silent-hang-diagnosis.md](2026-09-04-hestia-silent-hang-diagnosis.md) | 2026-09-05 | hestia failed four times in ~29 hours after 57 days of uptime in TWO distinct modes — two kernel panics that self-rebooted in ~3 min and two true hard lockups that sat until reset — and left no record of either because the box had no console, no crashkernel and an ERST pstore that captured nothing; detectors are now armed and one suspect is stopped as a live experiment |
| [2026-07-28-mealie-food-migration.md](2026-07-28-mealie-food-migration.md) | 2026-07-28 | Rename Mealie mealie.burntbytes.com -> food.burntbytes.com (301 old->new, LAN-only) and fix Site Settings: v3.22.0, BASE_URL, SMTP email, OIDC redirect URIs |
| [2026-07-13-immich-photos-images-to-media.md](2026-07-13-immich-photos-images-to-media.md) | 2026-07-13 | Consolidate the Immich photo library from family/images/photos onto the canonical family/media/photos (all media under family/media/ per the assimilation plan); retire family/images/* |
| [2026-07-04-homelabscope.md](2026-07-04-homelabscope.md) | 2026-07-04 | homelabscope — one Prometheus metric family (homelabscope_job_last_success_seconds{job}) + textfile collector + cronjob recording rules + templated staleness/absence alerts + Grafana table monitoring EVERY scheduled homelab job; fixes the orphaned (unscraped) immich-backup metric |
| [2026-07-04-alcatraz-photos-pull.md](2026-07-04-alcatraz-photos-pull.md) | 2026-07-04 | Retire the impossible hestia→alcatraz rsync push-back; alcatraz pulls from hestia as local root via a DSM Task Scheduler job |
| [2026-06-26-alcatraz-gitops-docker.md](2026-06-26-alcatraz-gitops-docker.md) | 2026-07-06 | GitOps push-deploy Docker workflow on alcatraz (Synology) mirroring the hestia GHA-runner model; D1–D3 + first workload (immich-photos-pull) implemented, D4 bootstrap operator-gated — **blocked:** operator bootstrap (P1–P7): confirm arch/DSM, create automation account, bring up the runner compose once over SSH, then flip immich-photos-pull archived→false + pin the image digest |
| [2026-06-17-alertmanager-smtp-alerting.md](2026-06-17-alertmanager-smtp-alerting.md) | 2026-06-17 | Route critical Alertmanager alerts to email via Gmail SMTP (replaces dead Signal channel) |
| [2026-06-16-thermalscope-power-and-headroom.md](2026-06-16-thermalscope-power-and-headroom.md) | 2026-06-17 | thermalscope: add power/energy/cost (RAPL), thermal headroom, and throttle/degradation signals — phases 1–3 live; phase 4 pending |
| [2026-06-01-hestia-photos-sot.md](2026-06-01-hestia-photos-sot.md) | 2026-06-10 | Make hestia the source of truth for family/ + homes/; repoint Immich NFS PV; alcatraz narrows to upload target |
| [2026-05-20-alcatraz-to-hestia-migration.md](2026-05-20-alcatraz-to-hestia-migration.md) | 2026-05-21 | Migrate non-photo data (~870 GiB iSCSI + 3 TiB NFS media) off alcatraz onto hestia ZFS |
| [2026-05-15-hestia-memory-benchmark.md](2026-05-15-hestia-memory-benchmark.md) | 2026-05-15 | STREAM + Intel MLC bandwidth benchmark: 6-DIMM baseline vs 8-DIMM comparison |
| [2026-05-03-snapcast-hifiberry-rollout.md](2026-05-03-snapcast-hifiberry-rollout.md) | 2026-06-10 | Wire kitchen + living-room HifiBerries as snapclients of the in-cluster snapserver |
| [2026-05-02-hermes-bot-k8s.md](2026-05-02-hermes-bot-k8s.md) | 2026-06-10 | Hermes agent (Signal mode) on melodic-muse so the bot is laptop-independent — **blocked:** LLM backend gone (RTX 4090s sold 2026-05-16); deployment scaled to 0 |
| [2026-05-02-critique-remediation.md](2026-05-02-critique-remediation.md) | 2026-05-04 | IaC hardening — close the 22 findings from the 2026-05-02 critique |

### Planned (32)

| File | Last modified | Summary |
| :--- | :--- | :--- |
| [2026-12-29-plans-library-plan.md](2026-12-29-plans-library-plan.md) | 2026-12-29 | plans.burntbytes.com: LAN-only, login-gated static site for project plans, starting with George's purchased woodgears.ca plans, served read-only from hestia over NFS |
| [2026-12-05-breaker-load-map-plan.md](2026-12-05-breaker-load-map-plan.md) | 2026-12-05 | Map every Home Assistant-controllable load to its Leviton smart breaker by toggling loads and watching per-breaker power, never touching a breaker |
| [2026-12-05-audioscope-plan.md](2026-12-05-audioscope-plan.md) | 2026-12-05 | audioscope: health metrics, alerts and a Grafana dashboard for the three DietPi audio nodes and the Snapcast server |
| [2026-12-04-media-integrity-before-return-plan.md](2026-12-04-media-integrity-before-return-plan.md) | 2026-12-04 | Prove every rip and library copy end to end, and gate SFPL returns on that proof |
| [2026-11-09-bench-desk-renovate-plan.md](2026-11-09-bench-desk-renovate-plan.md) | 2026-11-09 | Rename agent-desk to bench-desk (Phase A, own PR, zero lost webhooks), then make Renovate PRs a second bench-desk work source: renovate-review and renovate-fix run as bench-cloud tasks, results go back as a sha-bound commit status + held-by-review, renovate-automerge stays the only merger with every 2026-09-28 gate; retire the renovate-review CronJob |
| [2026-11-08-agent-sessions-plan.md](2026-11-08-agent-sessions-plan.md) | 2026-11-22 | 03-042 phase 2: Devin-style agent sessions (list, live progress, chat); Matrix vs plane-mobile pane, prototype first |
| [2026-11-07-bench-fleet-dashboard-plan.md](2026-11-07-bench-fleet-dashboard-plan.md) | 2026-11-07 | Grafana dashboard for the bench-cloud agent fleet (Plane HOMELAB, George-only — outside the bench gate): Phase 1 throughput + utilization-vs-cap from kube-state-metrics Job labels, Phase 2 cost/token economics via a new bench-metrics-exporter over the per-run result.json; sliced by playbook/project/model/outcome/time |
| [2026-11-06-homeassistant-overhaul-plan.md](2026-11-06-homeassistant-overhaul-plan.md) | 2026-11-06 | Home Assistant overhaul (Plane HASS): current state, then four workstreams (maintenance reminders, energy tracking, floor plan, everyday-use app) plus the staging-refresh and http-block prerequisites, their order, and the questions only George can answer |
| [2026-11-04-cilium-1-20-external-auth-plan.md](2026-11-04-cilium-1-20-external-auth-plan.md) | 2026-11-04 | Upgrade Cilium 1.19.1 → 1.19.10 → 1.20.4 and gate one_factor hosts with Gateway API ExternalAuth (Authelia), replacing the CiliumClusterwideEnvoyConfig ext_authz filter that never injected |
| [2026-10-25-winpc-claude-code-plan.md](2026-10-25-winpc-claude-code-plan.md) | 2026-10-25 | Claude Code in WSL2 on winpc so the laptop can use George's agents remotely, via Remote Control and SSH over WireGuard |
| [2026-10-19-hestia-transcoder.md](2026-10-19-hestia-transcoder.md) | 2026-10-19 | Move x265 encoding from winpc to a hestia Custom App running 3-4 encodes in parallel; winpc only rips and hands off |
| [2026-10-10-roi-ranked-improvements.md](2026-10-10-roi-ranked-improvements.md) | 2026-10-10 | ROI-ranked fixes from the 2026-10-10 review: S3 backup verification, restore drill, UPS, Pushover, egress lockdown |
| [2026-09-28-renovate-fixer-bench-cloud.md](2026-09-28-renovate-fixer-bench-cloud.md) | 2026-10-08 | Bench-cloud fixes stuck Renovate PRs; mechanical fixes auto-merge, risky go to George; renovate-review kept on subscription billing |
| [2026-09-01-recover-readonly-pvc-script.md](2026-09-01-recover-readonly-pvc-script.md) | 2026-09-01 | implementation plan for scripts/recover-readonly-pvc.sh — the Tier 1 deliverable from the read-only PVC recovery plan; encodes the AGENTS.md runbook with a trap so Flux always resumes, gates on volumeattachment rather than pod count, detects the owning Kustomization instead of hardcoding apps-production, and refuses CNPG outright |
| [2026-09-01-readonly-pvc-recovery.md](2026-09-01-readonly-pvc-recovery.md) | 2026-09-01 | read-only iSCSI remounts have recurred six times and always need an operator; detection is now solved by pvc-writeprobe, so close the remaining gap with a recovery script that encodes the runbook's traps — and deliberately do NOT build a controller that suspends Flux or restarts Postgres |
| [2026-08-18-hestia-sshd-refused-diagnosis.md](2026-08-18-hestia-sshd-refused-diagnosis.md) | 2026-08-18 | hestia's sshd intermittently refuses port 22 while every other service stays up; the MaxStartups theory carried across sessions is disproven, so collect wedged-state evidence before changing any setting — **blocked:** Evidence from the wedged state, which has been destroyed 4-5 times by restarting the service before capturing it. Next wedge: capture from the TrueNAS web Shell over 443 BEFORE restarting. |
| [2026-08-18-hestia-deploy-monitoring-gap.md](2026-08-18-hestia-deploy-monitoring-gap.md) | 2026-08-18 | hestia has no per-container metrics and no signal when the GitHub runner dies, so deploys failed silently for days; close it with an off-cluster canary, post-apply verification, and a container probe on the heartbeat that already exists |
| [2026-08-09-local-deadman-mesh.md](2026-08-09-local-deadman-mesh.md) | 2026-08-09 | Cross-monitor k8s, hestia and alcatraz so each reports the others' death, with healthchecks.io as the arbiter that tells one-box failure from a site event — **blocked:** Operator: are the Talos nodes, hestia and alcatraz on the same UPS/circuit? Determines how much this buys. |
| [2026-08-08-alertmanager-local-durability.md](2026-08-08-alertmanager-local-durability.md) | 2026-08-09 | Gap 2 (deadman) resolved 2026-08-09; the remaining open item is node-local volumes for state across a simultaneous restart |
| [2026-08-05-alertmanager-alert-history.md](2026-08-05-alertmanager-alert-history.md) | 2026-08-05 | Fired-alert history: Grafana state-timeline over Prometheus ALERTS vs. a notification-log webhook receiver |
| [2026-07-20-cd-rip-music-library-pipeline.md](2026-07-20-cd-rip-music-library-pipeline.md) | 2026-08-29 | Repeatable CD-rip pipeline: rip (XLD on macOS / EAC on Windows) -> verify -> tag -> organize -> rsync-over-SSH to hestia dataset -> Navidrome scan |
| [2026-07-06-hestia-data-organization.md](2026-07-06-hestia-data-organization.md) | 2026-07-06 | Dataset taxonomy and data-organization policy for hestia (TrueNAS pool `main`). Fixes the core family-vs-media-vs-archive confusion after the 2026-07-05/06 machine-recovery session. Defines three buckets — family/ (household's own content → Immich, videos, audio, docs), media/ (consumed Jellyfin media), archive/ (cold per-machine restore-only backups) — with a per-artifact home mapping, per-person uid/gid layout for the photo library, dataset-vs-subdir + ZFS property conventions, and a per-bucket snapshot/replication/integrity policy. Flags real gaps found live: main/archive (318G irreplaceable) has NO snapshots and NO quota; the main/media datasets have NO snapshots (media is ALREADY a dataset hierarchy at 1M recordsize — no promotion needed); archive children are plain dirs not per-machine datasets; the archive manifest must diff SOURCE-vs-destination before any drive wipe; photo-staging (82G) is transient scratch to reclaim. |
| [2026-07-05-mac-laptop-archive.md](2026-07-05-mac-laptop-archive.md) | 2026-07-05 | Archive multiple laptops to hestia, mirroring the executed Windows-PC archive. PRIMARY targets are VINTAGE 2010–2012 MacBooks (Snow Leopard/Lion-era), plus a still-older MacBook and a modern MacBook Air. Per machine: living photos → Immich george external library (EXIF-sorted, sha256-deduped, then scan) and a cold archive of everything else → its own ZFS dataset main/archive/<machine-id> (lz4 + snapshot). Vintage path leads with physical capture (Target Disk Mode / drive-pull, ddrescue for failing HDDs) over ancient-SSH network, extracts photos from iPhoto/Aperture packages (not Photos.app/osxphotos), and handles legacy SSH ciphers + HFS+/resource-forks. Modern-Mac path (osxphotos, iCloud rehydrate, FDA, brew rsync) kept as a separate section. Nothing on any source is ever deleted. |
| [2026-07-04-private-cloud-consolidation.md](2026-07-04-private-cloud-consolidation.md) | 2026-07-04 | Consolidate Dropbox (Windows) + Google Drive into a self-hosted private cloud on hestia (Nextcloud recommended); rclone-based migration reused by the iPhone photo-recovery hunt |
| [2026-07-03-finance-umbrella-convergence.md](2026-07-03-finance-umbrella-convergence.md) | 2026-07-03 | Design study for converging finance.burntbytes.com (server-rendered encrypted-YAML dashboard) and ladder.burntbytes.com (local-first React SPA) into one finance umbrella WITHOUT breaking either data model — recommends shared-nav-now, path-based-host-later, no forced SPA merge |
| [2026-06-28-democratic-csi-ssh-to-api-driver.md](2026-06-28-democratic-csi-ssh-to-api-driver.md) | 2026-10-06 | Migrate democratic-csi from the SSH-based driver to the API driver (freenas-api-iscsi) to remove the SSH+sudo dependency — **blocked:** TrueNAS 26.x has no pool.dataset.get_instance; the api-proxy must map the by-id dataset GET to a served method |
| [2026-06-21-bluetooth-presence-system.md](2026-06-21-bluetooth-presence-system.md) | 2026-06-21 | BLE beacon presence/occupancy system (ESPresense → HA → Grafana) for who/how-many is home, per-room |
| [2026-06-16-burntbytes-mailserver.md](2026-06-16-burntbytes-mailserver.md) | 2026-06-16 | Self-hosted mail for burntbytes.com (<10 accounts): Mailu on the cluster + VPS SMTP gateway + SES smarthost |
| [2026-05-09-democratic-csi-least-privilege-key.md](2026-05-09-democratic-csi-least-privilege-key.md) | 2026-05-09 | Migrate democratic-csi to a least-privilege TrueNAS API key |
| [2026-05-06-network-resilience-and-bgp-completion.md](2026-05-06-network-resilience-and-bgp-completion.md) | 2026-05-06 | Unified network resilience + BGP completion plan, phases A-F with GO gates |
| [2026-03-08-drawer-inserts.md](2026-03-08-drawer-inserts.md) | 2026-05-03 | Cardboard drawer insert design (75×32×12 cm) — physical project, no repo artifacts |
| [2026-02-21-linkding-db-restore-plan.md](2026-02-21-linkding-db-restore-plan.md) | 2026-05-03 | Live DR drill: destroy and restore Linkding staging DB (never executed) |

### Complete (21)

| File | Last modified | Summary |
| :--- | :--- | :--- |
| [2026-09-06-crashloop-severity-inversion.md](2026-09-06-crashloop-severity-inversion.md) | 2026-09-11 | immich prod was completely down for ~16 hours and the operator found it before the monitoring did — not because detection failed, but because a broken volume that crashloops its pod downgrades from a critical page to a filtered warning; the worse outcome gets the quieter alert |
| [2026-06-24-control-plane-vip-stable-endpoint.md](2026-06-24-control-plane-vip-stable-endpoint.md) | 2026-06-24 | EXECUTED 2026-06-24 — Talos layer-2 control-plane VIP 10.42.2.26 live on all 3 CP nodes (etcd-elected); apiserver cert regenerated to include all node IPs + the VIP; kubeconfig and talosconfig cut over to the VIP. Nodes were DHCP (not static as drafted); applied per-node in try-mode with no reboots, etcd 3/3 throughout. |
| [2026-06-19-promote-talos-25-to-controlplane.md](2026-06-19-promote-talos-25-to-controlplane.md) | 2026-06-19 | EXECUTED 2026-06-19 — promoted .23 (not .25) to control-plane and removed dead .22, restoring 3-member etcd; cluster now 4 nodes (3 CP + 1 worker) |
| [2026-06-18-finance-dashboard-multipage.md](2026-06-18-finance-dashboard-multipage.md) | 2026-06-18 | finance.burntbytes.com expanded from one balance-sheet page to a 4-page static site (balance sheet, cash flow, STR model, retirement runway) with encrypted-YAML data + interactive client-side charts |
| [2026-06-10-docs-reorg-status-dashboard.md](2026-06-10-docs-reorg-status-dashboard.md) | 2026-06-10 | Docs status legibility: plan frontmatter cleanup, generated index, STATUS.md dashboard, HOMELAB.md migration |
| [2026-06-10-burntbytes-self-host.md](2026-06-10-burntbytes-self-host.md) | 2026-06-10 | burntbytes.com self-hosted on the cluster via Cloudflare tunnel; apex cutover live, GitHub Pages retired |
| [2026-06-02-immich-vectorchord-migration.md](2026-06-02-immich-vectorchord-migration.md) | 2026-10-01 | Migrate Immich CNPG from pgvecto.rs to VectorChord |
| [2026-05-09-monitoring-enhancement.md](2026-05-09-monitoring-enhancement.md) | 2026-06-17 | ServiceMonitor coverage audit, critical-alert Signal routing, Flux reconciliation alerts |
| [2026-05-07-vllm-frontier-model-experiments.md](2026-05-07-vllm-frontier-model-experiments.md) | 2026-05-09 | Stability-first vLLM experiments on 2× 4090 — winner Qwen3.6-35B-A3B-AWQ TP=2 |
| [2026-05-07-guest-vlan-dns-and-hifiberry-access.md](2026-05-07-guest-vlan-dns-and-hifiberry-access.md) | 2026-06-10 | Guest VLAN DNS + HifiBerry speaker access (firewall rules + mDNS reflector) |
| [2026-05-04-phase2-5-completion.md](2026-05-04-phase2-5-completion.md) | 2026-06-10 | Close critique phases 2-5: probe coverage and liveness/readiness gaps (PRs A-D) |
| [2026-05-02-hestia-gha-runner.md](2026-05-02-hestia-gha-runner.md) | 2026-06-10 | Self-hosted GHA runner on hestia for auto-deploy of Custom App compose changes |
| [2026-03-08-adguard-dns-rollout.md](2026-03-08-adguard-dns-rollout.md) | 2026-06-10 | Roll AdGuard Home out as the primary LAN DNS resolver |
| [2026-02-28-network-migration-192-to-10-42-2.md](2026-02-28-network-migration-192-to-10-42-2.md) | 2026-03-06 | Migrate the LAN from 192.168.5.0/24 to 10.42.2.0/24 |
| [2026-02-21-documentation-rewrite-plan.md](2026-02-21-documentation-rewrite-plan.md) | 2026-05-02 | Rewrite all app and infra documentation |
| [2026-02-21-cnpg-backup-upgrade.md](2026-02-21-cnpg-backup-upgrade.md) | 2026-02-27 | Migrate CNPG backups to Barman Cloud Plugin |
| [2026-02-21-cluster-health-dashboards-plan.md](2026-02-21-cluster-health-dashboards-plan.md) | 2026-05-03 | Grafana cluster health dashboard suite |
| [2026-02-21-app-health-dashboards-plan.md](2026-02-21-app-health-dashboards-plan.md) | 2026-05-03 | Grafana application health dashboards |
| [2026-02-17-authelia-smtp-notifier.md](2026-02-17-authelia-smtp-notifier.md) | 2026-06-10 | Replace Authelia filesystem notifier with real SMTP (Gmail app password) |
| [2026-02-15-adguard-ha.md](2026-02-15-adguard-ha.md) | 2026-06-10 | AdGuard Home high-availability: 2 replicas on distinct workers + config sync |
| [2026-02-11-authelia-sso-rollout.md](2026-02-11-authelia-sso-rollout.md) | 2026-05-03 | SSO rollout across all homelab apps |

### Superseded / abandoned (7)

| File | Last modified | Summary |
| :--- | :--- | :--- |
| [2026-05-09-vllm-vision-sidecar.md](2026-05-09-vllm-vision-sidecar.md) | 2026-05-09 | vLLM vision sidecar — reverted on quality (47% vs 70% target on real eBay photos) |
| [2026-05-07-hestia-p2p-enablement.md](2026-05-07-hestia-p2p-enablement.md) | 2026-05-07 | Enable GPU P2P on hestia — blocked by 3-slot 4090 chassis constraints |
| [2026-05-05-bgp-phase4-revision.md](2026-05-05-bgp-phase4-revision.md) | 2026-05-06 | Revised BGP phase 4 (safe L2 removal gate) after wired-client ARP regression — superseded by [2026-05-06-network-resilience-and-bgp-completion.md](2026-05-06-network-resilience-and-bgp-completion.md) |
| [2026-05-04-llama-cpp-benchmarking.md](2026-05-04-llama-cpp-benchmarking.md) | 2026-06-10 | Systematic llama.cpp benchmarking on hestia 4090s — moot after GPU sale |
| [2026-05-02-signal-cli-hermes-rollout.md](2026-05-02-signal-cli-hermes-rollout.md) | 2026-05-03 | Signal-cli + signal-bridge as TrueNAS Custom App; went k8s-native instead — superseded by [2026-05-02-hermes-bot-k8s.md](2026-05-02-hermes-bot-k8s.md) |
| [2026-03-14-navidrome-snapcast-mopidy.md](2026-03-14-navidrome-snapcast-mopidy.md) | 2026-12-20 | Navidrome → Mopidy → Snapcast → HifiBerry audio pipeline — shipped via #895 (2026-06-11), then superseded by Music Assistant — superseded by [2026-10-12-music-assistant.md](2026-10-12-music-assistant.md) |
| [2026-03-08-bgp-rollout.md](2026-03-08-bgp-rollout.md) | 2026-06-10 | L2 → BGP LoadBalancer advertisement with the UCGF; phases 1-3 live, phase 4 reverted — superseded by [2026-05-06-network-resilience-and-bgp-completion.md](2026-05-06-network-resilience-and-bgp-completion.md) |

<!-- END PLANS INDEX -->
