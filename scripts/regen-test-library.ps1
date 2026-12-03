<#
.SYNOPSIS
  Multithreaded generator that regenerates the Squisharr test media library in .\sample-media
  (overwriting all existing files). Generates 30-minute heuristic videos covering GPU, CPU, and I/O tasks,
  with diverse video codecs, audio codecs, audio languages, and subtitle formats/languages.
#>
param(
  [string]$OutDir = (Join-Path $PSScriptRoot "..\sample-media"),
  [int]$DurationSec = 1800,
  [int]$TotalCount = 240,
  [int]$MaxParallel = 6,
  [string]$ContainerName = "squisharr",
  [switch]$TriggerScan
)

$ErrorActionPreference = "Stop"
$dockerExe = "C:\Program Files\Docker\Docker\resources\bin\docker.exe"
if (-not (Test-Path $dockerExe)) { $dockerExe = "docker" }

$resolvedOut = [System.IO.Path]::GetFullPath($OutDir)
Write-Host "Cleaning existing test library at $resolvedOut ..." -ForegroundColor Cyan
if (Test-Path $resolvedOut) {
  Get-ChildItem -Path $resolvedOut -Force | Remove-Item -Recurse -Force
} else {
  New-Item -ItemType Directory -Path $resolvedOut -Force | Out-Null
}

foreach ($sub in @("Movies", "TV", "Anime")) {
  New-Item -ItemType Directory -Path (Join-Path $resolvedOut $sub) -Force | Out-Null
}

# Reusable SRT and ASS subtitle templates in /media
$srtHost = Join-Path $resolvedOut "_sub_template.srt"
Set-Content -Path $srtHost -Encoding UTF8 -Value @"
1
00:00:01,000 --> 00:00:05,000
Squisharr Test Subtitle Line 1

2
00:15:00,000 --> 00:15:05,000
Squisharr Test Subtitle Line 2
"@

$assHost = Join-Path $resolvedOut "_sub_template.ass"
Set-Content -Path $assHost -Encoding UTF8 -Value @"
[Script Info]
ScriptType: v4.00+
PlayResX: 1920
PlayResY: 1080

[V4+ Styles]
Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding
Style: Default,Arial,36,&H00FFFFFF,&H000000FF,&H00000000,&H64000000,0,0,0,0,100,100,0,0,1,2,0,2,10,10,10,1

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:01.00,0:00:05.00,Default,,0,0,0,,Squisharr ASS Subtitle
"@

