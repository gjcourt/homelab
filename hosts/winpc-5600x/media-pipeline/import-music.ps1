<#
.SYNOPSIS
  Import CD rips from this box into the hestia music library that Navidrome serves.

.DESCRIPTION
  EAC + Picard write well-tagged .flac FLAT into C:\Rips - `NN Title.flac`, not in
  album folders, with several albums interleaved. So the Artist/Album grouping must
  come from TAGS, never from filenames or directory structure.

  Pipeline: read tags -> group -> dedup against the live library -> organise ->
  scp to a hestia scratch dir -> rsync into the library with correct ownership.

  Every guard below exists because the manual version of this pipeline hit the
  problem it guards against, on 2026-08-29:

    * 255-BYTE FILENAMES. Linux caps a filename at 255 BYTES, not characters. A
      Marvin Gaye medley track listing the whole medley came to 259 bytes because
      each curly apostrophe costs 3 in UTF-8; scp failed `Bad message` on that one
      file and silently left the album incomplete. Names are truncated on a
      character boundary before transfer. Navidrome is TAG-DRIVEN, so shortening a
      filename loses nothing.
    * WINDOWS TRAILING DOT. Windows forbids a directory ending in `.`, so
      `Harry Connick, Jr.` becomes `Harry Connick, Jr` here. Linux permits it, so
      the final name is restored on hestia via a rename manifest.
    * COLON CONVENTION. The library uses space-dash-space (`Jazz Steps Out - Rare
      Masters`). A naive `:`->`-` gives `True Love- A Celebration`, a second
      convention. Normalised to ` - `.
    * UNICODE NORMALISATION. An existing artist dir silently becomes a SECOND
      folder if the incoming `e-acute` differs (NFC vs NFD). The rsync dry-run is
      inspected: `.d..t` on an existing artist means merge, `cd+++` means it is
      being created, and that is the bug.
    * DEDUP ON ARTIST **AND** ALBUM. "The Montreux Years" is a series - matching on
      album title alone would have skipped a genuinely new Monty Alexander album
      because Nina Simone's was already present.

.PARAMETER DryRun
  Report what would be imported and stop. Nothing is copied or transferred.
  The AccurateRip check still runs, so a dry run with the disc still in the
  drive is the cheapest moment to find a bad track.

.PARAMETER SkipAccurateRip
  Do not run the AccurateRip check (ar-verify.ps1). For when accuraterip.com is
  unreachable; the import itself never depends on it.

.NOTES
  Does NOT delete anything from C:\Rips. Clearing source rips is operator-only and
  deliberately manual - verify against the library first.
  The pipeline has NO dependency on Kubernetes. It ends when rsync lands the files
  on hestia, which is the source of truth. Navidrome is a downstream CONSUMER: it
  mounts the library read-only over NFS and rescans on ND_SCANSCHEDULE=1h, so it
  updates itself. The rollout-restart command is printed only as a way to see the
  change immediately, and this box has no kubeconfig anyway.
#>
[CmdletBinding()]
param(
  [string]$RipsDir  = 'C:\Rips',
  [string]$Staging  = 'C:\RipsOrg',
  [int]$MaxNameBytes = 200,
  [switch]$DryRun,
  # MusicBrainz release IDs (album MBIDs) allowed through the completeness gate
  # although they are provably incomplete. Per album, never blanket: one named
  # half-album must not open the gate for every other album in C:\Rips.
  # Comma-separated also works, because load.ps1 passes it through -File.
  [string[]]$AllowIncomplete = @(),
  [switch]$SkipAccurateRip,
  [string]$AuditDir = (Join-Path $env:LOCALAPPDATA 'music-rip-audit')
)

$ErrorActionPreference = 'Continue'

# ⚠️ THE ROOT CAUSE OF TWO SEPARATE BUGS, both fixed by these two lines.
# PowerShell decodes a native command's stdout using [Console]::OutputEncoding,
# which defaults to the OEM codepage (437/850) - NOT UTF-8. ffprobe emits UTF-8,
# so every tag containing a non-ASCII character was mangled at the very first
# step, and everything downstream inherited it:
#   * staged folder names were built from the mangled tags, so "Lightnin’
#     Hopkins" reached hestia as "LightninΓÇÖ Hopkins" (3 folders in one run);
#   * dedup compared a mangled tag against a correct library path and missed,
#     so albums already in the library were re-imported as NEW - and Norm()
#     runs FormKD, which decomposes the mojibake "™" into the letters "TM",
#     turning "whos" into "whotms" and guaranteeing the mismatch.
# Measured 2026-09-19. Set this before ANY native command runs.
try { [Console]::OutputEncoding = [Text.UTF8Encoding]::new($false) } catch { }
$OutputEncoding = [Text.UTF8Encoding]::new($false)
# ⚠️ FAIL CLOSED. The setter calls SetConsoleOutputCP and CAN throw in a process
# with no attached console - which is exactly how this script is now meant to be
# launched (detached via Win32_Process Create). With $ErrorActionPreference at
# 'Continue' a throw here would terminate only the statement and let the run
# continue on the OEM codepage: straight back into the bug this fixes, silently,
# while the placeholder machinery faithfully encodes and restores the MOJIBAKE
# names into the library. Assert instead of hoping.
if ([Console]::OutputEncoding.CodePage -ne 65001) {
  Write-Output "ABORT: console encoding is CP$([Console]::OutputEncoding.CodePage), not UTF-8 (65001)."
  Write-Output "Tags would be mis-decoded and mojibake would reach the library. Refusing to run."
  exit 5
}
$FFDIR   = 'C:\ffmpeg\ffmpeg-master-latest-win64-gpl\bin'
$FP      = Join-Path $FFDIR 'ffprobe.exe'
$HST     = 'truenas_admin@10.42.2.10'
$LIB     = '/mnt/main/family/media/music'
$SCRATCH = '/mnt/main/downloads/music-import'
$AUDIT_REMOTE = '/mnt/main/archive/_inventory/rips'
$RUN_ID  = (Get-Date).ToUniversalTime().ToString('yyyyMMddTHHmmssZ')
New-Item -ItemType Directory -Force -Path $AuditDir | Out-Null
$AUDIT     = Join-Path $AuditDir "$RUN_ID.files.tsv"
$AUDIT_SUM = Join-Path $AuditDir "$RUN_ID.albums.tsv"

