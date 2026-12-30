<#
.SYNOPSIS
  Transcode disc rips to x265 and push them to the hestia media library.

.DESCRIPTION
  Single parameterised replacement for transcode-batch.ps1, transcode-batch2.ps1,
  transcode-batch3.ps1, transcode-extras.ps1 and chain-extras.ps1, which had all
  drifted apart while re-implementing the same push logic.

  The queue is DATA (a TSV file), not code, so adding a title never means editing
  this script.

  Two defects from the previous generation are fixed here:

  1. VALIDATION. The old scripts gated success on ffmpeg's exit code alone. On
     2026-08-04 ffmpeg exited 0 after 3m09s on a 137-minute film and a
     72MB / 108kbps file was pushed and marked DONE, then the local copy deleted.
     This script validates the OUTPUT before pushing: duration within tolerance,
     bitrate above a floor, AND a real decoded frame. Duration and bitrate alone
     are not enough - a broken stream can report the right duration.

  2. SUBTITLE BACKPRESSURE DEADLOCK - ROOT CAUSE, found 2026-08-29.
     Mapping subtitles into the ENCODE pass (`-map 0:s?` + `-c:s copy`) can make
     ffmpeg silently encode almost nothing. If any mapped output stream produces
     packets very rarely - a forced-narrative subtitle track with 8 cues across a
     137-minute film - its output queue never fills, so the demuxer never blocks.
     ffmpeg then reads the ENTIRE source into RAM (21.5 GB observed on a 40 GB
     input), reaches EOF, and shuts down CLEANLY with ~195,000 video packets
     still queued and never encoded.
     The result passes every naive check: exit code 0, correct container
     duration, video packets present across the whole timeline. Only 1671 of
     197,304 frames were actually encoded - and x265 encoded those 1671
     perfectly, at 5028 kb/s and QP 19.56. The encoder was never the problem.
     Fix: encode video+audio ONLY, then mux subtitles back in a separate
     `-c copy` pass where nothing can starve. Colour metadata, frame rate and
     rate control were all investigated and are all irrelevant - they were
     coincidences of the one title that happened to have a sparse track.

  3. AUDIO TRACKS END EARLY IN A COMBINED ENCODE - found 2026-12-02.
     Encoding video and every audio track in ONE ffmpeg pass silently stopped
     the DTS tracks partway through the film. Harry Potter 3-6 all landed with
     both English tracks (DTS-HD MA + DTS core, the only DTS on those discs)
     ending at 40-43 minutes of a 2.5-hour film; Goblet of Fire lost EVERY
     audio track at 1:23. Exit code 0, no warning at -v warning, and every gate
     passed: track count, channels, duration, frame count, decoded picture.
     Reproduced on a fresh Azkaban rip: the raw rip's English runs the full
     2:21; audio encoded alone came out complete (398,579 packets); the same
     audio encoded alongside libx265 stopped at 42:13. The cut point moves
     between runs (43:20 on the original load), so it is a scheduling problem
     inside ffmpeg, not the disc - and the AC3 tracks next to it were fine.
     Fix: encode video and audio in SEPARATE passes and join them in a
     `-c copy` pass, the same cure as (2). And gate on where every audio track
     ENDS, not just how many there are.
     ⚠️ The separate audio pass was NOT enough (found 2026-12-04). One ffmpeg
     pass encoding all 12 Azkaban audio tracks still ended both English DTS
     tracks at 47:35, exit 0, no warning (the audio-length gate refused it).
     Measured on the same rip with ffmpeg N-125716: the English DTS track
     alone to AAC, alone to PCM, and with two other tracks all reached the
     full 2:21:43; only the 12-track pass cut it. So the trigger is the number
     of streams in one pass, not the codec or the disc.
     Fix: ONE ffmpeg pass PER AUDIO TRACK (at most 4 at once), then one
     `-c copy` join of video + every track. Verified on Azkaban: all 12 tracks
     end at 8503 s after the encodes, the join, and the subtitle mux.

.PARAMETER Queue
  TSV file, one title per line: <source path><TAB><Library Name>[<TAB><Library Dir>]
  Blank lines and lines starting with # are ignored.
  <Library Name> is the FILE name (no extension). <Library Dir> is optional and
  relative to media/video; it defaults to movies/<Library Name>, so existing
  movie queues are unchanged. TV: a dir like
  tv/Show (Year)/Season 01 with a name like Show (Year) - S01E01.
  The dir must be under movies/, tv/, tv-anime/ or music-videos/.

.EXAMPLE
  .\transcode.ps1 -Queue .\queue.tsv
  .\transcode.ps1 -Queue .\queue.tsv -DryRun
  .\transcode.ps1 -Queue .\queue.tsv -WaitForIdle
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)][string]$Queue,
  [int]$Bitrate    = 4700,   # kbps target
  [int]$MinKbps    = 1500,   # reject below this - the encode is broken
  [double]$DurTolPct = 1.0,  # output VIDEO must end within this % of where the source's does
  [int]$MinFreeGB  = 60,     # refuse to start without this much headroom
  [int]$MinFrameKB = 100,    # a decoded frame smaller than this is near-blank
  [switch]$DryRun,           # validate the queue and exit, encode nothing
  [switch]$WaitForIdle,      # wait for any other ffmpeg to finish first
  [switch]$Replace           # re-encode titles already in the library
)

