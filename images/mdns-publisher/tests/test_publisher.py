import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import publisher  # noqa: E402

GOOD = """
services:
  - name: Snapcast
    type: _spotify-connect._tcp
    host: snapcast
    address: 192.0.2.10
    port: 57621
    txt: {CPath: "/", VERSION: "1.0", Stack: SP}
"""


def test_good_config():
    (info,) = publisher.load(GOOD)
    assert info.name == "Snapcast._spotify-connect._tcp.local."
    assert info.server == "snapcast.local."
    assert info.parsed_addresses() == ["192.0.2.10"]
    assert info.port == 57621
    assert info.properties[b"CPath"] == b"/"
    assert info.properties[b"VERSION"] == b"1.0"


@pytest.mark.parametrize(
    "old,new",
    [
        ("_spotify-connect._tcp", "spotify"),
        ("host: snapcast", "host: snapcast.local"),
        ("192.0.2.10", "not-an-ip"),
        ("57621", "0"),
        ("57621", "true"),
        ('"1.0"', "1.0"),
        ("port:", "prot:"),
    ],
)
def test_bad_entries_are_refused(old, new):
    with pytest.raises(ValueError):
        publisher.load(GOOD.replace(old, new))


@pytest.mark.parametrize("text", ["", "services: []", "[]"])
def test_empty_config_is_refused(text):
    with pytest.raises(ValueError):
        publisher.load(text)


def test_duplicates_are_refused():
    entry = GOOD.split("services:\n")[1]
    with pytest.raises(ValueError, match="duplicate"):
        publisher.load(GOOD + entry)
