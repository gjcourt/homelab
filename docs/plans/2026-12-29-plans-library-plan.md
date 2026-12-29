---
status: planned
last_modified: 2026-12-29
summary: "plans.burntbytes.com: LAN-only, login-gated static site for project plans, starting with George's purchased woodgears.ca plans, served read-only from hestia over NFS"
---

# Plans library (plans.burntbytes.com)

## Goal

Open the purchased woodgears.ca plans, a search page over them, and George's build specs from any
device at home, including a phone or tablet in the shop. The site is reusable: plans for other
projects can be added later as files, with no new app, hostname or deploy.

## Constraints

- **The plans are paid, copyrighted work.** The author asks buyers not to post them on the internet.
  The site is therefore LAN-only and requires a login.
- **This repo is public.** No drawings, cut lists, order links or page content go in Git or in a
  container image. Git holds only the manifests.

## Design

| Piece | Choice |
| --- | --- |
| Hostname | `plans.burntbytes.com` (George, 2026-12-29) |
| Layout | One folder per collection, starting with `/woodgears/`, and a landing page at `/` that lists them |
| Content | Static HTML, about 180 MB plus saved public pages, in a new hestia dataset |
| Storage | Read-only NFS PV and PVC, modelled on `apps/production/audiobookshelf/nfs-media.yaml` |
| Server | Stock `nginx-unprivileged`, one replica, port 8080, no custom image |
| Route | `app-gateway-production`, modelled on `apps/base/finance-dashboard/httproute.yaml` |
| Login | Authelia ExternalAuth filter, `one_factor` |
| Outside access | Not public: the hostname is not added to the Cloudflare tunnel. George's WireGuard VPN clients can probably reach it, and still have to log in |
| Network policy | Ingress from the gateway and kubelet only; egress DNS only |
| Environments | Production only, as with `finance-dashboard` |

Search runs in the browser from a generated index file, so there is no database or backend.

George's checklist answers on a build spec are stored in each browser. They do not sync between
devices.

## Steps

1. **Content (operator).** Create the hestia dataset and a read-only NFS export limited to the
   cluster nodes. Copy the library with `rsync`, without the original zips. Directories 0755, files
   0644, so nginx (uid 101) can read them.
2. **Login PR, merged first.** Add the namespace to `apps/production/authelia/referencegrant.yaml`
   and a `one_factor` rule to `apps/production/authelia/configuration.yaml`. Authelia's default
   policy is `bypass`, and a running pod keeps its old rules until it restarts. If the route landed
   in the same PR, the site could briefly load with no login. Confirm the new Authelia pod is
   running with the rule before step 3.
3. **App PR.**
   - `apps/base/plans-library/`: namespace (labelled `http-ingress: "true"`), Deployment with a
     readiness probe, Service, HTTPRoutes with the ExternalAuth filter, CiliumNetworkPolicy.
   - `apps/production/plans-library/`: overlay, PV and PVC.
   - Add the overlay to `apps/production/kustomization.yaml`.
4. **Verify** with the checks below, then add a Homepage tile and a runbook. If the tile gets a
   `siteMonitor`, it needs a network policy rule and an Authelia bypass limited to a health path
   that serves no plan content.

Updating later: re-run the index builder on the Mac, then `rsync` again. No deploy is needed.

Adding a collection: copy its folder next to `woodgears/` and add a line to the landing page. Every
collection gets the same LAN-only access and login, so anything that needs different access gets its
own site.

## Acceptance checks

- [ ] A signed-out request for a drawing's direct URL redirects to Authelia and returns no content
- [ ] The hostname is absent from the tunnel config and does not load over cellular data with the VPN off
- [ ] After login, the landing page links to `/woodgears/`, and its search, drawings and full-size template PDFs open on a phone
- [ ] Writing to the mount from the pod fails
- [ ] No plan content in the PR diff

## Rollback

1. In a quiet window, revert the app PR. Removing a gated HTTPRoute can make unrelated routes answer
   403 ([cilium#49132](https://github.com/cilium/cilium/issues/49132), see
   `docs/architecture/gateway-auth.md`).
2. Check that `home.burntbytes.com` and `hass.burntbytes.com` return 200.
3. Only once the route is gone, revert the login PR.

The PV uses `Retain` and the mount is read-only, so the files on hestia are not touched.

## Open question for George

Does anyone else have an Authelia account? `one_factor` lets in every Authelia user. If others have
accounts, limit the rule to chosen people with a `subject`. If not, `one_factor` is enough.