function Log($m) { Write-Output ((Get-Date).ToString('yyyy-MM-dd HH:mm:ss') + ' ' + $m) }

# Validated before anything else runs: a malformed override refuses outright
# rather than silently matching nothing.
$ALLOW = @{}
foreach ($a in $AllowIncomplete) {
  foreach ($x in ("$a" -split '[,\s]+')) {
    if (-not $x) { continue }
    if ($x -notmatch '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$') {
      Log "REFUSE: -AllowIncomplete takes MusicBrainz release IDs (the album's MBID), not: $x"
      exit 1
    }
    $ALLOW[$x.ToLowerInvariant()] = $false   # flipped to $true when it matches
  }
}
# ---- durable movement ledger -------------------------------------------
# Shared with transcode.ps1 - see ledger.ps1 for the schema and the reason it is
# a shared file rather than a copy in each script.
. (Join-Path $PSScriptRoot 'ledger.ps1')
$LEDGER = '/mnt/main/archive/_inventory/rips/ledger.tsv'
Initialize-Ledger -RemoteHost $HST -RunId $RUN_ID -Path $LEDGER
# Thin wrappers keep the call sites in this script unchanged, and keep the
# music-shaped field names (Artist/Album) mapping onto the shared schema.
# SshRead moved into ledger.ps1 when verify-before-delete.ps1 became the third
# caller - see the note there on the 12288-byte ssh.exe stall.
function SshRead([string]$cmd) { Invoke-SshRead -RemoteHost $HST -Cmd $cmd }
function Ledger([string]$event, [object[]]$records) {
  if (-not $records -or $records.Count -eq 0) { return }
  $mapped = foreach ($r in $records) {
    [pscustomobject]@{
      Scope = $(if ($r.Scope) { $r.Scope } else { 'album' })
      Title = $r.Artist; Item = $r.Album
      Disc  = $r.Disc;   Track = $r.Track
      Sha   = $r.Sha;    Bytes = $r.Bytes
      Src   = $r.Src;    Dest  = $r.Dest;  Note = $r.Note
    }
  }
  Write-Ledger -Event $event -Records @($mapped)
  Log "  ledger: $event x$($records.Count)"
}
function LedgerRun([string]$event, [string]$note) {
  Ledger $event @([pscustomobject]@{ Scope='run'; Note=$note })
}
function CopyAudit([string]$local) {
  # $LASTEXITCODE after `& cmd /c "scp ..." | Out-Null` proved unreliable here -
  # it reported failure on a copy that demonstrably landed. Ask hestia instead:
  # the file being there is the only claim worth making.
  if (-not (Test-Path -LiteralPath $local)) { return }
  $name = Split-Path -Leaf $local
  & cmd /c "scp -B -o BatchMode=yes `"$local`" $($HST):$AUDIT_REMOTE/ >nul 2>nul" | Out-Null
  $ok = SshRead "test -f '$AUDIT_REMOTE/$name' && echo PRESENT"
  if ($ok -contains 'PRESENT') { Log "  audit off-box: $name" }
  else { Log "  WARNING: $name did NOT reach hestia:$AUDIT_REMOTE (import continues)" }
}
function Norm([string]$s) {
  $t = $s.Normalize([Text.NormalizationForm]::FormKD) -replace "[\u2010\u2011]","-" -replace "[\u2018\u2019]","'"
  ($t.ToCharArray() | Where-Object { [Globalization.CharUnicodeInfo]::GetUnicodeCategory($_) -ne 'NonSpacingMark' }) -join '' `
    -replace '[^a-zA-Z0-9]','' | ForEach-Object { $_.ToLower() }
}
# Final name as it should appear in the library (Linux).
function LinuxName([string]$s) {
  ($s -replace '\s*:\s*',' - ' -replace '[/\\]','-').Trim()
}
# Same name made legal on Windows for staging: no trailing dot.
function WinName([string]$s) {
  $t = $s
  foreach ($c in @('*','?','"','<','>','|',':')) { $t = $t.Replace($c,'-') }
  $t.Trim().TrimEnd('.')
}
# First number only: Picard may write track as "3/12" or disc as "1/2".
function Num([string]$v) { if ($v -match '(\d+)') { [int]$Matches[1] } else { 0 } }
# Multi-disc sets: the library convention is a [Disc N] suffix on the ALBUM
# folder (Pink Floyd/The Wall [Disc 1]), not a subfolder. Without this both
# discs stage into one directory and Copy-Item -Force silently overwrites -
# The Who's 2xCD lost 4 of 21 tracks exactly that way, and the completeness
# gate passed it because the gate validates the SOURCE, where all 21 exist.
function DiscAlbum([string]$album, [int]$disc, [int]$discTotal) {
  if ($discTotal -gt 1) { return "$album [Disc $disc]" }
  return $album
}
# scp.exe on Win32-OpenSSH transfers FILENAMES in the console codepage, not
# UTF-8. Every non-ASCII character therefore arrives double-encoded: the curly
# apostrophe in "Lightnin’ Hopkins" landed on hestia as the bytes for
# "LightninΓÇΖ Hopkins" (measured 2026-09-19, three folders mangled in one
# run). chcp is unreliable across the ssh->cmd hop, so the transfer is kept
# PURELY ASCII and the true names are restored on the far side from a UTF-8
# manifest file - bytes in a file are not codepage-converted.
#
# ~uXXXX~ is reversible, ASCII, and legal on both filesystems.
function AsciiSafe([string]$s) {
  $sb = [Text.StringBuilder]::new()
  foreach ($ch in $s.ToCharArray()) {
    if ([int]$ch -lt 128) { [void]$sb.Append($ch) }
    else { [void]$sb.AppendFormat('~u{0:x4}~', [int]$ch) }
  }
  $sb.ToString()
}
# ⚠️ Measure the name AS STAGED, not as it will finally appear. AsciiSafe
# expands one non-ASCII char (2-3 UTF-8 bytes) into 7 ASCII bytes, and a
# surrogate pair into 14 - so a title with a dozen curly apostrophes that
# truncates to a legal 200 bytes here would stage at 260 and hit exactly the
# failure this cap exists to prevent (scp `Bad message`, or Copy-Item failing
# against the NTFS 255-character component limit). Budget in the staged form.
function StagedByteCount([string]$name) { [Text.Encoding]::UTF8.GetByteCount((AsciiSafe $name)) }
function TruncName([string]$fileName) {
  $ext  = [IO.Path]::GetExtension($fileName)
  $stem = [IO.Path]::GetFileNameWithoutExtension($fileName)
  if ((StagedByteCount $fileName) -le $MaxNameBytes) { return $fileName }
  while ($stem.Length -gt 1 -and (StagedByteCount ($stem + $ext)) -gt ($MaxNameBytes - 10)) {
    $stem = $stem.Substring(0, $stem.Length - 1)
  }
  return ($stem.TrimEnd() + $ext)
}