$ErrorActionPreference = 'Continue'
$FFDIR = 'C:\ffmpeg\ffmpeg-master-latest-win64-gpl\bin'
$FF    = Join-Path $FFDIR 'ffmpeg.exe'
$FP    = Join-Path $FFDIR 'ffprobe.exe'
# ⚠️ Same root cause that mangled every non-ASCII music tag (see
# import-music.ps1): PowerShell decodes native output - and Get-Content -
# in the OEM codepage, not UTF-8. A queue line for "Amélie" or "Léon" would
# push a mojibake filename to the library. Fail closed rather than silently
# mis-name a film.
try { [Console]::OutputEncoding = [Text.UTF8Encoding]::new($false) } catch { }
$OutputEncoding = [Text.UTF8Encoding]::new($false)
if ([Console]::OutputEncoding.CodePage -ne 65001) {
  Write-Output "ABORT: console encoding is CP$([Console]::OutputEncoding.CodePage), not UTF-8 (65001)."
  exit 5
}

$HST   = 'truenas_admin@10.42.2.10'
$HBASE = '/mnt/main/family'
$WORK  = 'C:\media-work'

function Log($m) { Write-Output ((Get-Date).ToString('yyyy-MM-dd HH:mm:ss') + ' ' + $m) }
function Probe($f, $entries, $stream) {
  $a = @('-v','quiet','-show_entries',$entries,'-of','default=noprint_wrappers=1:nokey=1')
  if ($stream) { $a = @('-select_streams',$stream) + $a }
  (& $FP @a $f 2>$null)
}
function Dur($f) { $d = Probe $f 'format=duration' $null; if ($d) { [double]$d } else { 0 } }
# AAC bitrate scaled to the channel count, because the whole point is to STOP
# flattening everything to stereo. 64k/channel is the usual rule of thumb;
# stereo keeps the 160k this script has always used.
function AacBitrate([int]$ch) {
  if ($ch -le 1) { return 96 }
  if ($ch -le 2) { return 160 }
  return 64 * $ch          # 5.1 -> 384k, 7.1 -> 512k
}
# Where each audio track ENDS, in stream order: the last packet timestamp found
# in the final $Window seconds of the file, or -1 if the track has no packets
# there at all (it stopped before the window). Reads only the tail, so it costs
# a seek rather than a pass over a 30 GB rip.
function AudioEnds($f, [double]$dur, [int]$Window = 180) {
  $idx = @(Probe $f 'stream=index' 'a' | ForEach-Object { [int]"$_".Trim() })
  $last = @{}
  $from = [math]::Max(0, [math]::Floor($dur - $Window))
  # ⚠️ ffprobe sometimes STOPS EARLY on this read and still exits 0. Measured
  # 2026-12-02 on the Azkaban rip: the same command returned 90,010 packets,
  # then 2, then 90,010 again (cause unconfirmed; a MakeMKV rip was writing to
  # the same disk). A short read can only make a track look SHORTER, never
  # longer, so read up to three times and keep each track's furthest packet.
  # Stop as soon as every track reaches the end; a truly truncated track costs
  # all three reads and stays short in every one of them.
  $done = $false
  for ($try = 1; $try -le 3 -and -not $done; $try++) {
    if ($try -gt 1) { Start-Sleep -Seconds 5 }
    $pk = @(& $FP -v quiet -select_streams a -show_entries packet=stream_index,pts_time -of csv=p=0 -read_intervals "$from%" $f 2>$null)
    foreach ($ln in $pk) {
      $p = "$ln".Trim() -split ','
      if ($p.Count -lt 2 -or $p[1] -notmatch '^[\d.]+$') { continue }
      $s = [int]$p[0]; $t = [double]$p[1]
      if (-not $last.ContainsKey($s) -or $t -gt $last[$s]) { $last[$s] = $t }
    }
    $done = @($idx | Where-Object { -not $last.ContainsKey($_) -or $last[$_] -lt ($dur - 10) }).Count -eq 0
  }
  # No packets from ANY track in three reads means the read failed, not that
  # every track is short. Say so instead of guessing.
  if ($last.Count -eq 0) { return $null }
  ,@($idx | ForEach-Object { if ($last.ContainsKey($_)) { $last[$_] } else { -1 } })
}
# Where the VIDEO track ends: the furthest packet timestamp in the final $Window
# seconds, or -1 if there is no video packet there at all. This, not
# format=duration, is what the duration gate compares: the container duration
# also counts subtitle display times, and a PGS caption running past the last
# frame inflates it. Seen 2026-12-27 on Spider-Verse t33: video and audio ended
# at 203.5 s in source and output alike, the output's container said 206.8 s,
# and a correct encode failed at delta=1.57%. Same short-read caution as
# AudioEnds: up to three reads, keep the furthest packet.
function VideoEnd($f, [double]$dur, [int]$Window = 180) {
  $from = [math]::Max(0, [math]::Floor($dur - $Window))
  $best = -1.0
  for ($try = 1; $try -le 3; $try++) {
    if ($try -gt 1) { Start-Sleep -Seconds 5 }
    $pk = @(& $FP -v quiet -select_streams v:0 -show_entries packet=pts_time -of csv=p=0 -read_intervals "$from%" $f 2>$null)
    foreach ($ln in $pk) { $t = "$ln".Trim().TrimEnd(','); if ($t -match '^[\d.]+$' -and [double]$t -gt $best) { $best = [double]$t } }
    if ($best -ge ($dur - 10)) { break }
  }
  $best
}
# ⚠️ Every remote READ goes through Invoke-SshRead (ledger.ps1), never through
# ssh stdout. Win32-OpenSSH's ssh.exe (9.5.6.2 here) can fail to exit when its
# stdout is a pipe and the remote printed anything - well below the 12288-byte
# threshold ledger.ps1 first recorded. Measured 2026-10-05: `ssh -n host "echo
# yes"` hung 6/6 through a pipe and finished in 0.1 s redirected to a file. This
# script hung forever on the post-push sha256sum of March of the Penguins, and
# on this very existence check for a title already in the library. It is not
# deterministic (import-music's piped reads completed on 2026-10-01), which is
# exactly why reads go through a file regardless. Writes that print nothing are
# unaffected.
function OnHestia($rel) { (Invoke-SshRead -RemoteHost $HST -Cmd "sudo -n test -f '$HBASE/$rel' && echo yes") -match 'yes' }

