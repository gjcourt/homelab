"""Announce cluster services on the LAN over mDNS/DNS-SD.

mDNS is link-local multicast, so an announcement made inside a pod network never
reaches the LAN. This runs with hostNetwork and announces each configured
service at its LoadBalancer IP. It only announces: traffic goes straight from
the client to that IP.
"""

import ipaddress
import os
import re
import signal
import sys
import threading
from pathlib import Path

import yaml
from zeroconf import IPVersion, ServiceInfo, Zeroconf

TYPE_RE = re.compile(r"^_[A-Za-z0-9-]{1,15}\._(tcp|udp)$")
HOST_RE = re.compile(r"^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
KEYS = {"name", "type", "host", "address", "port", "txt"}


def parse_service(raw):
    """Turn one config entry into a ServiceInfo, or raise ValueError."""
    if not isinstance(raw, dict):
        raise ValueError("each service must be a mapping")
    missing = KEYS - {"txt"} - raw.keys()
    unknown = raw.keys() - KEYS
    if missing or unknown:
        raise ValueError(f"missing keys {sorted(missing)}, unknown keys {sorted(unknown)}")
    name, stype, host, port = raw["name"], raw["type"], raw["host"], raw["port"]
    if not isinstance(name, str) or not 0 < len(name.encode()) <= 63:
        raise ValueError("name must be 1-63 bytes")
    if not TYPE_RE.match(str(stype)):
        raise ValueError(f"{name}: type must look like _http._tcp")
    if not HOST_RE.match(str(host)):
        raise ValueError(f"{name}: host must be a single lowercase DNS label")
    if type(port) is not int or not 0 < port < 65536:
        raise ValueError(f"{name}: port must be 1-65535")
    address = ipaddress.IPv4Address(raw["address"])
    txt = raw.get("txt") or {}
    if not isinstance(txt, dict) or not all(isinstance(v, str) for v in txt.values()):
        raise ValueError(f"{name}: txt values must be quoted strings")
    return ServiceInfo(
        f"{stype}.local.",
        f"{name}.{stype}.local.",
        port=port,
        addresses=[address.packed],
        properties=txt,
        server=f"{host}.local.",
    )


def load(text):
    config = yaml.safe_load(text)
    services = config.get("services") if isinstance(config, dict) else None
    if not isinstance(services, list) or not services:
        raise ValueError("config needs a non-empty 'services' list")
    infos = [parse_service(s) for s in services]
    names = [i.name.lower() for i in infos]
    if len(set(names)) != len(names):
        raise ValueError("duplicate service name and type")
    return infos


def main():
    infos = load(Path(os.environ.get("CONFIG", "/etc/mdns-publisher/config.yaml")).read_text())
    ready = Path(os.environ.get("READY_FILE", "/tmp/ready"))
    ready.unlink(missing_ok=True)

    stop = threading.Event()
    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, lambda *_: stop.set())

    # Bind only the node's LAN address, never the CNI interfaces.
    zc = Zeroconf(interfaces=[os.environ["HOST_IP"]], ip_version=IPVersion.V4Only)
    try:
        for info in infos:
            # cooperating_responders skips the uniqueness probe: after a crash
            # the gateway's reflector may still hold our own old record.
            zc.register_service(info, cooperating_responders=True)
            print(f"announcing {info.name} -> {info.parsed_addresses()[0]}:{info.port}")
        ready.touch()
        stop.wait()
    finally:
        ready.unlink(missing_ok=True)
        # Sends goodbye packets so the entries leave device pickers at once.
        zc.unregister_all_services()
        zc.close()
        print("withdrawn")
    return 0


if __name__ == "__main__":
    sys.exit(main())