if (-not (Test-Path $FP))      { Log "ABORT: ffprobe not found at $FP"; exit 1 }
if (-not (Test-Path $RipsDir)) { Log "ABORT: rips dir not found: $RipsDir"; exit 1 }

# ---- 1. read tags -------------------------------------------------------
$flacs = Get-ChildItem $RipsDir -File -Recurse -Filter *.flac -ErrorAction SilentlyContinue |
         Where-Object { $_.FullName -notmatch '\\_GV\\' }   # _GV = always ignore
if (-not $flacs) { Log "nothing to import in $RipsDir"; exit 0 }
Log "== reading tags from $($flacs.Count) files =="

$items = @(); $untagged = @()
foreach ($f in $flacs) {
  $lines = & $FP -v quiet -show_entries 'format_tags=album_artist,artist,album,title,track,disc,TOTALDISCS,DISCTOTAL,TOTALTRACKS,TRACKTOTAL,MUSICBRAINZ_ALBUMID,BARCODE' -of default=noprint_wrappers=1 $f.FullName 2>$null
  $t = @{}
  foreach ($l in $lines) {
    $i = $l.IndexOf('=')
    if ($i -gt 0) { $t[$l.Substring(0,$i).Replace('TAG:','').ToLower()] = $l.Substring($i+1) }
  }
  $aa=$t['album_artist']; $ar=$t['artist']; $al=$t['album']
  $artist = if ($aa) { $aa } else { $ar }
  if (-not $artist -or -not $al -or $artist -like '*Unknown Artist*') { $untagged += $f.Name; continue }
  $disc      = Num $t['disc']
  $disctotal = [Math]::Max((Num $t['totaldiscs']), (Num $t['disctotal']))
  $track     = Num $t['track']
  $tracktot  = [Math]::Max((Num $t['totaltracks']), (Num $t['tracktotal']))
  if ($disc -lt 1) { $disc = 1 }
  $items += [pscustomobject]@{
    File=$f; Artist=$artist.Trim(); Album=$al.Trim(); Title=$t['title']
    Disc=$disc; DiscTotal=$disctotal; Track=$track; TrackTotal=$tracktot
    Mbid=$t['musicbrainz_albumid']; Barcode=$t['barcode']
  }
}
if ($untagged) {
  Log "$($untagged.Count) UNTAGGED file(s) skipped - categorise these on Windows, do NOT stage them:"
  $untagged | Select-Object -First 10 | ForEach-Object { Log "    $_" }
}
if (-not $items) { Log 'nothing tagged to import'; exit 0 }

# ---- 1b. audit trail + completeness gate --------------------------------
# WHY THIS EXISTS: on 2026-08-29 a 2xCD rip (The Clash - London Calling) moved
# with only disc 2 present, the source rips on THIS BOX were deleted on the
# strength of a check reporting "untagged/suspect files: 0", and disc 1 was lost
# permanently. That check proved tags EXISTED, not that the album was WHOLE.
# The surviving files carried TOTALDISCS=2 the entire time - the evidence was
# inside the files that moved. This gate is purely local: no network, no
# MusicBrainz lookup, because Picard already wrote what we need.
Log '== audit trail =='
$rows = New-Object System.Collections.Generic.List[string]
$sha  = [Security.Cryptography.SHA256]::Create()
foreach ($it in $items) {
  $fs = [IO.File]::OpenRead($it.File.FullName)
  try { $hash = [BitConverter]::ToString($sha.ComputeHash($fs)).Replace('-','').ToLower() } finally { $fs.Dispose() }
  $dest = (LinuxName $it.Artist) + '/' + (LinuxName (DiscAlbum $it.Album $it.Disc $it.DiscTotal)) + '/' + (TruncName $it.File.Name)
  $rows.Add(($hash, $it.File.Length, $it.Artist, $it.Album, $it.Disc, $it.DiscTotal,
             $it.Track, $it.TrackTotal, $it.Title, $it.Mbid, $it.Barcode,
             $it.File.FullName, $dest) -join "`t")
}
Write-LfLines -Path $AUDIT -Lines $rows
Log "  $($rows.Count) file rows -> $AUDIT"

# Group by MUSICBRAINZ_ALBUMID where present: two discs of one release routinely
# carry DIFFERENT album strings, and grouping on the string splits a complete
# release into two half-albums - a gate that cries wolf is a gate that gets
# ignored.
# Copy the audit off-box NOW, not at the end. Tonight's two aborted runs left
# no off-box trace at all because the only copy step was the last line of a
# fully successful run. The audit is the evidence that a disc was ever ripped;
# it must survive the run that failed.
# NOTE the ordering: $AUDIT_SUM (the completeness verdicts) does not exist yet
# at this point in the run, so copy ONLY the per-file audit here. Copying both
# fails the whole scp on the missing file and leaves nothing off-box - which is
# precisely the hole this is meant to close.
ssh -n -o BatchMode=yes $HST "sudo -n mkdir -p '$AUDIT_REMOTE' && sudo -n chown truenas_admin '$AUDIT_REMOTE'" | Out-Null
CopyAudit $AUDIT

LedgerRun 'RUN_START' "rips=$RipsDir host=$env:COMPUTERNAME files=$($items.Count) dryrun=$DryRun"
Ledger 'READ' @($items | Group-Object Artist,Album | ForEach-Object {
  [pscustomobject]@{ Artist=$_.Group[0].Artist; Album=$_.Group[0].Album
                     Disc=(($_.Group | Select-Object -ExpandProperty Disc -Unique | Sort-Object) -join '+')
                     Track=$_.Count; Note='read from rips dir' }
})

