#!/usr/bin/env python3
"""Read-only check that every audio track in a Matroska file runs to the end.

Why: until #2046, transcode.ps1 encoded video and audio in one ffmpeg pass,
which silently cut some audio tracks short (exit 0, no warning). 21 films in
the library were found that way on 2026-12-02. transcode.ps1 now gates each
new encode; this script checks what is already in the library.

How: walks every Cluster and reads each block header (track number +
timestamp), skipping the media data, so a feature film takes 5-15 s on
hestia. It does not trust per-track DURATION tags, which only ffmpeg-written
files carry. Needs only python3 (hestia has no ffprobe).

Run on hestia, against folders or files (stdin is used when no args):
  ssh hestia 'python3 -I - /mnt/main/family/media/video/movies' < audio-length-check.py

Prints TSV, one line per file:
  status  video_end  header_dur  audio_ends  secs  path
status:
  OK        every audio track ends within 30 s (or 2%) of the video
  SHORT     an audio track ends >30 s and >2% before the video
  PARTIAL() the video itself ends >30 s and >2% before the header duration
  BADTS     a timestamp far past the header duration; read the file by hand
  NOVIDEO   no video track
  ERR       not parseable as Matroska (the first bytes are printed). A file
            that is zeros where a block should be lands here: on 2026-12-03
            that found five files from incomplete copies or downloads.
Exit status is 1 if any file is not OK.
"""
import os, struct, sys, time

SEGMENT, INFO, TCSCALE, DURATION = 0x18538067, 0x1549A966, 0x2AD7B1, 0x4489
TRACKS, TRACKENTRY, TRACKNUM, TRACKTYPE = 0x1654AE6B, 0xAE, 0xD7, 0x83
CLUSTER, CTIME, SIMPLEBLOCK, BLOCKGROUP, BLOCK, BLOCKDUR = 0x1F43B675, 0xE7, 0xA3, 0xA0, 0xA1, 0x9B
LEVEL1 = {0x114D9B74, INFO, TRACKS, CLUSTER, 0x1C53BB6B, 0x1941A469, 0x1043A770, 0x1254C367}


def vint(f, keep_marker):
    b = f.read(1)
    if not b:
        return None, 0
    first = b[0]
    n, mask = 1, 0x80
    while n <= 8 and not first & mask:
        mask >>= 1
        n += 1
    if n > 8:
        raise ValueError("bad vint")
    val = first if keep_marker else first & (mask - 1)
    for x in f.read(n - 1):
        val = (val << 8) | x
    unknown = (not keep_marker) and val == (1 << (7 * n)) - 1
    return (-1 if unknown else val), n


def uint(f, d, s):
    f.seek(d)
    return int.from_bytes(f.read(s), "big") if s else 0


def kids(f, start, end):
    pos = start
    while pos < end:
        f.seek(pos)
        eid, _ = vint(f, True)
        if eid is None:
            return
        size, _ = vint(f, False)
        if size is None:
            return
        d = f.tell()
        if size < 0:
            size = end - d
        yield eid, d, size
        pos = d + size


def block_head(f, d):
    f.seek(d)
    track, n = vint(f, False)
    rel = struct.unpack(">h", f.read(2))[0]
    return track, rel


