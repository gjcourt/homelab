# go-librespot image

A small image containing the `go-librespot` release binary, checksum-verified
at build time so pods don't need GitHub at startup.

- Binary: `/usr/local/bin/go-librespot`. Runtime: `debian:bookworm-slim` (the
  release binaries link against glibc and ALSA).
- Built by `.github/workflows/build-go-librespot.yml` and pushed to
  `ghcr.io/gjcourt/go-librespot`. The older `gjcourt/go-librespot:v0.6.2-1` on
  Docker Hub was built by hand.

## Updating

Set `GO_LIBRESPOT_VERSION` and both checksums in the Dockerfile:

```sh
gh api repos/devgianlu/go-librespot/releases/tags/<version> \
  -q '.assets[]|"\(.name) \(.digest)"'
```

Stay on **v0.10.8 or later**. Around 2026-12-07 a Spotify-side change broke
zeroconf sign-in on older versions; v0.10.8 fixes it.