Log '== COMPLETENESS =='
$groups = $items | Group-Object { if ($_.Mbid) { $_.Mbid } else { (Norm $_.Artist) + '|' + (Norm $_.Album) } }
$verdicts = @(); $nOk=0; $nBad=0; $nUnv=0; $nAllowed=0
foreach ($grp in $groups) {
  $label = $grp.Group[0].Artist + ' :: ' + $grp.Group[0].Album
  $maxDt = ($grp.Group | Measure-Object DiscTotal -Maximum).Maximum
  # @() is load-bearing. With ONE disc present Group-Object returns a single
  # GroupInfo, whose .Count is its number of TRACKS, not 1 - so a 9-track
  # "disc 2 of 2" compared 9 < 2 and passed as OK. That is exactly the London
  # Calling shape this gate exists for; seen 2026-12-26 (Rock and Roll Circus).
  $discs = @($grp.Group | Group-Object Disc)
  $verdict = 'OK'; $detail = ''
  if ($maxDt -gt 0 -and $discs.Count -lt $maxDt) {
    $have = $discs.Name | ForEach-Object { [int]$_ }
    $missing = (1..$maxDt | Where-Object { $_ -notin $have }) -join ','
    $verdict = 'INCOMPLETE'
    $detail  = "declared $maxDt discs, have $($discs.Count) (missing disc $missing)"
  }
  if ($verdict -eq 'OK') {
    foreach ($d in $discs) {
      $tt = ($d.Group | Measure-Object TrackTotal -Maximum).Maximum
      if ($tt -gt 0 -and $d.Count -lt $tt) {
        $verdict = 'INCOMPLETE'
        $detail = ($detail, "disc $($d.Name): $($d.Count)/$tt tracks" | Where-Object { $_ }) -join '; '
      }
    }
  }
  if ($verdict -eq 'OK' -and $maxDt -eq 0 -and (($grp.Group | Measure-Object TrackTotal -Maximum).Maximum -eq 0)) {
    $verdict = 'UNVERIFIED'; $detail = 'no TOTALDISCS/TOTALTRACKS tags - cannot prove completeness'
  }
  $mbidKey = "$($grp.Group[0].Mbid)".ToLowerInvariant()
  if ($verdict -eq 'INCOMPLETE' -and $mbidKey -and $ALLOW.ContainsKey($mbidKey)) {
    $verdict = 'ALLOWED'; $ALLOW[$mbidKey] = $true
  }
  switch ($verdict) { 'OK' { $nOk++ } 'INCOMPLETE' { $nBad++ } 'UNVERIFIED' { $nUnv++ } 'ALLOWED' { $nAllowed++ } }
  $verdicts += ($verdict, $label, $detail, $grp.Group[0].Mbid) -join "`t"
  switch ($verdict) {
    'OK'         { Log "  OK          $label" }
    'UNVERIFIED' { Log "  UNVERIFIED  $label  ($detail)" }
    'INCOMPLETE' { Log "  INCOMPLETE  $label  ($detail)  mbid=$($grp.Group[0].Mbid)" }
    'ALLOWED'    { Log "  ALLOWED     $label  ($detail)  - incomplete, let through by -AllowIncomplete" }
  }
}
Write-LfLines -Path $AUDIT_SUM -Lines $verdicts
# Off-box immediately too: the completeness gate can exit two lines below, and
# the verdict is the most useful thing to still have when it does.
CopyAudit $AUDIT_SUM
Log ''
Log "  complete: $nOk   incomplete: $nBad   allowed incomplete: $nAllowed   unverified: $nUnv"
Log "  audit trail: $AUDIT"
Log "               $AUDIT_SUM"
Log ''
# An override that matched nothing is a typo, or an album that is now whole.
# Either way the operator's stated intent and the rips disagree: stop.
$unused = @($ALLOW.Keys | Where-Object { -not $ALLOW[$_] })
if ($unused) {
  LedgerRun 'RUN_ABORT' "-AllowIncomplete matched no incomplete album: $($unused -join ', ')"
  Log "REFUSING TO PROCEED: -AllowIncomplete names $($unused.Count) release(s) that are not an incomplete album in $RipsDir :"
  $unused | ForEach-Object { Log "    $_" }
  Log 'Check the MBID, or drop it if that album is now complete.'
  exit 2
}
if ($nAllowed -gt 0) {
  Ledger 'INCOMPLETE_ALLOWED' @($verdicts | Where-Object { $_ -match '^ALLOWED' } | ForEach-Object {
    [pscustomobject]@{ Note=$_ } })
}
if ($nBad -gt 0) {
  Ledger 'INCOMPLETE' @($verdicts | Where-Object { $_ -match 'INCOMPLETE' } | ForEach-Object {
    [pscustomobject]@{ Note=$_ } })
  LedgerRun 'RUN_ABORT' "completeness gate: $nBad album(s) incomplete"
  Log "REFUSING TO PROCEED: $nBad album(s) are provably incomplete."
  Log 'Re-rip the missing disc(s). If one is deliberate (a single disc sold alone, a'
  Log 'release MusicBrainz only lists as part of a set), name it explicitly:'
  Log '    .\load.ps1 music -AllowIncomplete <mbid>[,<mbid>...]'
  Log "DO NOT delete the source rips in $RipsDir until this reports 0 incomplete."
  exit 2
}

# ---- 2. dedup against the live library ----------------------------------
Log '== querying the live library =='
$existing = SshRead "sudo -n find '$LIB' -mindepth 2 -maxdepth 2 -type d -printf '%P\n'"
if (-not $existing) { Log 'ABORT: could not list the library over ssh'; exit 1 }
$have = @{}
foreach ($l in $existing) {
  if ($l -match '/') { $a,$b = $l -split '/',2; $have[(Norm $a) + '|' + (Norm $b)] = $l }
}
Log "library has $($have.Count) albums"