. (Join-Path $PSScriptRoot 'ledger.ps1')
$RUN_ID = (Get-Date).ToUniversalTime().ToString('yyyyMMddTHHmmssZ')
Initialize-Ledger -RemoteHost $HST -RunId $RUN_ID
function VLedger([string]$event, [object[]]$records) { Write-Ledger -Event $event -Records $records; if ($records) { Log "  ledger: $event x$($records.Count)" } }
function VLedgerRun([string]$event, [string]$note) { Write-LedgerRun -Event $event -Note $note; Log "  ledger: $event" }

foreach ($t in @($FF, $FP)) { if (-not (Test-Path $t)) { Log "ABORT: missing $t"; exit 1 } }
if (-not (Test-Path $Queue)) { Log "ABORT: queue not found: $Queue"; exit 1 }
New-Item -ItemType Directory -Path $WORK -Force | Out-Null

# ---- parse queue -------------------------------------------------------
$items = @()
foreach ($line in [IO.File]::ReadAllLines($Queue, [Text.UTF8Encoding]::new($false))) {
  $l = $line.Trim()
  if (-not $l -or $l.StartsWith('#')) { continue }
  $parts = $l -split "`t+"
  if ($parts.Count -lt 2) { Log "SKIP malformed queue line: $l"; continue }
  $nm  = $parts[1].Trim()
  $dir = if ($parts.Count -ge 3 -and $parts[2].Trim()) { $parts[2].Trim().Trim('/') } else { "movies/$nm" }
  # Both end up inside single-quoted remote shell commands and Windows paths:
  # refuse anything that could escape the library root or break the quoting,
  # rather than land a file somewhere nobody will look for it.
  if ($nm -match '[\\/:*?"<>|'']') { Log "SKIP bad Library Name (path/quote chars): $l"; continue }
  if ($dir -notmatch '^(movies|tv|tv-anime|music-videos)/' -or $dir -match '\.\.|[\\:*?"<>|'']') {
    Log "SKIP bad Library Dir (must be under movies/, tv/, tv-anime/ or music-videos/): $l"; continue
  }
  $items += [pscustomobject]@{ Src = $parts[0].Trim(); Name = $nm; Dir = $dir }
}
if (-not $items) { Log 'ABORT: queue is empty'; exit 1 }