# Base templates covering GPU, CPU, and I/O tasks with diverse audio codecs, audio languages, and subtitles.
# rate=2 keeps 30m (1800s) generation fast while preserving full 1800s duration and real streams.
$templates = @(
  # --- GPU tasks (video codec / resolution / HDR) ---
  @{ Name = "gpu-01-1080p-h264-aac-eng-srt.mkv"; Args = @("-f","lavfi","-i","testsrc2=size=1920x1080:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=440:sample_rate=48000:duration=$DurationSec","-i","/media/_sub_template.srt","-map","0:v:0","-map","1:a:0","-map","2:s:0","-c:v","h264_nvenc","-preset","p1","-b:v","1500k","-c:a","aac","-b:a","128k","-c:s","srt","-metadata:s:a:0","language=eng","-metadata:s:s:0","language=eng","/media/gpu-01-1080p-h264-aac-eng-srt.mkv") },
  @{ Name = "gpu-02-720p-mpeg4-mp3-spa.avi"; Args = @("-f","lavfi","-i","testsrc2=size=1280x720:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=520:sample_rate=44100:duration=$DurationSec","-c:v","mpeg4","-q:v","8","-c:a","libmp3lame","-b:a","128k","-metadata:s:a:0","language=spa","/media/gpu-02-720p-mpeg4-mp3-spa.avi") },
  @{ Name = "gpu-03-2160p-hevc-hdr-eac3-eng-jpn.mkv"; Args = @("-f","lavfi","-i","testsrc2=size=3840x2160:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=330:sample_rate=48000:duration=$DurationSec","-f","lavfi","-i","sine=frequency=440:sample_rate=48000:duration=$DurationSec","-i","/media/_sub_template.srt","-map","0:v:0","-map","1:a:0","-map","2:a:0","-map","3:s:0","-c:v","hevc_nvenc","-preset","p1","-b:v","2000k","-color_primaries","bt2020","-color_trc","smpte2084","-colorspace","bt2020nc","-c:a","eac3","-b:a","192k","-c:s","srt","-metadata:s:a:0","language=eng","-metadata:s:a:1","language=jpn","-metadata:s:s:0","language=eng","/media/gpu-03-2160p-hevc-hdr-eac3-eng-jpn.mkv") },
  @{ Name = "gpu-04-1080p-vp9-opus-deu.webm"; Args = @("-f","lavfi","-i","testsrc2=size=1920x1080:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=660:sample_rate=48000:duration=$DurationSec","-c:v","libvpx-vp9","-deadline","realtime","-cpu-used","8","-b:v","800k","-c:a","libopus","-b:a","96k","-metadata:s:a:0","language=deu","/media/gpu-04-1080p-vp9-opus-deu.webm") },
  @{ Name = "gpu-05-1080p-h264-flac-jpn-ass.mkv"; Args = @("-f","lavfi","-i","testsrc2=size=1920x1080:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=490:sample_rate=48000:duration=$DurationSec","-i","/media/_sub_template.ass","-map","0:v:0","-map","1:a:0","-map","2:s:0","-c:v","h264_nvenc","-preset","p1","-b:v","1400k","-c:a","flac","-c:s","ass","-metadata:s:a:0","language=jpn","-metadata:s:s:0","language=eng","/media/gpu-05-1080p-h264-flac-jpn-ass.mkv") },

  # --- CPU tasks (HEVC SDR compliant video, audio codec/channels require CPU transcode) ---
  @{ Name = "cpu-01-1080p-hevc-ac3-6ch-eng-srt.mkv"; Args = @("-f","lavfi","-i","testsrc2=size=1920x1080:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=440:sample_rate=48000:duration=$DurationSec","-i","/media/_sub_template.srt","-map","0:v:0","-map","1:a:0","-map","2:s:0","-c:v","hevc_nvenc","-preset","p1","-b:v","1200k","-c:a","ac3","-ac","6","-b:a","384k","-c:s","srt","-metadata:s:a:0","language=eng","-metadata:s:s:0","language=eng","/media/cpu-01-1080p-hevc-ac3-6ch-eng-srt.mkv") },
  @{ Name = "cpu-02-1080p-hevc-flac-jpn-ass.mkv"; Args = @("-f","lavfi","-i","testsrc2=size=1920x1080:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=480:sample_rate=48000:duration=$DurationSec","-i","/media/_sub_template.ass","-map","0:v:0","-map","1:a:0","-map","2:s:0","-c:v","hevc_nvenc","-preset","p1","-b:v","1200k","-c:a","flac","-c:s","ass","-metadata:s:a:0","language=jpn","-metadata:s:s:0","language=eng","/media/cpu-02-1080p-hevc-flac-jpn-ass.mkv") },
  @{ Name = "cpu-03-720p-hevc-opus-eng-fra.mkv"; Args = @("-f","lavfi","-i","testsrc2=size=1280x720:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=500:sample_rate=48000:duration=$DurationSec","-f","lavfi","-i","sine=frequency=600:sample_rate=48000:duration=$DurationSec","-map","0:v:0","-map","1:a:0","-map","2:a:0","-c:v","hevc_nvenc","-preset","p1","-b:v","900k","-c:a","libopus","-b:a","128k","-metadata:s:a:0","language=eng","-metadata:s:a:1","language=fra","/media/cpu-03-720p-hevc-opus-eng-fra.mkv") },
  @{ Name = "cpu-04-720p-hevc-mp3-eng.mkv"; Args = @("-f","lavfi","-i","testsrc2=size=1280x720:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=540:sample_rate=44100:duration=$DurationSec","-c:v","hevc_nvenc","-preset","p1","-b:v","900k","-c:a","libmp3lame","-b:a","128k","-metadata:s:a:0","language=eng","/media/cpu-04-720p-hevc-mp3-eng.mkv") },
  @{ Name = "cpu-05-1080p-hevc-eac3-jpn-srt.mkv"; Args = @("-f","lavfi","-i","testsrc2=size=1920x1080:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=390:sample_rate=48000:duration=$DurationSec","-i","/media/_sub_template.srt","-map","0:v:0","-map","1:a:0","-map","2:s:0","-c:v","hevc_nvenc","-preset","p1","-b:v","1200k","-c:a","eac3","-b:a","256k","-c:s","srt","-metadata:s:a:0","language=jpn","-metadata:s:s:0","language=jpn","/media/cpu-05-1080p-hevc-eac3-jpn-srt.mkv") },

  # --- I/O tasks (HEVC SDR + AAC compliant; container remux or audio/subtitle language filtering only) ---
  @{ Name = "io-01-1080p-hevc-aac-movtext-remux.mp4"; Args = @("-f","lavfi","-i","testsrc2=size=1920x1080:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=440:sample_rate=48000:duration=$DurationSec","-i","/media/_sub_template.srt","-map","0:v:0","-map","1:a:0","-map","2:s:0","-c:v","hevc_nvenc","-preset","p1","-b:v","1200k","-tag:v","hvc1","-c:a","aac","-b:a","128k","-c:s","mov_text","-metadata:s:a:0","language=eng","-metadata:s:s:0","language=eng","-movflags","+faststart","/media/io-01-1080p-hevc-aac-movtext-remux.mp4") },
  @{ Name = "io-02-720p-hevc-aac-remux.mov"; Args = @("-f","lavfi","-i","testsrc2=size=1280x720:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=460:sample_rate=48000:duration=$DurationSec","-c:v","hevc_nvenc","-preset","p1","-b:v","900k","-tag:v","hvc1","-c:a","aac","-b:a","128k","-metadata:s:a:0","language=eng","/media/io-02-720p-hevc-aac-remux.mov") },
  @{ Name = "io-03-1080p-hevc-aac-multilang-audio.mkv"; Args = @("-f","lavfi","-i","testsrc2=size=1920x1080:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=440:sample_rate=48000:duration=$DurationSec","-f","lavfi","-i","sine=frequency=550:sample_rate=48000:duration=$DurationSec","-f","lavfi","-i","sine=frequency=660:sample_rate=48000:duration=$DurationSec","-map","0:v:0","-map","1:a:0","-map","2:a:0","-map","3:a:0","-c:v","hevc_nvenc","-preset","p1","-b:v","1200k","-c:a","aac","-b:a","128k","-metadata:s:a:0","language=eng","-metadata:s:a:1","language=spa","-metadata:s:a:2","language=fra","/media/io-03-1080p-hevc-aac-multilang-audio.mkv") },
  @{ Name = "io-04-1080p-hevc-aac-multilang-subs.mkv"; Args = @("-f","lavfi","-i","testsrc2=size=1920x1080:rate=2:duration=$DurationSec","-f","lavfi","-i","sine=frequency=440:sample_rate=48000:duration=$DurationSec","-i","/media/_sub_template.srt","-i","/media/_sub_template.srt","-i","/media/_sub_template.srt","-map","0:v:0","-map","1:a:0","-map","2:s:0","-map","3:s:0","-map","4:s:0","-c:v","hevc_nvenc","-preset","p1","-b:v","1200k","-c:a","aac","-b:a","128k","-c:s","srt","-metadata:s:a:0","language=eng","-metadata:s:s:0","language=eng","-metadata:s:s:1","language=spa","-metadata:s:s:2","language=fra","/media/io-04-1080p-hevc-aac-multilang-subs.mkv") }
)