$albums = $items | Group-Object Artist,Album
$toImport = @()
foreach ($g in $albums) {
  $art = $g.Group[0].Artist; $alb = $g.Group[0].Album
  # Dedup must compare the folder names this run would CREATE, not the bare
  # album title. A multi-disc set lands as "Album [Disc 1]" / "[Disc 2]", so a
  # bare-title lookup never matched and every multi-disc album was reported NEW
  # on every run - re-transferring gigabytes and making the NEW list untrue.
  # (rsync --ignore-existing meant it was wasteful rather than destructive.)
  # Checking per disc also handles the half-imported case: if disc 1 landed and
  # disc 2 did not, this imports disc 2 instead of skipping the whole album.
  $wantDiscs = @{}
  foreach ($it in $g.Group) {
    $wantDiscs[(LinuxName (DiscAlbum $alb $it.Disc $it.DiscTotal))] = $true
  }
  $missing = @($wantDiscs.Keys | Where-Object { -not $have.ContainsKey((Norm $art) + '|' + (Norm $_)) })
  # ⚠️ Legacy layout: albums imported before the [Disc N] convention sit in the
  # library as ONE flat folder. Per-disc keys cannot match those, and importing
  # would create "Album [Disc 1]"/"[Disc 2]" ALONGSIDE the existing "Album" - a
  # visible duplicate in Navidrome that --ignore-existing cannot prevent,
  # because the directory name differs. Skip and say so; merging the layouts is
  # an operator decision, not something an import should do silently.
  if ($missing.Count -gt 0 -and $have.ContainsKey((Norm $art) + '|' + (Norm (LinuxName $alb)))) {
    Log "  SKIP legacy flat layout: $art / $alb is in the library WITHOUT [Disc N] folders - importing would duplicate it. Re-foldering is a manual decision."
    continue
  }
  if ($missing.Count -eq 0) {
    $shown = ($wantDiscs.Keys | Sort-Object) -join ', '
    Log "  SKIP already in library: $art / $shown"
    continue
  }
  if ($missing.Count -lt $wantDiscs.Count) {
    Log "  PARTIAL $art / $alb - already have $($wantDiscs.Count - $missing.Count) of $($wantDiscs.Count) disc(s); importing: $(($missing | Sort-Object) -join ', ')"
    $want = @{}; foreach ($m in $missing) { $want[$m] = $true }
    $keep = @($g.Group | Where-Object { $want.ContainsKey((LinuxName (DiscAlbum $alb $_.Disc $_.DiscTotal))) })
    $toImport += ,([pscustomobject]@{ Name = $g.Name; Count = $keep.Count; Group = $keep })
    continue
  }
  Log "  NEW  $($g.Count.ToString().PadLeft(3))  $art / $alb"
  $toImport += $g
}
Ledger 'SKIP' @($albums | Where-Object { $_ -notin $toImport } | ForEach-Object {
  [pscustomobject]@{ Artist=$_.Group[0].Artist; Album=$_.Group[0].Album; Note='already in library' } })
if (-not $toImport) { LedgerRun 'RUN_END' 'nothing new to import'; Log '== nothing new to import =='; exit 0 }
Log "== $($toImport.Count) new album(s), $(($toImport | ForEach-Object { $_.Count } | Measure-Object -Sum).Sum) tracks =="

# ---- 2b. AccurateRip: does every track match other people's rips? ---------
# Run per DISC, before staging, while the disc is most likely still in hand.
# 2026-11-04: a library-wide scan found 7 discs with 1-4 tracks that matched
# nothing while their other tracks matched at confidence 5-200 - read errors,
# found weeks after the discs went back to SFPL. A BAD_TRACKS disc still
# imports (a flawed track beats a missing one); it is flagged loudly at the end
# and recorded in the ledger, which is what media-library's bad-disc tally is
# generated from. See ar-verify.ps1 for the algorithm and statuses.
$arBad = @()
function ShowArBad {
  if (-not $arBad) { return }
  Log ''
  Log '!! RE-RIP BEFORE RETURNING THESE DISCS - tracks matching no AccurateRip submission:'
  foreach ($b in $arBad) { Log "!!   $b" }
  Log '!! Clean the disc and re-rip those tracks. If it goes back still bad, note its'
  Log '!! library barcode in media-library/unrippable-discs.tsv.'
  Log ''
}
if ($SkipAccurateRip) {
  Log '== AccurateRip check SKIPPED (-SkipAccurateRip) =='
} else {
  . (Join-Path $PSScriptRoot 'ar-verify.ps1')
  $FF = Join-Path $FFDIR 'ffmpeg.exe'
  Log '== AccurateRip check =='
  $arRows = @()
  foreach ($g in $toImport) {
    $art = $g.Group[0].Artist
    foreach ($d in ($g.Group | Group-Object Disc | Sort-Object { [int]$_.Name })) {
      $albD = DiscAlbum $g.Group[0].Album ([int]$d.Name) $d.Group[0].DiscTotal
      $r = Test-AccurateRipDisc -Files @($d.Group | Sort-Object Track | ForEach-Object { $_.File }) -Ffmpeg $FF -Ffprobe $FP
      $detail = switch ($r.Status) {
        'OK'         { "every track matches, confidence >= $($r.MinConf)" }
        'BAD_TRACKS' { "tracks $($r.BadTracks -join ',') match nothing; the rest match at confidence >= $($r.MinConf)" }
        'NO_MATCH'   { 'in the database but nothing matches - usually another pressing, not a bad rip' }
        'NOT_IN_AR'  { 'no database entry for this track layout - cannot be checked' }
        default      { $r.Reason }
      }
      Log ("  {0,-10} {1} / {2}  ({3})" -f $r.Status, $art, $albD, $detail)
      if ($r.Status -eq 'BAD_TRACKS') { $arBad += "$art / ${albD}: tracks $($r.BadTracks -join ', ')" }
      $arRows += [pscustomobject]@{
        Scope='disc'; Artist=$art; Album=$albD; Disc=$d.Name; Track=$r.Tracks
        Dest="$(LinuxName $art)/$(LinuxName $albD)"
        Note=("status=$($r.Status) bad=$($r.BadTracks -join ',') minconf=$($r.MinConf) conf=$($r.Conf -join ',') url=$($r.Url)" +
              $(if ($r.Reason) { " reason=$($r.Reason -replace '\s+',' ')" } else { '' })) }
    }
  }
  Ledger 'AR_CHECK' $arRows
}

if ($DryRun) { LedgerRun 'RUN_END' 'dry run'; ShowArBad; Log 'DRY RUN - stopping here'; exit 0 }

