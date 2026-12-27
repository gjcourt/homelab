# mdns-publisher

Announces cluster services on the LAN over mDNS, so phones and computers find
them like a physical device. Pods can't do this themselves: mDNS stays inside the
pod network. The UniFi gateway reflects the announcements to the other VLANs.

- One pod with `hostNetwork`, on any node. It only announces; clients connect
  straight to the service's LoadBalancer IP.
- Namespaces: `mdns-publisher-prod`, `mdns-publisher-stage`.
- Config: `apps/<env>/mdns-publisher/config.yaml`. Format: `images/mdns-publisher/README.md`.

| Environment | Announces |
|---|---|
| Production | `Snapcast` (Spotify Connect) at `10.42.2.37:57621` |
| Staging | `Snapcast staging` (web page) at `10.42.2.41:1780` |

## Adding a service

1. It needs a LoadBalancer IP, and its NetworkPolicy must allow the port.
2. Add an entry to the production `config.yaml` with the type and TXT values its
   clients expect.
3. If a guest or IoT network must reach it, allow the IP and port in UniFi too.

This suits protocols where discovery is one mDNS record followed by a plain
connection to the service, such as Spotify Connect, web pages and printers. It
does not make a protocol work that needs more than that; test AirPlay, Google
Cast and HomeKit before relying on them.

## Troubleshooting

- **Nothing announced:** `kubectl logs -n mdns-publisher-prod deploy/mdns-publisher`.
  Bad config stops it at startup and the log names the entry.
- **Check from a Mac:** `dns-sd -B _spotify-connect._tcp local.`, then
  `dns-sd -L Snapcast _spotify-connect._tcp local.`
- **Announced, but a device doesn't list it:** the device can't reach the port.
  Discovery and the connection are separate steps, and each can be blocked.