def walk(path):
    with open(path, "rb", buffering=4096) as f:
        f.seek(0, 2)
        fsize = f.tell()
        seg = next(((d, min(d + s, fsize)) for e, d, s in kids(f, 0, fsize) if e == SEGMENT), None)
        if not seg:
            raise ValueError("no segment")
        sd, se = seg
        scale, dur, types, last = 1000000, None, {}, {}
        pos = sd
        while pos < se:
            f.seek(pos)
            eid, _ = vint(f, True)
            if eid is None:
                break
            size, _ = vint(f, False)
            d = f.tell()
            if eid == INFO:
                for e, d2, s2 in kids(f, d, d + size):
                    if e == TCSCALE:
                        scale = uint(f, d2, s2)
                    elif e == DURATION:
                        f.seek(d2)
                        b = f.read(s2)
                        dur = struct.unpack(">f" if s2 == 4 else ">d", b)[0]
            elif eid == TRACKS:
                for e, d2, s2 in kids(f, d, d + size):
                    if e == TRACKENTRY:
                        num = typ = None
                        for e3, d3, s3 in kids(f, d2, d2 + s2):
                            if e3 == TRACKNUM:
                                num = uint(f, d3, s3)
                            elif e3 == TRACKTYPE:
                                typ = uint(f, d3, s3)
                        if num is not None:
                            types[num] = typ
            elif eid == CLUSTER:
                end = d + size if size >= 0 else se
                ct, p = 0, d
                while p < end:
                    f.seek(p)
                    e, _ = vint(f, True)
                    if e is None:
                        break
                    if size < 0 and e in LEVEL1:
                        break  # unknown-size cluster ends where the next level-1 element starts
                    s, _ = vint(f, False)
                    d2 = f.tell()
                    if e == CTIME:
                        ct = uint(f, d2, s)
                    elif e == SIMPLEBLOCK:
                        t, rel = block_head(f, d2)
                        v = ct + rel
                        if v > last.get(t, -1):
                            last[t] = v
                    elif e == BLOCKGROUP:
                        t = v = None
                        bd = 0
                        for e3, d3, s3 in kids(f, d2, d2 + s):
                            if e3 == BLOCK:
                                t, rel = block_head(f, d3)
                                v = ct + rel
                            elif e3 == BLOCKDUR:
                                bd = uint(f, d3, s3)
                        if t is not None and v + bd > last.get(t, -1):
                            last[t] = v + bd
                    p = d2 + s
                pos = p if size < 0 else d + size
                continue
            if size < 0:
                break
            pos = d + size
        k = scale / 1e9
        hdr = dur * k if dur else None
        return hdr, {t: last[t] * k for t in last}, types


def paths(args):
    if not args:
        yield from (l.rstrip("\n") for l in sys.stdin if l.strip())
        return
    for a in args:
        if os.path.isfile(a):
            yield a
            continue
        for dp, dn, fn in os.walk(a):
            dn.sort()
            for n in sorted(fn):
                if n.lower().endswith(".mkv"):
                    yield os.path.join(dp, n)


def main(args):
    bad = 0
    for path in paths(args):
        t0 = time.time()
        try:
            hdr, ends, types = walk(path)
        except Exception as e:  # noqa: BLE001
            with open(path, "rb") as f:
                magic = f.read(12).hex()
            bad += 1
            print(f"ERR\t-\t-\t{type(e).__name__}: {e} magic={magic}\t{time.time()-t0:.0f}\t{path}", flush=True)
            continue
        vids = [ends[t] for t in ends if types.get(t) == 1]
        auds = sorted(t for t in types if types[t] == 2)
        if not vids:
            bad += 1
            print(f"NOVIDEO\t-\t{hdr or 0:.0f}\t-\t{time.time()-t0:.0f}\t{path}", flush=True)
            continue
        vend = max(vids)
        short = [t for t in auds if vend - ends.get(t, 0) > 30 and ends.get(t, 0) < 0.98 * vend]
        st = "SHORT" if short else "OK"
        if hdr and hdr - vend > 30 and vend < 0.98 * hdr:
            st = f"PARTIAL({st})"
        if hdr and vend > 2 * hdr + 60:
            st = "BADTS"
        bad += st != "OK"
        a = " ".join(f"t{t}={ends.get(t, 0):.1f}" for t in auds)
        print(f"{st}\t{vend:.1f}\t{hdr or 0:.1f}\t{a}\t{time.time()-t0:.0f}\t{path}", flush=True)
    return bad


if __name__ == "__main__":
    sys.exit(1 if main(sys.argv[1:]) else 0)