# ---- preflight: report everything before encoding anything -------------
Log "== PREFLIGHT ($($items.Count) titles) =="
$runnable = @()
foreach ($i in $items) {
  if (-not (Test-Path $i.Src)) { Log ("  MISSING src  : " + $i.Name + "  <= " + $i.Src); continue }
  $d = Dur $i.Src
  if ($d -le 0) { Log ("  UNREADABLE   : " + $i.Name); continue }
  $rel = "media/video/$($i.Dir)/$($i.Name).mkv"
  $onHestia = OnHestia $rel
  if ($onHestia -and -not $Replace) { Log ("  SKIP on hestia: " + $i.Name); continue }
  if ($onHestia) { Log ("  REPLACING     : " + $i.Name + " (already in the library)") }
  $nsub = @(Probe $i.Src 'stream=index' 's').Count
  # Every audio stream, not just the first. Channels and language are read here
  # so the encode can preserve both instead of discarding them.
  $achan = @(Probe $i.Src 'stream=channels' 'a')
  $alang = @(Probe $i.Src 'stream_tags=language' 'a')
  $adesc = @(for ($k = 0; $k -lt $achan.Count; $k++) {
    "$(if ($k -lt $alang.Count -and $alang[$k]) { $alang[$k] } else { 'und' })/$($achan[$k])ch"
  }) -join ' '
  Log ("  QUEUED       : " + $i.Name + "  " + [math]::Round($d/60,1) + "min  subs=" + $nsub + " (muxed after encode, never mapped into it)")
  Log ("                 audio=" + $achan.Count + "  [" + $adesc + "]")
  if ($achan.Count -eq 0) { Log ("  NO AUDIO     : " + $i.Name + " -- skipping"); continue }
  $runnable += [pscustomobject]@{ Src = $i.Src; Name = $i.Name; Dir = $i.Dir; Dur = $d; Subs = $nsub
                                  AChan = $achan; ADesc = $adesc }
}
Log ("== PREFLIGHT DONE: $($runnable.Count) to encode ==")
# The preflight loop variable outlives its loop. Until 2026-10-14 the ENCODED and
# LANDED rows below read $i.Src instead of $it.Src, so every title in a run was
# recorded against the LAST queued file - and verify-before-delete keys on that
# path. Drop it here so a stray $i is $null (no Src, never deletable), not wrong.
Remove-Variable i
VLedgerRun 'RUN_START' "queue=$Queue titles=$($items.Count) runnable=$($runnable.Count) bitrate=$Bitrate dryrun=$DryRun"
VLedger 'QUEUED' @($runnable | ForEach-Object {
  [pscustomobject]@{ Scope='title'; Title=$_.Name; Src=$_.Src; Note='preflight passed' } })
if ($DryRun) { VLedgerRun 'RUN_END' 'dry run'; Log 'DRY RUN - stopping here'; exit 0 }
if (-not $runnable) { Log 'nothing to do'; exit 0 }

if ($WaitForIdle) {
  while (Get-Process ffmpeg -ErrorAction SilentlyContinue) { Log 'another ffmpeg is running, waiting 60s'; Start-Sleep -Seconds 60 }
}