Write-Host "Generating $($templates.Count) base templates in parallel (MaxParallel=$MaxParallel, Duration=${DurationSec}s)..." -ForegroundColor Yellow
$jobs = @()
foreach ($tpl in $templates) {
  while (($jobs | Where-Object { $_.State -eq 'Running' }).Count -ge $MaxParallel) {
    Start-Sleep -Milliseconds 300
  }
  $jobs += Start-Job -Name $tpl.Name -ScriptBlock {
    param($dockerPath, $container, $ffArgs)
    & $dockerPath exec $container ffmpeg -y -hide_banner -loglevel error @ffArgs
    if ($LASTEXITCODE -ne 0) { throw "ffmpeg exited with code $LASTEXITCODE" }
  } -ArgumentList $dockerExe, $ContainerName, $tpl.Args
}

$failed = @()
foreach ($j in $jobs) {
  Wait-Job $j | Out-Null
  if ($j.State -ne 'Completed') {
    $err = Receive-Job $j 2>&1
    $failed += "$($j.Name): $err"
  } else {
    Receive-Job $j | Out-Null
    Write-Host "  [OK] $($j.Name)" -ForegroundColor Green
  }
  Remove-Job $j -Force
}

Remove-Item -Path $srtHost, $assHost -Force -ErrorAction SilentlyContinue

if ($failed.Count -gt 0) {
  throw "One or more templates failed:`n$($failed -join "`n")"
}

$baseFiles = $templates | ForEach-Object { Join-Path $resolvedOut $_.Name }
$subdirs = @("Movies", "TV", "Anime")
$created = $baseFiles.Count
$idx = 1
while ($created -lt $TotalCount) {
  foreach ($src in $baseFiles) {
    if ($created -ge $TotalCount) { break }
    $sub = $subdirs[$idx % $subdirs.Count]
    $baseName = [System.IO.Path]::GetFileNameWithoutExtension($src)
    $ext = [System.IO.Path]::GetExtension($src)
    $dest = Join-Path (Join-Path $resolvedOut $sub) ("{0:D3}-{1}{2}" -f $idx, $baseName, $ext)
    Copy-Item -Path $src -Destination $dest -Force
    $created++
    $idx++
  }
}

Write-Host "Done! Regenerated $created test media files in $resolvedOut (GPU + CPU + IO tasks)." -ForegroundColor Green

if ($TriggerScan) {
  try {
    $libs = Invoke-RestMethod -Uri "http://localhost:8484/api/libraries"
    foreach ($lib in $libs) {
      Write-Host "Triggering scan for library '$($lib.name)' (id=$($lib.id))..." -ForegroundColor Cyan
      Invoke-RestMethod -Method Post -Uri "http://localhost:8484/api/libraries/$($lib.id)/scan" | Out-Null
    }
  } catch {
    Write-Warning "Could not trigger library scan: $_"
  }
}
