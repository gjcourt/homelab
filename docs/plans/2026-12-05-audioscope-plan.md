---
status: planned
last_modified: 2026-12-05
summary: "audioscope: health metrics, alerts and a Grafana dashboard for the three DietPi audio nodes and the Snapcast server"
---

# Plan: audioscope — health monitoring for the house audio nodes

## Decision

George, 2026-12-05: "I want to set up a health monitoring dashboard for these boxes. I'd like a
comprehensive set of panels that are high ROI to tell me how well the system is functioning."

"These boxes" are the three DietPi audio nodes provisioned by `hosts/dietpi-audio/`:

| Node | IP | DAC |
|---|---|---|
| `kitchen` | `10.42.2.38` (wired; also WiFi `10.42.7.138`) | Topping D50s |
| `living-room` | `10.42.2.39` (router reservation) | Topping D90 III Discrete |
| `office` | `10.42.4.148` (Family VLAN) | Topping DX5 II |

Each runs `go-librespot` (per-room Spotify Connect) and `snapclient` (whole-house Snapcast,
server `snapcast-prod` at `10.42.2.37`). None of them exports any metric today.

## Why: the 2026-12-05 failure was invisible

Recorded by the /desk orchestrator. On 2026-12-05 George reported "I can't connect Spotify and
the volume control is not working" in the kitchen. What the boxes showed:

- **Spotify:** `go-librespot` on `kitchen` (up since 2026-07-26, 131 days) rejected every
  zeroconf login from an iPhone with `login5: INVALID_CREDENTIALS`. `living-room` showed
  the same error. Both still advertised over mDNS and answered `getInfo`, so they looked healthy
  from outside.
- **Volume:** Snapcast had the kitchen client at 4%, but the D50s hardware mixer stayed at 97%
  (−4 dB). `snapclient` received the volume (`ServerSettings ... volume: 85`) but had stopped
  applying it to ALSA. A restart fixed it: after it, 50% → −18 dB and 85% → −4 dB.
- **Clock:** `living-room` was 28 s behind, and neither `kitchen` nor `living-room` reports
  `NTPSynchronized=yes`.

Nothing alerted, and nothing would have shown any of this on a dashboard. Every signal below is
chosen because it would have caught one of these, or the failure modes already recorded in
`docs/operations/apps/snapcast.md` (DAC unplugged, node on the wrong IP, custom script never ran).

## The dashboard (what George sees)

Follows `~/src/agents/UI.md`: the answer first, detail below it, n/a never shown as 0.

**Row 1 — "Is music working in each room?"** One stat per room: green only if every check in
row 2 passes, otherwise red with the name of the first failing check
(e.g. "kitchen — Spotify login failing").

**Row 2 — The playback path, per room** (status grid, room × check):

| Check | Source | Catches |
|---|---|---|
| Node reachable | `up{job="audioscope-node"}` | box down, IP moved |
| `go-librespot` running + its uptime | node_exporter systemd collector | crash; long-uptime wedge |
| Spotify login OK | textfile: count of `INVALID_CREDENTIALS` / `refused zeroconf` / `failed creating new session` in the journal, 15 min | **12-05 Spotify failure** |
| Spotify Connect answers | textfile: local `GET :4070/?action=getInfo` status | zeroconf server dead |
| `snapclient` running + connected | systemd + Snapcast server `connected` | client dropped off |
| Volume applied | textfile: the last volume `snapclient` logged (`ServerSettings ... volume: N`) vs the ALSA mixer dB from `amixer` — flag when they disagree for >2 min | **12-05 volume failure** |
| DAC present | textfile: USB DAC card in `/proc/asound/cards` | DAC unplugged or powered off |
| Clock synced | `node_timex_sync_status`, `node_timex_offset_seconds` | **living-room −28 s** |

**Row 3 — Snapcast server and streams:** stream state timeline (`spotify`, `navidrome`,
`default`: playing / idle); which group each client is on; per-client volume and mute; client
`lastSeen` age.

**Row 4 — Audio quality:** per-node rate of `snapclient` resync events (`pBuffer->full`),
"No chunk received" gaps, and ALSA underruns, all as rates from the journal. The `pBuffer->full`
lines are noisy even when healthy (≈23/h on `living-room`), so this panel shows a trend
against each node's own baseline rather than a red/green.

**Row 5 — Host health:** CPU temperature and `vcgencmd get_throttled` flags
(under-voltage is the usual Pi failure), memory, root-fs use, load, uptime, wired link and WiFi
signal (`kitchen` is dual-homed).

## Alerts

All `severity: warning`, so they go to the existing non-paging warnings email (see the Alertmanager routes in `infra/controllers/kube-prometheus-stack/values.yaml`): a box down for 10 min;
`go-librespot` or `snapclient` inactive for 5 min; Spotify login failures ≥3 in 15 min;
volume mismatch for 5 min; DAC missing for 5 min; clock offset >2 s for 15 min; throttling flag
set. Plus `AudioscopeTextfileStale` so a dead collector is not mistaken for health.

## Implementation

1. **Node side, in git (`hosts/dietpi-audio/`).** Extend `Automation_Custom_Script.sh` (it is
   idempotent) to install `prometheus-node-exporter` from Debian with the systemd, timex and
   textfile collectors, plus `audioscope-collect` (a small shell script on a 30 s systemd timer
   that writes `/var/lib/prometheus/node-exporter/audioscope.prom`). Enable time sync while
   there. Roll out by re-running the script on each node over SSH, one node at a time, checking
   `:9100/metrics` after each.
2. **Snapcast exporter.** A sidecar in the `snapcast` pod that polls `Server.GetStatus` on
   `localhost:1780` and exports per-client and per-stream gauges. Stock Python image plus a
   ConfigMap script, no new image to build.
3. **Scrape.** `infra/configs/audioscope/scrapeconfig.yaml` for the three nodes on `:9100`, and
   a ServiceMonitor for the sidecar. The sidecar's metrics port needs an ingress rule from
   `monitoring` in `apps/base/snapcast/networkpolicy.yaml`. **Verify** first that Prometheus can reach `10.42.4.148`
   (Family VLAN, routed through the UCGF). If the firewall blocks it, `office` needs a rule or
   a wired drop, which is George's call.
4. **Rules + dashboard.** `PrometheusRule` for the alerts; `infra/configs/dashboards/audioscope-cm.yaml`.
   Render it with uirec (read-only token) and fix what reads badly before calling it done.
   **Volume mapping.** `snapclient`'s hardware mixer is not linear in dB (measured on `kitchen`:
   50% → −18 dB, 85% → −4 dB), so "disagree" needs the expected dB for a given percent. Derive
   the curve from the `snapclient` source for the installed version and check it against those
   two points before writing the rule; until then, alert only on the unambiguous case (Snapcast
   volume changed and the mixer value did not move within 2 min).
5. **Runbook.** Add an audioscope section to `docs/operations/apps/snapcast.md`, including
   the 12-05 fix (`systemctl restart go-librespot snapclient`).

Each step is its own PR, merged on George's word. Cluster-side steps (2–4) go through staging
as usual; the staging Snapcast exporter only reads `snapcast-stage` and drives no device. Step 1
changes physical nodes that only production uses, so it has no staging run: its PR is
validated with `bash -n` and a dry run on one node, then rolled out node by node.

## Open questions for George

- Should `office` be monitored if the Family VLAN blocks scraping, or only the two wired rooms
  at first?
- Should a failing Spotify login restart `go-librespot` automatically, or only alert?
  Recommendation: alert only until we have seen a few, then decide.
