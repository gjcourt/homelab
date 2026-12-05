---
status: planned
last_modified: 2026-12-04
summary: "Prove every rip and library copy end to end, and gate SFPL returns on that proof"
---

# Media integrity: prove the copy before the disc goes back

## The rule

**A borrowed disc does not go back to SFPL until its library copy has passed
every check below.** Every check exists to make that verdict trustworthy;
the return report (step 1) is what turns it into a decision.

## Why

On 2026-12-02/03 a library-wide check found **21 films whose audio stops
early** and **6 damaged files**, all loaded through this pipeline or before it,
all with the source disc long since returned. Every one has to be borrowed
again. Two causes, both silent:

- `transcode.ps1` encoded many streams in one ffmpeg pass, which cut some
  audio tracks short. Exit 0, no warning, every gate passed. #2046 split
  video from audio and added an audio-length gate; the gate then caught a
  12-track audio pass still cutting the English DTS at 47:35, and #2056
  fixed it with one pass per audio track. All four Harry Potter reloads
  passed on 2026-12-05.
- Files with large zeroed regions (The Good, the Bad and the Ugly: ~4 GB of
  zeroed 4 MB blocks behind an intact header). A metadata check called it OK.

**Every failure was after minute 40.** Harry Potter's English mix stopped at
~41 min; Dead Reckoning at 93 min; the zeroed blocks run the whole file. A
check that looks at the start, or at one point in the middle, cannot see any
of them. That is the design constraint for everything below.

## What exists today

| Stage | Check | Gap |
| :--- | :--- | :--- |
| Movie rip | none | A damaged rip encodes into a damaged copy that passes every gate, because the gates compare output to source. MakeMKV read errors are not captured. |
| Movie encode | frame count, duration, bitrate, one frame at the midpoint, audio track count + channels, audio length (last 180 s, #2046), sha256 on hestia | Each samples one property. Corruption mid-stream passes all of them. |
| CD import | completeness, AccurateRip (shift 0), byte count | `BAD_TRACKS` imports with a warning; `NOT_IN_AR` / `NO_MATCH` mean *unchecked*, and nothing falls back to the EAC log. |
| Return | none | Nothing joins the ledger to the SFPL checkout list. A disc can go back before its copy is proven. |
| Library | `audio-length-check.py` (#2048), run by hand | Not scheduled; nothing alerts. |

## Coverage requirement (applies to every step)

1. **Full-length checks must prove they reached the end.** Any check that reads
   or decodes a whole file records the last timestamp seen **per track** and
   fails unless every track reaches the end of the film (same tolerance as the
   audio-length gate: within 30 s or 2%). A reader that stops early, or a
   stream that runs dry, is a failure, never a pass. ffmpeg exiting 0 proves
   nothing on its own; that is how the Harry Potter tracks got through.
2. **Sampling checks spread across the whole running time.** Where a check
   samples instead of reading everything (picture checks), it samples at fixed
   fractions of the duration including the last tenth, never only the start
   and never a single midpoint. Proposed: 5%, 25%, 45%, 65%, 85%, 97%.

## Steps

Each step is its own PR. Order is by how much re-borrowing it prevents.

### 1. Safe-to-return report

`return-check` (in `~/src/utility/sfpl`, reading the ledger from hestia): for
every item in `state.csv` with `status=checked_out`, print **RETURN** or
**KEEP: <reason>**. KEEP reasons: not loaded yet; a gate failed; AccurateRip
`BAD_TRACKS`; CD unverifiable (no AR match and no clean EAC log); library copy
fails the re-check (step 4).

**Matching a disc to its library copy by SFPL bib id, not title.** Titles are
fuzzy (editions, remakes: Oldboy 2003 vs 2013). `load.ps1` and
`import-music.ps1` gain `-Bib <id>`, recorded on every ledger row of that load.
Loads without `-Bib` stay possible (owned discs, downloads) but their items
can never show RETURN; they show `KEEP: no bib on ledger`.

### 2. Movie rip check, before encoding

In `build-queue.ps1` (so it runs in dry runs too, while the disc is in the
drive), for the main title and every extra:

- Block walk of the whole rip (the `audio-length-check.py` reader, ported or
  run under ffprobe): every audio and video track reaches the end.
- No zeroed 1 MB blocks after the header.
- MakeMKV log for the title: no read errors / hash failures. Requires MakeMKV
  to save logs (check its settings; enable if off).

Any failure: `REFUSE: re-rip <title> before returning the disc`.

### 3. Full playback check of every encode

In `transcode.ps1`, after the existing gates and before the push:

- `ffmpeg -v error -xerror -i <out> -map 0:v -map 0:a -f null -`, decoding
  **every packet of every video and audio track**, start to finish. Any
  decode error fails the title.
- Per-track last decoded timestamp captured (`-progress` or
  `-show_entries frame=pkt_pts_time` equivalent) and held to the coverage
  requirement above.
- Cost: ~10-15 min per film on the 5600X. Accepted: one re-borrow costs more.
- **Decided 2026-12-04 (George): full check, not sampled.** Borrowing a disc
  again costs far more than 15 minutes of decode, and the disc is in hand
  for weeks anyway, so the check never holds anything up. A sample would almost
  always miss the failures seen so far (a 4 MB zeroed block is a few seconds
  of video). Do not trade this for a sampled check to save time; if
  throughput ever becomes the limit, add capacity instead.
- The single midpoint frame check becomes the six-point sample above.

### 4. Re-check the landed copy on hestia

After the sha256 swap, run `audio-length-check.py` on the landed file. It is
a different reader from the encode-time gates, so it catches a bug in them.
Result is a ledger row (`LIBRARY_CHECK`), which step 1 reads.

### 5. CD verdicts that cannot pass silently

Each disc gets one verdict on the ledger: **VERIFIED** (AccurateRip OK, or a
clean EAC log: Test & Copy CRCs match on every track, no suspicious positions,
no read errors), **BAD** (`BAD_TRACKS`, or a log showing errors), or
**UNVERIFIED** (neither). Only VERIFIED discs can show RETURN. Import is
still never blocked, as today.

### 6. Weekly library audit

A scheduled job on hestia: `audio-length-check.py` over video, `flac -t` over
music. Compares against the previous run and alerts (existing Prometheus
path) on any new failure. Catches damage after loading, which no load-time
check can.

## Not in scope

- Re-borrowing the 18 affected films. That follows the return report: their
  holds are placed in waves as slots free up (tracked in `media-library`).
- Replacing MakeMKV or EAC.

## Done when

- Every SFPL checkout shows RETURN or a KEEP reason, from the ledger, by bib.
- A film with one audio track cut at minute 41, or a zeroed block at minute
  90, fails at rip time or encode time and never lands. Each step's PR carries
  a test that proves it with a deliberately damaged file.
- The weekly audit has run twice and its alert has fired once on a planted
  failure.