# ---- 3. stage on Windows, recording any name that must be fixed on Linux --
if (Test-Path -LiteralPath $Staging) { Remove-Item -LiteralPath $Staging -Recurse -Force }
New-Item -ItemType Directory -Path $Staging | Out-Null
$renames = @(); $truncated = 0
foreach ($g in $toImport) {
  $art = $g.Group[0].Artist; $alb = $g.Group[0].Album
  $artL = LinuxName $art; $albL = LinuxName $alb
  $artW = WinName $artL;  $albW = WinName $albL
  $artS = AsciiSafe $artW
  if ($artS -ne $artL) { $renames += [pscustomobject]@{ From=$artS; To=$artL; Depth=1 } }
  foreach ($it in $g.Group) {
    $albDL = LinuxName (DiscAlbum $alb $it.Disc $it.DiscTotal)
    $albDW = WinName $albDL
    $albDS = AsciiSafe $albDW
    if ($albDS -ne $albDL) { $renames += [pscustomobject]@{ From="$artS/$albDS"; To="$artS/$albDL"; Depth=2 } }
    $dir = Join-Path $Staging (Join-Path $artS $albDS)
    New-Item -ItemType Directory -Path $dir -Force | Out-Null
    $n = AsciiSafe (TruncName $it.File.Name)
    if ($n -ne (TruncName $it.File.Name)) {
      $renames += [pscustomobject]@{ From="$artS/$albDS/$n"; To="$artS/$albDS/$(TruncName $it.File.Name)"; Depth=3 }
    }
    if ((TruncName $it.File.Name) -ne $it.File.Name) { $truncated++; Log "  truncated (>${MaxNameBytes}B): $($it.File.Name.Substring(0,[Math]::Min(50,$it.File.Name.Length)))..." }
    $target = Join-Path $dir $n
    # -LiteralPath is mandatory: Copy-Item/Test-Path glob by default, and a
    # filename containing [ ] is read as a character-class wildcard that matches
    # nothing - the copy then silently does nothing and raises NO error. Four of
    # The Who's 21 tracks vanished exactly this way, and they were precisely the
    # four with brackets ("[Take 15, March 16, 1971]", "[Original 1971 Vocal]").
    if (Test-Path -LiteralPath $target) { Log "  ABORT: would overwrite $target - two source files map to one destination"; exit 4 }
    Copy-Item -LiteralPath $it.File.FullName -Destination $target
  }
}
$plannedCount = ($toImport | ForEach-Object { $_.Count } | Measure-Object -Sum).Sum
$srcCount = (Get-ChildItem $Staging -Recurse -File -Filter *.flac).Count
if ($srcCount -ne $plannedCount) {
  Log "ABORT: staged $srcCount files but planned $plannedCount - files were lost before transfer"
  exit 4
}
$srcBytes = (Get-ChildItem $Staging -Recurse -File | Measure-Object Length -Sum).Sum
Log "staged $srcCount files, $srcBytes bytes$(if ($truncated) { " ($truncated filename(s) truncated)" })"
Ledger 'STAGED' @($toImport | ForEach-Object {
  [pscustomobject]@{ Artist=$_.Group[0].Artist; Album=$_.Group[0].Album; Track=$_.Count
                     Bytes=(($_.Group | ForEach-Object { $_.File.Length } | Measure-Object -Sum).Sum)
                     Note='staged for transfer' } })

# ---- 4. transfer + verify ------------------------------------------------
ssh -n -o BatchMode=yes $HST "rm -rf '$SCRATCH' && mkdir -p '$SCRATCH'" | Out-Null
Log '== scp -> hestia scratch =='
# scp.exe carries the same Win32-OpenSSH defect as ssh.exe: with stdout on a
# non-console handle it can finish the transfer and never return. Route it
# through cmd with output discarded, exactly as SshRead does.
& cmd /c "scp -B -r -o BatchMode=yes `"$Staging`" $($HST):$SCRATCH/ >nul 2>nul" | Out-Null
if ($LASTEXITCODE -ne 0) { LedgerRun 'RUN_ABORT' 'scp to hestia scratch failed'; Log 'FAIL scp - staging left in place for inspection'; exit 1 }
$leaf = Split-Path $Staging -Leaf
$remCount = [int](ssh -n -o BatchMode=yes $HST "find '$SCRATCH/$leaf' -type f -name '*.flac' | wc -l")
$remBytes = [long](ssh -n -o BatchMode=yes $HST "du -sb '$SCRATCH/$leaf' | cut -f1")
if ($remCount -ne $srcCount) { LedgerRun 'RUN_ABORT' "transfer incomplete: $remCount of $srcCount arrived"; Log "FAIL transfer: $remCount of $srcCount files arrived - NOT importing"; exit 1 }
Log "verified $remCount files on hestia (bytes local=$srcBytes remote=$remBytes)"
LedgerRun 'TRANSFERRED' "$remCount files, $remBytes bytes on hestia scratch"

# ---- 5. restore the true names on hestia --------------------------------
# Covers BOTH cases: names Windows cannot represent (trailing dot) and names
# scp cannot carry (anything non-ASCII, staged as ~uXXXX~ above).
#
# The manifest travels as a FILE, never as ssh arguments. A non-ASCII path on
# an ssh.exe command line is codepage-converted exactly like an scp filename is,
# so doing the mv with the real name inline would reintroduce the mojibake it
# is here to fix. File bytes are not converted.
#
# Renames run DEEPEST FIRST: renaming an artist directory before the album
# inside it invalidates the album's path.
if ($renames) {
  $manifest = @($renames | Sort-Object -Property @{Expression='Depth';Descending=$true} |
                ForEach-Object { "$($_.From)`t$($_.To)" }) -join "`n"
  $mtmp = [IO.Path]::GetTempFileName()
  # UTF8 without BOM: a BOM would become part of the first staged name.
  [IO.File]::WriteAllText($mtmp, $manifest + "`n", [Text.UTF8Encoding]::new($false))

  # The applier is sent as a FILE too, so nothing non-ASCII and nothing
  # quote-sensitive ever appears on a command line.
  $applier = @'
