# mdns-publisher

Announces cluster services on the LAN over mDNS/DNS-SD, so phones and computers
discover them the way they discover a physical device. A pod can't do this
itself: mDNS is link-local multicast and stays inside the pod network.

It must run with `hostNetwork: true`. It only announces; clients connect straight
to the service's LoadBalancer IP, whose NetworkPolicy must allow the port.

```yaml
services:
  - name: Snapcast                # what people see in the picker
    type: _spotify-connect._tcp
    host: snapcast                # published as snapcast.local
    address: 192.0.2.10           # LoadBalancer IP
    port: 57621
    txt: {CPath: "/", VERSION: "1.0", Stack: SP}   # values must be strings
```

| Env | Default | Meaning |
|---|---|---|
| `HOST_IP` | required | Node LAN IP; the only interface used |
| `CONFIG` | `/etc/mdns-publisher/config.yaml` | Config path |
| `READY_FILE` | `/tmp/ready` | Exists while everything is announced |

Bad config stops the process at startup. SIGTERM withdraws the announcements.