# ---- encode ------------------------------------------------------------
foreach ($it in $runnable) {
  $name = $it.Name
  $dest = "media/video/$($it.Dir)"; $rel = "$dest/$name.mkv"
  $free = (Get-PSDrive C).Free / 1GB
  if ($free -lt $MinFreeGB) { Log ("ABORT low disk: " + [math]::Round($free,1) + "GB < ${MinFreeGB}GB"); break }

  $local = Join-Path $WORK "$name.mkv"
  if (Test-Path $local) { Remove-Item $local -Force; Log "removed stale local for $name" }
  Log ("START $name  src=" + [math]::Round($it.Dur/60,1) + "min  free=" + [math]::Round($free,0) + "GB" + $(if ($it.NeedsColour) { '  (+BT.709)' } else { '' }))

  # STAGE 1 - video + audio ONLY. Subtitles are deliberately NOT mapped here:
  # a sparse subtitle track defeats demuxer backpressure and silently drops
  # ~99% of frames (see header). `-tag:v hvc1` is also gone - it is an
  # MP4-family FourCC and meaningless in Matroska.
  # `-v warning -stats` (not -loglevel error): the failing run was invisible
  # precisely because ffmpeg's own frame=/time= line was suppressed.
  $va = Join-Path $WORK "$name.va.mkv"
  if (Test-Path $va) { Remove-Item $va -Force }
  # ⚠️ EVERY audio stream, at its OWN channel count. This used to be
  # `-map 0:a:0 -c:a aac -b:a 160k -ac 2`: the FIRST audio stream only,
  # downmixed to stereo. Measured 2026-09-20 on The Tale of the Princess
  # Kaguya - the disc carries eng/eng/jpn/jpn/fra in DTS 5.1 and the library
  # copy came out as a single 2-channel English AAC track. For a Ghibli film
  # that silently discards the original Japanese audio, and it did the same to
  # every other title this script has ever encoded. No `-ac`, so the source
  # layout survives; bitrate scales with channels.
  # ⚠️ Video in one pass, then ONE PASS PER AUDIO TRACK, joined by a copy pass
  # (header, defect 3). A single pass carrying all 12 Harry Potter audio tracks
  # silently ended the English DTS tracks at ~47 minutes; one track per pass
  # reaches the end every time. Up to $AudioJobs passes run at once.
  $vOnly = Join-Path $WORK "$name.v.mkv"
  $aParts = @(for ($k = 0; $k -lt $it.AChan.Count; $k++) { Join-Path $WORK "$name.a$k.mka" })
  foreach ($p in @($vOnly) + $aParts) { if (Test-Path $p) { Remove-Item $p -Force } }
  $vArgs = @('-nostdin','-y','-hide_banner','-v','warning','-stats','-i',$it.Src,
             '-map','0:v:0','-an','-sn','-c:v','libx265','-b:v',"${Bitrate}k", $vOnly)
  & $FF @vArgs
  if ($LASTEXITCODE -ne 0) { Log "FAIL video encode (exit $LASTEXITCODE): $name"; continue }
  $AudioJobs = 4
  $running = @(); $failed = @()
  for ($k = 0; $k -lt $it.AChan.Count; $k++) {
    while (@($running | Where-Object { -not $_.P.HasExited }).Count -ge $AudioJobs) { Start-Sleep -Seconds 5 }
    $ch = 2; if ("$($it.AChan[$k])" -match '^\d+$') { $ch = [int]$it.AChan[$k] }
    # No `-ac`, so the source layout survives; bitrate scales with channels.
    $argLine = "-nostdin -y -hide_banner -v warning -nostats -i `"$($it.Src)`" -map 0:a:$k -vn -sn -c:a aac -b:a $(AacBitrate $ch)k `"$($aParts[$k])`""
    $proc = Start-Process -FilePath $FF -ArgumentList $argLine -NoNewWindow -PassThru -RedirectStandardError "$($aParts[$k]).err"
    $null = $proc.Handle   # without a cached handle, ExitCode reads back empty
    $running += [pscustomobject]@{ K = $k; P = $proc }
  }
  foreach ($r in $running) { $r.P.WaitForExit(); if ($r.P.ExitCode -ne 0) { $failed += "track $($r.K) exit $($r.P.ExitCode)" } }
  if ($failed.Count) {
    Log "FAIL audio encode: $name -- $($failed -join '; ')"
    foreach ($r in $running) { if ($r.P.ExitCode -ne 0) { Get-Content "$($aParts[$r.K]).err" -Tail 5 | ForEach-Object { Log "    a$($r.K): $_" } } }
    Remove-Item (@($vOnly) + $aParts) -Force -ErrorAction SilentlyContinue
    continue
  }
  $jArgs = @('-nostdin','-y','-hide_banner','-v','warning','-i',$vOnly)
  foreach ($ap in $aParts) { $jArgs += @('-i', $ap) }
  $jArgs += @('-map','0:v:0')
  for ($k = 0; $k -lt $aParts.Count; $k++) { $jArgs += @('-map', "$($k + 1):a:0") }
  $jArgs += @('-c','copy',$va)
  & $FF @jArgs
  $joinExit = $LASTEXITCODE
  Remove-Item (@($vOnly) + $aParts + @($aParts | ForEach-Object { "$_.err" })) -Force -ErrorAction SilentlyContinue
  if ($joinExit -ne 0) { Log "FAIL video+audio join (exit $joinExit): $name"; continue }

  # ---- FRAME-COUNT GATE: the check that would have caught this on day one ----
  # ffmpeg exits 0 having encoded 0.85% of the frames, so exit code proves
  # nothing. Compare frames actually present against the SOURCE's frame count.
  # ⚠️ This used to be duration x r_frame_rate, which is wrong for any soft-
  # telecined NTSC DVD: the MPEG-2 stream holds 23.976 progressive frames with
  # pulldown flags, but the container reports 30000/1001 - and the encode
  # inherits that tag. Measured 2026-10-05 on March of the Penguins: source and
  # output both 115,408 frames, full 4,813 s duration, yet the gate computed
  # ~144,260 expected (80%) and refused a perfect encode. The packet count is
  # exact for both cases; the encode maps v:0 with no rate change, so a good
  # run matches it frame for frame. Duration x rate stays as the fallback.
  $expected = 0
  $srcCnt = & $FP -v error -select_streams v:0 -count_packets -show_entries stream=nb_read_packets -of default=nw=1:nk=1 $it.Src 2>$null
  if ("$srcCnt".Trim() -match '^\d+$') { $expected = [int]"$srcCnt".Trim() }
  # ⚠️ Field-coded (PAFF) interlaced H.264 stores each FIELD as its own packet,
  # so the source reports twice as many packets as frames. Measured 2026-10-26
  # on the Iron Giant Signature Edition SD extras: 6,000 source packets for a
  # 100 s, 29.97 fps clip, a perfect 3,000-frame encode, and the gate refused it
  # at exactly 50% - every 480i extra on the disc, while every 1080p title passed.
  # When the packet count is ~2x what duration x rate allows, count frames, not
  # fields. Soft telecine (above) goes the other way, so it is untouched.
  if ($expected -gt 0) {
    $sfps = Probe $it.Src 'stream=r_frame_rate' 'v:0'
    $sn,$sd = ($sfps -split '/')
    $sfpsVal = if ($sd) { [double]$sn / [double]$sd } else { [double]$sn }
    $nominal = $it.Dur * $sfpsVal
    if ($nominal -gt 0 -and $expected -gt 1.9 * $nominal) {
      Log ("  field-coded source: $expected packets for ~" + [math]::Round($nominal) + " frames - expecting " + [math]::Round($expected / 2))
      $expected = [math]::Round($expected / 2)
    }
  }
  if ($expected -le 0) {
    $fps = Probe $va 'stream=r_frame_rate' 'v:0'
    $num,$den = ($fps -split '/')
    $fpsVal = if ($den) { [double]$num / [double]$den } else { [double]$num }
    $expected = [math]::Round($it.Dur * $fpsVal)
  }
  # nb_frames is 'N/A' for plenty of muxers - casting that to [int] throws, and
  # with $ErrorActionPreference='Continue' the throw is printed as a scary
  # stack trace in the middle of a run that then succeeds anyway. The packet
  # count below is the real answer; treat an unparseable value as 0 and fall
  # through to it quietly.
  $nbRaw  = Probe $va 'stream=nb_frames' 'v:0'
  $actual = 0
  if ($nbRaw -match '^\d+$') { $actual = [int]$nbRaw }
  if ($actual -le 0) {
    $cnt = & $FP -v error -select_streams v:0 -count_packets -show_entries stream=nb_read_packets -of default=nw=1:nk=1 $va 2>$null
    $actual = [int]$cnt
  }
  $framePct = if ($expected -gt 0) { $actual / $expected * 100 } else { 0 }
  if ($framePct -lt 99) {
    Log ("FAIL frame count: $name has $actual frames, expected ~$expected (" + [math]::Round($framePct,2) + "%) -- keeping local. This is the subtitle-backpressure signature.")
    continue
  }
  Log ("  frames OK: $actual / ~$expected (" + [math]::Round($framePct,1) + "%)")

  # STAGE 2 - mux the subtitle tracks back in a pure copy pass, where a sparse
  # stream cannot starve anything.
  if ($it.Subs -gt 0) {
    # -map 0:a, not 0:a:0 - a copy pass that took only the first track would
    # throw away exactly what stage 1 was just fixed to keep.
    & $FF -nostdin -y -hide_banner -v warning -i $va -i $it.Src -map '0:v:0' -map '0:a' -map '1:s' -c copy $local
    if ($LASTEXITCODE -ne 0) { Log "FAIL subtitle mux: $name -- keeping $va"; continue }
    Remove-Item $va -Force
  } else { Move-Item $va $local -Force }

  # ---- validation gate ------------------------------------------------
  if (-not (Test-Path $local)) { Log "FAIL no output file: $name"; continue }
  $outLen = (Get-Item $local).Length
  $outDur = Dur $local
  if ($outDur -le 0) { Log "FAIL unreadable output: $name"; continue }
  # Compare where the VIDEO ends, not the container duration (see VideoEnd).
  $srcVEnd = VideoEnd $it.Src $it.Dur
  $outVEnd = VideoEnd $local $outDur
  if ($srcVEnd -le 0 -or $outVEnd -le 0) {
    Log ("FAIL duration: $name -- no video packets in the last 180 s of $(if ($srcVEnd -le 0) { 'the source' } else { 'the output' }) -- keeping local")
    continue
  }
  $durDelta = [math]::Abs($outVEnd - $srcVEnd) / $srcVEnd * 100
  $kbps = [math]::Round($outLen * 8 / $outDur / 1000)
  if ($durDelta -gt $DurTolPct) { Log ("FAIL duration delta=" + [math]::Round($durDelta,2) + "% (video ends at " + [math]::Round($outVEnd,1) + "s, source " + [math]::Round($srcVEnd,1) + "s) : $name -- keeping local"); continue }
  if ($kbps -lt $MinKbps) { Log ("FAIL bitrate ${kbps}kbps < ${MinKbps}kbps : $name -- keeping local"); continue }
  # the check the old scripts lacked: prove there is a picture
  $png = Join-Path $WORK '_verify.png'
  Remove-Item $png -ErrorAction SilentlyContinue
  $mid = [int]($outDur / 2)
  & $FF -nostdin -y -hide_banner -loglevel error -ss $mid -i $local -frames:v 1 $png 2>$null
  if (-not (Test-Path $png)) { Log "FAIL no decodable frame at ${mid}s : $name -- keeping local"; continue }
  $pngKB = [math]::Round((Get-Item $png).Length / 1KB)
  Remove-Item $png -Force
  if ($pngKB -lt $MinFrameKB) { Log "FAIL frame at ${mid}s only ${pngKB}KB (near-blank) : $name -- keeping local"; continue }
  # ---- AUDIO-TRACK GATE ------------------------------------------------
  # The same lesson as the frame-count gate: ffmpeg exits 0 while quietly
  # dropping streams, so the exit code proves nothing. The old `-map 0:a:0`
  # discarded four of Kaguya's five tracks and NOTHING complained - the file
  # played, the duration matched, the bitrate was fine. Count them.
  $outChan = @(Probe $local 'stream=channels' 'a')
  if ($outChan.Count -ne $it.AChan.Count) {
    Log ("FAIL audio tracks: $name has $($outChan.Count), source has $($it.AChan.Count) [$($it.ADesc)] -- keeping local")
    VLedger 'VERIFY_FAIL' @([pscustomobject]@{ Scope='title'; Title=$name; Bytes=$outLen
                             Note="audio tracks $($outChan.Count) != source $($it.AChan.Count)" })
    continue
  }
  # Channels must survive too: the bug was a downmix, not only a drop.
  $chanOut = ($outChan -join ',')
  $chanSrc = ($it.AChan -join ',')
  if ($chanOut -ne $chanSrc) {
    Log ("FAIL audio channels: $name is [$chanOut], source is [$chanSrc] -- keeping local")
    VLedger 'VERIFY_FAIL' @([pscustomobject]@{ Scope='title'; Title=$name; Bytes=$outLen
                             Note="channels $chanOut != source $chanSrc" })
    continue
  }
  # ---- AUDIO-LENGTH GATE ------------------------------------------------
  # Count and channels both passed on four films whose English tracks stopped
  # at ~40 minutes (header, defect 3). Check where every track ENDS against the
  # same track in the source. A track the source itself ends early is left
  # alone; one the source carries to the end must reach the end here too.
  $srcEnds = AudioEnds $it.Src $it.Dur
  $outEnds = AudioEnds $local $outDur
  if ($null -eq $srcEnds -or $null -eq $outEnds) {
    Log ("FAIL audio length: $name -- could not read the last 180 s of $(if ($null -eq $srcEnds) { 'the source' } else { 'the output' }) -- keeping local")
    continue
  }
  $short = @()
  for ($k = 0; $k -lt $srcEnds.Count; $k++) {
    if ($srcEnds[$k] -lt 0) { Log ("  note: source audio track $k has no packets in the last 180 s - not checked"); continue }
    $o = if ($k -lt $outEnds.Count) { $outEnds[$k] } else { -1 }
    if ($o -lt 0 -or ($srcEnds[$k] - $o) -gt 5) {
      $short += "track $k ends $(if ($o -lt 0) { 'before the last 180 s' } else { "at $([math]::Round($o))s" }), source at $([math]::Round($srcEnds[$k]))s"
    }
  }
  if ($short) {
    Log ("FAIL audio length: $name -- " + ($short -join '; ') + " -- keeping local")
    VLedger 'VERIFY_FAIL' @([pscustomobject]@{ Scope='title'; Title=$name; Bytes=$outLen
                             Note=("audio ends early: " + ($short -join '; ')) })
    continue
  }
  Log ("  audio OK: $($outChan.Count) track(s), channels [$chanOut], every track reaches the end")
  Log ("VALIDATED $name  " + [math]::Round($outLen/1GB,2) + "GB  ${kbps}kbps  dur_delta=" + [math]::Round($durDelta,3) + "%  frame=${pngKB}KB")

  # ---- push, verify the BYTES, only then delete local -------------------
  # ⚠️ This used to compare `stat -c %s` and delete the local copy on a size
  # match. A size match is not an integrity check: a transfer that lands the
  # right NUMBER of wrong bytes passes it, and the only other copy is then
  # deleted. Hours of encode are not recoverable from a truncated remote file.
  # Hash it, exactly as the music path does before it trusts a landed file.
  $localSha = (Get-FileHash -LiteralPath $local -Algorithm SHA256).Hash.ToLower()
  VLedger 'ENCODED' @([pscustomobject]@{ Scope='title'; Title=$name; Sha=$localSha; Bytes=$outLen
                                         Src=$it.Src; Dest=$rel
                                         Note="validated: duration, bitrate, decoded frame, audio [$($it.ADesc)] full length" })

  $tmp = "/tmp/mediapush_$([guid]::NewGuid().ToString('N')).mkv"
  scp -o BatchMode=yes $local "$($HST):$tmp" | Out-Null
  if ($LASTEXITCODE -ne 0) {
    VLedger 'PUSH_FAIL' @([pscustomobject]@{ Scope='title'; Title=$name; Note='scp to hestia failed' })
    Log "FAIL scp: $name -- keeping local"; ssh -n -o BatchMode=yes $HST "rm -f '$tmp'" | Out-Null; continue
  }
  # ⚠️ Land at a staging name INSIDE the destination and verify THERE, then swap.
  # This used to mv straight onto the final path and hash afterwards, which is
  # fine for a new title and destructive for a re-encode: a corrupt transfer had
  # already replaced a good library file by the time the hash disagreed. The
  # swap is a rename within one dataset, so it is atomic, and a failed verify
  # leaves the existing file untouched.
  $inc = "$rel.incoming"
  # ⚠️ Movie dirs must be group `apps` (gid 568, Radarr) with group write. This
  # used to be a bare `sudo mkdir -p`, which made every new title dir
  # root:truenas_admin 2755 - 71 of them by 2026-11-03, invisible to Radarr's
  # writes while Jellyfin played them fine. Create each MISSING component
  # explicitly and stamp it; never touch a dir that already exists. Outside
  # movies/ nothing manages the tree, so the old behaviour stands.
  if ($it.Dir -like 'movies/*') {
    $mk = @(); $acc = "$HBASE/media/video"
    foreach ($c in ($it.Dir -split '/')) {
      $acc = "$acc/$c"
      $mk += "{ [ -d '$acc' ] || { sudo -n mkdir '$acc' && sudo -n chown truenas_admin:apps '$acc' && sudo -n chmod 2775 '$acc'; }; }"
    }
    $mkCmd = $mk -join ' && '
  } else {
    $mkCmd = "sudo -n mkdir -p '$HBASE/$dest'"
  }
  ssh -n -o BatchMode=yes $HST $mkCmd
  if ($LASTEXITCODE -ne 0) {
    ssh -n -o BatchMode=yes $HST "rm -f '$tmp'" | Out-Null
    VLedger 'PUSH_FAIL' @([pscustomobject]@{ Scope='title'; Title=$name; Dest=$rel; Note='could not create destination dir' })
    Log "FAIL mkdir: $name -- keeping local"; continue
  }
  if ($it.Dir -like 'movies/*') {
    # Check BEFORE landing the file, the way import-music.ps1 checks ownership:
    # a dir Radarr cannot write is a failure, not a warning. An existing dir from
    # before this fix fails here too - run normalize-movie-dirs.ps1.
    # Every dir below movies/ (title dir AND extras/), not just the leaf: an
    # extras/ created now under a pre-fix root-owned title dir would otherwise
    # pass while Radarr still cannot write the title dir.
    $chk = @(); $acc = "$HBASE/media/video/movies"
    foreach ($c in @(($it.Dir -split '/') | Select-Object -Skip 1)) { $acc = "$acc/$c"; $chk += "'$acc'" }
    $lines = @(Invoke-SshRead -RemoteHost $HST -Cmd "stat -c '%G %A' $($chk -join ' ')" | Where-Object { $_ })
    $ga = ($lines -join '; ')
    $bad = ($lines.Count -ne $chk.Count)
    foreach ($ln in $lines) {
      $gs = "$ln".Trim() -split ' '
      if ($gs.Count -ne 2 -or $gs[0] -ne 'apps' -or $gs[1].Length -lt 6 -or $gs[1][5] -ne 'w') { $bad = $true }
    }
    if ($bad) {
      ssh -n -o BatchMode=yes $HST "rm -f '$tmp'" | Out-Null
      VLedger 'PUSH_FAIL' @([pscustomobject]@{ Scope='title'; Title=$name; Dest=$rel; Note="dest dir is '$ga', not group apps with group write" })
      Log "FAIL dir ownership: $HBASE/$dest is '$ga' (need group apps + g+w; see normalize-movie-dirs.ps1) -- keeping local"; continue
    }
  }
  ssh -n -o BatchMode=yes $HST "sudo -n mv '$tmp' '$HBASE/$inc' && sudo -n chown 1028:100 '$HBASE/$inc' && sudo -n chmod 644 '$HBASE/$inc'"
  if ($LASTEXITCODE -ne 0) {
    VLedger 'PUSH_FAIL' @([pscustomobject]@{ Scope='title'; Title=$name; Dest=$rel; Note='move into library failed' })
    Log "FAIL push: $name -- keeping local"; continue
  }
  $remoteSha = ((Invoke-SshRead -RemoteHost $HST -Cmd "sudo -n sha256sum '$HBASE/$inc'") -join '').Trim().Split(' ')[0].ToLower()
  $remoteLen = ((Invoke-SshRead -RemoteHost $HST -Cmd "sudo -n stat -c %s '$HBASE/$inc'") -join '').Trim()
  if ($remoteSha -eq $localSha -and $remoteLen -eq "$outLen") {
    ssh -n -o BatchMode=yes $HST "sudo -n mv '$HBASE/$inc' '$HBASE/$rel'"
    if ($LASTEXITCODE -ne 0) {
      VLedger 'PUSH_FAIL' @([pscustomobject]@{ Scope='title'; Title=$name; Dest=$rel; Note='verified but final swap failed' })
      Log "FAIL swap: $name -- keeping local"; continue
    }
    # LANDED is written only here, after the hash is proven in the library, so a
    # row means "this film is there and it matched" - not "we pushed it".
    VLedger 'LANDED' @([pscustomobject]@{ Scope='title'; Title=$name; Sha=$remoteSha; Bytes=$remoteLen
                                          Src=$it.Src; Dest=$rel; Note='sha256 verified on hestia' })
    Remove-Item $local -Force
    VLedger 'LOCAL_DELETED' @([pscustomobject]@{ Scope='title'; Title=$name; Src=$local
                                                 Note='local copy removed after verification' })
    Log "DONE $name (hestia verified $remoteLen bytes, sha256 $($remoteSha.Substring(0,12)))"
  }
  else {
    # Never leave an unverified file where a reader could mistake it for the real
    # one, and never let it displace what is already there.
    ssh -n -o BatchMode=yes $HST "sudo -n rm -f '$HBASE/$inc'" | Out-Null
    VLedger 'VERIFY_FAIL' @([pscustomobject]@{ Scope='title'; Title=$name; Sha=$localSha; Bytes=$outLen; Dest=$rel
                                               Note="remote sha=$remoteSha len=$remoteLen (discarded .incoming, library untouched)" })
    Log "FAIL verification: $name -- local sha=$localSha len=$outLen / remote sha=$remoteSha len=$remoteLen -- keeping local"
  }
}
VLedgerRun 'RUN_END' "encoded and pushed $($runnable.Count) title(s)"
Log '== ALL DONE =='