import os, sys
root, man = sys.argv[1], sys.argv[2]
os.chdir(root)
n = 0
missing = 0
with open(man, encoding="utf-8") as fh:
    for line in fh:
        line = line.rstrip("\n")
        if not line:
            continue
        src, dst = line.split("\t", 1)
        if src == dst:
            continue
        if not os.path.lexists(src):
            # Already applied (a duplicate manifest line) is fine; anything else
            # is a rename that did NOT happen and must not pass as success.
            if os.path.lexists(dst):
                continue
            print("MISSING %s" % src)
            missing += 1
            continue
        os.makedirs(os.path.dirname(dst) or ".", exist_ok=True)
        os.rename(src, dst)
        n += 1
        print("restored: %s -> %s" % (src, dst))
print("RESTORED %d" % n)
if missing:
    print("MISSING_TOTAL %d" % missing)
    sys.exit(1)
'@
  $atmp = [IO.Path]::GetTempFileName()
  [IO.File]::WriteAllText($atmp, $applier, [Text.UTF8Encoding]::new($false))

  & cmd /c "scp -B -o BatchMode=yes `"$mtmp`" $($HST):$SCRATCH/rename-manifest.tsv >nul 2>nul" | Out-Null
  if ($LASTEXITCODE -ne 0) { Log 'FAIL scp of rename manifest - scratch left in place'; exit 1 }
  & cmd /c "scp -B -o BatchMode=yes `"$atmp`" $($HST):$SCRATCH/apply-renames.py >nul 2>nul" | Out-Null
  if ($LASTEXITCODE -ne 0) { Log 'FAIL scp of rename applier - scratch left in place'; exit 1 }
  Remove-Item $mtmp,$atmp -Force -ErrorAction SilentlyContinue

  # PYTHONIOENCODING is ASCII on the command line and removes the applier's
  # dependence on the remote locale: without it, print() of a non-ASCII name can
  # raise AFTER os.rename has run, and SshRead discards stderr - so the run would
  # report "did not apply" over a scratch dir that was in fact half-renamed.
  $restored = SshRead "PYTHONIOENCODING=utf-8 python3 '$SCRATCH/apply-renames.py' '$SCRATCH/$leaf' '$SCRATCH/rename-manifest.tsv'"
  $restored | ForEach-Object { Log "  $_" }
  if ($restored | Where-Object { $_ -match '^MISSING_TOTAL ' }) {
    Ledger 'RESTORE_FAIL' @($restored | Where-Object { $_ -match '^MISSING ' } | ForEach-Object {
      [pscustomobject]@{ Scope='name'; Note=$_ } })
    LedgerRun 'RUN_ABORT' 'a rename in the manifest could not be applied'
    Log 'FAIL a rename in the manifest could not be applied - scratch left in place, library untouched'
    $restored | Where-Object { $_ -match '^MISSING ' } | Select-Object -First 5 | ForEach-Object { Log "    $_" }
    exit 1
  }
  Ledger 'RESTORED' @($renames | ForEach-Object {
    [pscustomobject]@{ Scope='name'; Src=$_.From; Dest=$_.To; Note='placeholder/illegal name restored' } })
  if (-not ($restored | Where-Object { $_ -match '^RESTORED \d+$' })) {
    LedgerRun 'RUN_ABORT' 'rename manifest did not apply'
    Log 'FAIL rename manifest did not apply - scratch left in place, library untouched'
    exit 1
  }
  # Nothing may reach the library still wearing a placeholder.
  $left = ssh -n -o BatchMode=yes $HST "find '$SCRATCH/$leaf' -name '*~u????~*' | head -3"
  if ($left) {
    LedgerRun 'RUN_ABORT' 'placeholder names survived the restore'
    Log 'FAIL placeholder names survived the restore - NOT importing:'
    $left | ForEach-Object { Log "    $_" }
    exit 1
  }
}

# ---- 6. Unicode-duplicate guard, then import -----------------------------
Log '== rsync dry-run (checking for duplicate artist folders) =='
$dry = SshRead "sudo -n rsync -a -8 --ignore-existing --chown=george:users --chmod=D755,F644 --itemize-changes --dry-run '$SCRATCH/$leaf/' '$LIB/'"
$created = @($dry | Where-Object { $_ -match '^cd\+{9}\s+[^/]+/$' })
foreach ($c in $created) {
  $name = ($c -split '\s+',2)[1].TrimEnd('/')
  $k = Norm $name
  if ($have.Keys | Where-Object { $_.StartsWith($k + '|') }) {
    Log "ABORT: '$name' would be CREATED but a matching artist already exists - Unicode normalisation mismatch, would make a duplicate folder"
    exit 1
  }
}
Log "  $(@($dry | Where-Object { $_ -match '^>f' }).Count) files to write, $($created.Count) new artist folder(s), no duplicates"

Log '== rsync into the library =='
$out = SshRead "sudo -n rsync -a -8 --ignore-existing --chown=george:users --chmod=D755,F644 --stats '$SCRATCH/$leaf/' '$LIB/'"
if (-not $out) { LedgerRun 'RUN_ABORT' 'rsync into library failed'; Log 'FAIL rsync - scratch left in place'; exit 1 }
$out | Where-Object { $_ -match 'Number of regular files transferred|Total transferred file size' } | ForEach-Object { Log "  $_" }

$bad = ssh -n -o BatchMode=yes $HST "sudo -n find '$LIB' \( ! -user george -o ! -group users \) | head -3"
if ($bad) { Log "WARNING: files with unexpected ownership:"; $bad | ForEach-Object { Log "    $_" } }

# ---- 7. verify the BYTES that landed, not just the count -----------------
# rsync checksums in flight, but --ignore-existing SKIPS files already present
# and nothing ever re-checks those. A truncated earlier import would persist
# forever. Hash the destination against the audit trail and prove it.
Log '== verifying destination checksums =='
# Only verify what this run actually transferred. The audit is written before
# dedup, so it also covers albums skipped as already-in-library - and a
# pre-existing copy is legitimately allowed to differ (different rip, different
# tags). Checking those would fail the run on a file it never touched.
$importedSrc = @{}
foreach ($g in $toImport) { foreach ($it in $g.Group) { $importedSrc[$it.File.FullName] = $true } }
$man = New-Object System.Collections.Generic.List[string]
foreach ($r in [IO.File]::ReadAllLines($AUDIT)) {
  $c = $r -split "`t"
  if ($c.Count -ge 13 -and $importedSrc.ContainsKey($c[11])) { $man.Add($c[0] + '  ./' + $c[12]) }
}
if ($man.Count -eq 0) { Log '  nothing transferred this run - skipping checksum verification' }
else {
$manLocal = Join-Path $env:TEMP "$RUN_ID.sha256"
Write-LfLines -Path $manLocal -Lines $man
& cmd /c "scp -B -o BatchMode=yes `"$manLocal`" $($HST):$SCRATCH.sha256 >nul 2>nul" | Out-Null
$chk = SshRead "cd '$LIB' && sudo -n sha256sum -c --quiet '$SCRATCH.sha256' 2>&1"
$failed = @($chk | Where-Object { $_ -match ': (FAILED|No such file)' })
if ($failed.Count -gt 0) {
  Log "VERIFY FAILED: $($failed.Count) file(s) do not match the audit trail:"
  $failed | Select-Object -First 10 | ForEach-Object { Log "    $_" }
  Ledger 'VERIFY_FAIL' @($failed | ForEach-Object { [pscustomobject]@{ Scope='file'; Note=$_ } })
  LedgerRun 'RUN_ABORT' "checksum verification failed for $($failed.Count) file(s)"
  Log 'The library may contain a truncated or stale copy. Scratch left in place.'
  Log "DO NOT delete the source rips in $RipsDir."
  ssh -n -o BatchMode=yes $HST "rm -f '$SCRATCH.sha256'" | Out-Null
  exit 3
}
Log "  all $($man.Count) file(s) match their source hash on hestia"
# LANDED is written only here, AFTER the bytes are proven in place. A row in
# the ledger therefore means "this file is in the library and its hash matched"
# - not merely "we tried". That is the claim worth keeping.
$landed = New-Object System.Collections.Generic.List[object]
foreach ($r in [IO.File]::ReadAllLines($AUDIT)) {
  $c = $r -split "`t"
  if ($c.Count -ge 13 -and $importedSrc.ContainsKey($c[11])) {
    $landed.Add([pscustomobject]@{ Scope='file'; Artist=$c[2]; Album=$c[3]; Disc=$c[4]; Track=$c[6]
                                   Sha=$c[0]; Bytes=$c[1]; Src=$c[11]; Dest=$c[12]; Note='verified in library' })
  }
}
Ledger 'LANDED' $landed.ToArray()
}

# ---- 8. archive EAC logs ------------------------------------------------
# EAC writes a status log per rip (AutoSaveStatus, rip-tools/eac/EAC.reg). It is
# EAC's own record of read errors and AccurateRip results, so it goes off-box
# with the rip. Named by content hash: C:\Rips is never cleared by this script,
# so the same log is seen on every run and must land once, and the hash also
# sidesteps scp's trouble with spaces and non-ASCII in names. The original name
# is kept in the ledger.
$logs = @(Get-ChildItem $RipsDir -File -Recurse -Filter *.log -ErrorAction SilentlyContinue)
if ($logs) {
  $logRemote = "$AUDIT_REMOTE/eac-logs"
  ssh -n -o BatchMode=yes $HST "sudo -n mkdir -p '$logRemote' && sudo -n chown truenas_admin '$logRemote'" | Out-Null
  $logRows = @()
  foreach ($l in $logs) {
    $sha = (Get-FileHash -Algorithm SHA256 -LiteralPath $l.FullName).Hash.ToLower()
    $name = "$($sha.Substring(0,16)).log"
    if ((SshRead "test -f '$logRemote/$name' && echo PRESENT") -contains 'PRESENT') { continue }
    $tmp = Join-Path $env:TEMP $name
    Copy-Item -LiteralPath $l.FullName -Destination $tmp -Force
    & cmd /c "scp -B -o BatchMode=yes `"$tmp`" $($HST):$logRemote/ >nul 2>nul" | Out-Null
    Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
    if ((SshRead "test -f '$logRemote/$name' && echo PRESENT") -contains 'PRESENT') {
      $logRows += [pscustomobject]@{ Scope='file'; Sha=$sha; Bytes=$l.Length; Src=$l.FullName; Dest="$logRemote/$name"; Note='EAC log archived' }
    } else { Log "  WARNING: EAC log $($l.Name) did NOT reach hestia (import continues)" }
  }
  if ($logRows) { Ledger 'LOG_ARCHIVED' $logRows; Log "  EAC logs archived: $($logRows.Count) new" }
}

# Audit must outlive the source rips: keep a copy off this box.
ssh -n -o BatchMode=yes $HST "sudo -n mkdir -p '$AUDIT_REMOTE' && sudo -n chown truenas_admin '$AUDIT_REMOTE'" | Out-Null
CopyAudit $AUDIT
CopyAudit $AUDIT_SUM
LedgerRun 'RUN_END' "imported $($toImport.Count) album(s)"
ssh -n -o BatchMode=yes $HST "rm -f '$SCRATCH.sha256'" | Out-Null

ssh -n -o BatchMode=yes $HST "rm -rf '$SCRATCH'" | Out-Null
Remove-Item $Staging -Recurse -Force
Log '== staging cleaned up (source rips in ' + $RipsDir + ' left untouched) =='

Log ''
Log '== IMPORT COMPLETE. The library on hestia is the source of truth and is now =='
Log '== updated. Nothing further is required.                                    =='
Log ''
Log 'Navidrome mounts the library READ-ONLY over NFS and rescans on'
Log 'ND_SCANSCHEDULE=1h, so it will pick these up on its own. To see them'
Log 'immediately, from a machine with a kubeconfig (not this one):'
Log '  kubectl -n navidrome-prod rollout restart deployment/navidrome'
Log ''
Log 'Unrelated housekeeping, when convenient: refresh'
Log '~/src/music-library/owned_albums.txt on the Mac so the SFPL borrow queue'
Log 'stops re-borrowing what you now own. UNION it, never overwrite - folder'
Log 'names are sanitised while the list carries real punctuation, so'
Log 'regenerating from the filesystem silently drops entries.'
Log ''
Log 'Imported albums:'
foreach ($g in $toImport) {
  $a = LinuxName $g.Group[0].Artist
  foreach ($d in ($g.Group | ForEach-Object { LinuxName (DiscAlbum $g.Group[0].Album $_.Disc $_.DiscTotal) } | Sort-Object -Unique)) {
    Log "  $a/$d"
  }
}
ShowArBad
