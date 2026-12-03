# **Design Document: Squisharr — Declarative Media Transcoder (Tdarr Replacement)**

## **1\. Overview & Product Philosophy**

Existing self-hosted media transcoders (Tdarr, Unmanic, FileFlows) use **imperative pipelines**: users manually assemble ordered chains of plugins and debug path mappings across nodes.  
This system flips the model to a **declarative desired-state engine**:

> 1. Users define **what a finished file looks like** via a guided setup wizard.  
> 2. The engine inspects each file, computes the **diff** against the desired state, and compiles the **minimum number of FFmpeg commands** required to close the gap.  
> 3. A **lookahead scheduler** and **automated hardware/network profiler** saturate available GPU, CPU, and disk resources without manual tuning.  
> 4. Remote nodes work out of the box via **zero-config gRPC file streaming**, with optional shared-mount passthrough for high-speed local networks.

## **2\. Recommended Tech Stack**

| Layer | Technology | Rationale |
| :---- | :---- | :---- |
| **Server & Node Binary** | **Go (Golang)** | Compiles to a single static binary; tiny Docker image (scratch or alpine \+ ffmpeg); first-class concurrency for worker pools, fsnotify, and gRPC streaming. |
| **Frontend UI** | **React \+ TypeScript \+ Tailwind \+ Recharts** | Embedded directly into the Go server binary via //go:embed—no separate frontend container or reverse-proxy config needed. |
| **Database** | **SQLite (WAL mode)** | Zero-setup embedded database; handles hundreds of thousands of media files with fast concurrent reads and single-file backups. |
| **Node Communication** | **gRPC (Protobuf \+ HTTP/2)** | Bidirectional streaming for chunked file transfers, real-time progress heartbeats, and automatic backpressure. |
| **Media Inspection & Execution** | **FFprobe & FFmpeg** | Bundled in the container image (e.g., Jellyfin-FFmpeg or BtbN builds with full NVENC/CUVID support). |
| **Deployment** | **Docker Container (`docker-compose.yml`)** | Single Linux container for the server + embedded UI + local worker (with NVIDIA Container Toolkit GPU passthrough), optionally paired with remote node containers via `docker-compose.yml`. |

## **3\. User Experience & Setup Wizard**

### **3.1 Step 1: "What Does Success Look Like?" (Target Profile)**

Users configure **multiple Libraries**, each with one or more root paths, an enable/pause toggle, and its own declarative **Target Profile**. Every attribute supports **"I don't care"** (ignore), **"Any of"** (at least one match), or **"All of"** (exact set).

| Attribute | Controls & Logic |
| :---- | :---- |
| **Container** | Single select (mkv, mp4, webm) or I don't care. |
| **Video Codec** | Any of (hevc, av1, h264) \+ **Quality Preset** (Smaller, Balanced, High Quality mapped to CQ/CRF) \+ **HDR / Dolby Vision** (Preserve HDR10, Tonemap to SDR, plus configurable DV Profile 5 compatibility conversion—defaulting to tonemap for broad client playback) \+ **Advanced toggle** (manual CQ/CRF, encoder preset, 10-bit toggle, bitrate ceiling). |
| **Resolution** | Operator (\<=, \>=, \=, I don't care) \+ Height (2160p, 1080p, 720p, custom). Always preserves aspect ratio (scale=-2:\<height\>). |
| **Audio Streams** | Language filter (Keep only: \[eng, jpn\], I don't care; **safety fallback:** if zero tracks match, keep original audio and log a warning), Codec (aac, eac3, opus, copy), Channel layout cap (e.g., downmix \>5.1 to 5.1 or 2.0). |
| **Subtitles** | Language filter (Keep only: \[...\], Strip all, I don't care), Format conversion (e.g., mov\_text for MP4, or keep srt/ass/pgs). |
| **Safety Guardrail** | Optional checkbox: **"Output must be smaller than original"** (configurable threshold, e.g., reject if new file is \>= 98% of original size). |
| **Worker Overflow** | Optional toggles: **Allow CPU workers to pick up GPU tasks** and **Allow GPU workers to pick up CPU tasks** (only fills in when a worker type has no native tasks queued). |

### **3.2 Step 2: "How Should It Run?" (Execution Mode)**

> * **Make It Scream\! (Default):** Enables the lookahead scheduler. Scans the entire queue, classifies jobs into **GPU**, **CPU**, and **I/O** buckets, and dynamically dispatches concurrent workers across all three buckets up to the limits discovered by the Bottleneck Profiler.  
> * **Easy Does It:** Runs 1 worker per type (1 GPU, 1 CPU, 1 I/O) in FIFO order to keep power draw, thermals, and disk noise low.  
> * **Custom:** Manual sliders for worker counts per type (GPU, CPU, I/O) and queue sort order (Smallest first, Largest first, Oldest first, Newest first).

### **3.3 Smart Diverse Sampling (Test Mode)**

Before running a profile against a live library, users can click **"Test Profile"**:

> * **Inputs:** A **custom output directory** (never touches or overwrites originals).  
> * **Maximum-Diversity Sampling Algorithm:** Instead of pure random selection or a fixed sample count, the engine computes a **feature signature** for every file in the library: \\text{Signature} \= (\\text{Container}, \\text{VideoCodec}, \\text{HeightBucket}, \\text{HDR/SDR}, \\text{AudioCodec}, \\text{SubType}) It groups files by unique signature and automatically selects **one file for each unique signature** (ordered by farthest-point diversity) so every media variant in the library is covered.  
> * **Re-roll:** Clicking "Re-roll" picks new random files from the same diverse clusters so users can test multiple batches without repeats.  
> * **Review:** Displays a side-by-side comparison table (Original vs. Output size, duration, generated FFmpeg command, and stream diff) with a link to inspect the files in the custom output folder.

## **4\. Core Engine Architecture**

`+-------------------------------------------------------------------+`  
`|                          CENTRAL SERVER                           |`  
`|                                                                   |`  
`|  [Folder Watcher] --> [FFprobe Scanner] --> [SQLite Queue DB]     |`  
`|                                                    |              |`  
`|  [Target Profile] ---> [Diff & Task Compiler] <----+              |`  
`|                                |                                  |`  
`|                    [Lookahead Scheduler] <--- [Bottleneck Profiler]|`  
`|                      /       |        \                           |`  
`|              Local Workers   |     gRPC Server (Chunked Streams)  |`  
`|             (GPU/CPU/IO)     |              |                     |`  
`+------------------------------|--------------|---------------------+`  
                               `|              |`  
                               `|       +------v---------------------+`  
                               `|       |        REMOTE NODE         |`  
                               `|       |  [gRPC Client / Mounts]    |`  
                               `|       |  [Local Temp Cache]        |`  
                               `|       |  [NVENC / CPU Workers]     |`  
                               `+------>+----------------------------+`

### **4.1 Per-File Execution Flow**

> 1. **Inspect:** Run ffprobe \-v quiet \-print\_format json \-show\_format \-show\_streams and cache the JSON metadata in SQLite.  
> 2. **Evaluate:** Compare cached metadata against the active **Target Profile**.  
   * If all criteria pass \\rightarrow mark status DONE (Already Compliant).  
> 3. **Diff (Task Assembly):** Generate a structured list of atomic tasks:  
   * VideoTranscode(target=hevc, cq=24, scale\_height=1080)  
   * AudioFilter(keep\_langs=\[eng\], transcode\_to=aac)  
   * SubtitleFilter(keep\_langs=\[eng\], strip\_incompatible=true)  
   * ContainerRemux(target=mp4, faststart=true)  
> 4. **Compile (FFmpeg Task Compiler):**  
   * Consults the **Compatibility Matrix** to merge all tasks into the **minimum number of FFmpeg passes** (single-pass in \~95% of cases).  
   * Determines hardware acceleration viability:  
     * **Full GPU Pipeline:** \-hwaccel cuda \-hwaccel\_output\_format cuda \+ scale\_cuda=-2:1080 \+ hevc\_nvenc.  
     * **Hybrid Pipeline (Auto-Fallback):** If a filter isn't supported on GPU (e.g., 10-bit H.264 decode, complex subtitle burn-in, or software tonemapping), the compiler automatically drops hwaccel\_output\_format cuda, decodes/filters on CPU, and uploads frames to NVENC (-c:v hevc\_nvenc).  
     * **Container Validation:** Automatically applies container-specific rules (e.g., adds \-tag:v hvc1 and \-movflags \+faststart for HEVC in .mp4; converts/drops PGS subtitles if target is .mp4).  
> 5. **Classify Worker Type:**  
   * Has VideoTranscode & GPU available \\rightarrow **GPU Worker**.  
   * Has AudioTranscode or CPU-only VideoTranscode \\rightarrow **CPU Worker**.  
   * Only ContainerRemux / stream stripping (-c copy) \\rightarrow **I/O Worker**.

### **4.2 Modular Encoder Architecture (v1: NVENC)**

To keep v1 focused while making future GPUs trivial to add, the compiler delegates hardware flags to an EncoderProvider interface:  
`type EncoderProvider interface {`  
    `Name() string                                    // e.g., "nvenc", "qsv", "vaapi", "cpu"`  
    `Detect() (Capabilities, error)                   // Probes supported codecs (H264, HEVC, AV1) & max sessions`  
    `BuildDecodeArgs(in StreamInfo) []string          // e.g., -hwaccel cuda -hwaccel_output_format cuda`  
    `BuildScaleFilter(targetHeight int) string        // e.g., scale_cuda=-2:1080`  
    `BuildEncodeArgs(req VideoTask) []string          // Maps "Balanced" preset -> -c:v hevc_nvenc -cq 24 -preset p5`  
`}`

> * **v1 ships with:** NVENCProvider and CPUProvider (libx265, libsvtav1, libx264).  
> * **v2+:** Drop in QSVProvider, VAAPIProvider, AMFProvider, VideoToolboxProvider without touching the compiler or scheduler.

### **4.3 Per-File Job History & Execution Logs**

Every tracked media file in SQLite maintains an ordered **Job History** list recording every inspection, transcode, remux, or retry attempt:

> * **Orchestration & Meta Status Info:** Stored in SQLite for fast querying—Job ID, timestamps (queued, started, finished, duration), assigned node and worker type (GPU / CPU / I/O), active Target Profile version, computed task diff, exact FFmpeg command executed, exit code, outcome status (`Queued`, `Running`, `Success`, `Failed`, `Skipped`), file size delta (original vs. output), and verification results (FFprobe check, size guardrail).
> * **CLI Output & Log Retention:** Full captured `stdout` and `stderr` from FFmpeg (with `\r` progress-line spam collapsed/sampled), alongside structured orchestration events (e.g., gRPC transfer timing, cache copy, atomic swap), are compressed (`zstd`/`gzip`) and written to disk per job rather than stored as large blobs in SQLite—keeping the database fast and backups small. Configurable **log retention** settings (e.g., keep last N jobs per file, max age, or max total log storage cap such as 10 GB) automatically prune old log files while preserving the lightweight SQLite metadata.

## **5\. Remote Nodes & Zero-Config Networking**

> * **Pairing:** Server generates a one-time pairing token (or environment variable SERVER\_URL \+ NODE\_TOKEN in Docker Compose). Node connects, registers its CPU cores, GPU capabilities (nvidia-smi / FFmpeg probe), and local cache space.  
> * **Default Mode (gRPC Streaming):** No NFS/SMB mounts or path mapping required. When a remote node claims a job, the server streams the source file in chunks over gRPC directly to the node's local cache; when finished, the node streams the output back to the server, which atomically swaps it into the library.  
> * **Optional Direct-Mount Mode:** If a user *does* mount the same NAS path on both server and node, the node runs a quick hash/stat check on the path. If accessible, it bypasses gRPC transfer and reads/writes directly.

## **6\. Automated Bottleneck Profiler**

Runs automatically on first setup (and on-demand from Settings) using a small synthetic test payload (e.g., 256 MB):

| Test | What It Measures | Automatic Optimization Applied |
| :---- | :---- | :---- |
| **Library Disk I/O** | Sequential read/write MB/s on media paths. | Caps concurrent **I/O Workers** so remuxes don't thrash spinning HDDs. |
| **Cache Disk I/O** | Sequential read/write MB/s on local cache. | If Cache I/O \> 2x Library I/O, copies source to cache before transcoding; otherwise reads directly to avoid redundant copies. |
| **Node Network Speed** | gRPC throughput (MB/s) between server and each remote node. | **Cost-aware routing:** Computes \\text{TransferTime} vs. \\text{ComputeTime}. Fast remuxes stay local; heavy GPU encodes are dispatched to remote nodes where compute time dwarfs network transfer time. |

## **7\. Library Watching & File Safety**

> * **Real-Time Watching:** Uses fsnotify for local filesystems and an automatic configurable polling fallback (e.g., every 60s) for network mounts (NFS/SMB) where inotify events do not propagate.  
> * **Stability Check:** Waits until a newly detected file's size and mtime remain unchanged for a configurable window (default 30s) so it never grabs half-copied files from Sonarr/Radarr/downloads.  
> * **Atomic Replacement (No Staging Area):** Unlike Tdarr's manual staging queue, there is **no staging area** or manual accept/reject step. Outputs are written to a temporary file, verified with ffprobe (duration within 1% of original, non-zero size, valid streams), checked against the optional "smaller than original" rule (if rejected, the temp file is deleted and the job is marked `Failed` so it appears in the **Failures** list for **Retry** or **Ignore**, preventing infinite re-scan loops), and immediately swapped into place atomically. If the container changes (e.g., `.mkv` → `.mp4`), the new file keeps the same stem with the updated extension and the old path is safely unlinked (preserving any hardlinked torrent inodes).
> * **Crash & Disconnect Recovery:** On server startup or when a remote node misses heartbeats (e.g., 60s timeout), any interrupted `Running` jobs are automatically recovered—re-queued up to a configurable retry limit (or marked `Failed` once exhausted) and any orphaned temp files in local/node caches are purged.
> * **Auto-Delete Failed Files (Off by Default):** Optional per-library or global setting (**disabled by default**) to automatically delete source files that fail transcoding/verification (e.g., corrupted media files). Enabling this option requires acknowledging a **prominent, bold safety warning and confirmation dialog** in the UI, as deleted source files cannot be recovered (though the job history and FFmpeg logs remain recorded).
> * **External App Notifications (Future / Revisit):** Optional webhooks or \*arr/Plex/Jellyfin refresh notifications are deferred for now; they can be revisited later if container-extension changes (e.g., `.mkv` → `.mp4`) cause stale path references in Sonarr/Radarr between disk scans.

## **8\. Dashboard & UI Design**

> * **Authentication:** Optional single-admin login (disabled by default for trusted LANs; toggleable in Settings or via environment variables).  
> 1. **Throughput Graph:** Interactive line chart showing **successful transcodes over time** (toggleable: Hourly / Daily / Weekly) with optional overlay for net total space saved (GB)—files that grow after transcoding (when the size guardrail is disabled) decrease the space-saved metric.  
> 2. **Global Queue ETA:** Dynamically calculated from rolling average throughput per worker type (GPU MB/s, CPU MB/s, I/O MB/s) applied to the remaining categorized backlog—far more accurate than a naive file-count ETA.  
> 3. **Live Worker Controls:** Inline \+ / \- steppers per node and per worker type (GPU, CPU, I/O) that take effect immediately without restarting containers.  
> 4. **Job Status Views (Queue, Active, Success, Failures):**  
   * **Queue:** Upcoming files awaiting dispatch, showing assigned worker bucket (GPU, CPU, I/O), estimated size, and planned tasks.  
   * **Active:** Real-time progress bars, current FPS, speed multiplier (e.g., 4.2x), and active FFmpeg command preview.  
   * **Success:** Completed files (replaced in-place automatically—no staging area), showing size saved, duration, and completion timestamp.  
   * **Failures:** Dedicated list of failed files featuring a **Status** column with a user-friendly reason for why the job failed (e.g., `"Rejected: output >= 98% of original"`, `"Duration mismatch (> 1%)"`, `"FFmpeg exited with code 1"`), plus one-click **Retry** or **Ignore** actions. Includes an **Auto-Delete Failures** setting (**off by default**) guarded by a **bold safety warning and explicit confirmation dialog** before enabling.  
   * **Per-File Job History Drawer:** Clicking any file across Queue, Success, or Failures opens its full **Job History** list, displaying every past attempt's orchestration/meta status info and expandable FFmpeg `stdout` / `stderr` logs.

## **9\. Phased Implementation Roadmap**

### **Phase 1: MVP Core (Engine, Database, Compiler & Local Scheduler)**
1. **Project Scaffolding, Docker Image & Config Foundation:** Go module layout, `//go:embed` placeholder, env/config (`PUID`/`PGID`, paths), Dockerfile (Jellyfin/BtbN FFmpeg + NVENC), and `docker-compose.yml` template.
2. **SQLite Schema, WAL Setup & Per-File Job History Store:** SQLite (WAL) tables for libraries, profiles, files, and per-file job history metadata; compressed (`zstd`/`gzip`) disk log storage with `\r` progress-line collapsing and configurable retention pruner (N jobs / age / max size).
3. **FFprobe Scanner & Multi-Library Management:** Multi-library CRUD (root paths, enable/pause toggle) and recursive FFprobe JSON scanner.
4. **Declarative Target Profile Model & Diff Engine:** Profile evaluator (`I don't care`, `Any of`, `All of`), HDR/Dolby Vision handling (HDR10 preserve, SDR tonemap, DV Profile 5 compatibility conversion), audio language safety fallback, and atomic task diffing.
5. **Modular `EncoderProvider` & FFmpeg Task Compiler:** `NVENCProvider` + `CPUProvider`, Compatibility Matrix (single-pass merging, GPU/hybrid fallback, container rules), and progress parsing.
6. **Lookahead Scheduler, Worker Pools & Atomic Replacement:** `Make It Scream!` / `Easy Does It` / `Custom` modes, GPU/CPU/I/O worker pools, atomic in-place swap (no staging area, extension updates, hardlink-safe unlink), FFprobe + size guardrail verification, and startup crash recovery.

### **Phase 2: Embedded UI, Watcher & Test Mode**
7. **Embedded React + TS + Tailwind App & Optional Auth:** `//go:embed` SPA, SSE/WebSocket live updates, and optional single-admin login (disabled by default).
8. **Guided Setup Wizard & Library/Profile Editor:** Step 1 Target Profile builder, Step 2 Execution Mode selector, and multi-library controls.
9. **Dashboard (Throughput Graph, Global ETA & Live Worker Controls):** Interactive Recharts throughput + space-saved chart, rolling-throughput ETA, and inline `+/-` worker steppers.
10. **Job Status Views & Per-File Job History Drawer:** Queue, Active, Success, and Failures lists; per-file Job History drawer with FFmpeg `stdout`/`stderr` logs; **Auto-Delete Failures** toggle (off by default) with bold safety warning & confirmation dialog.
11. **Smart Diverse Sampling (Test Mode):** Feature-signature clustering, stratified farthest-point sampling, custom output folder, Re-roll, and side-by-side comparison table.
12. **Real-Time Folder Watcher & Stability Check:** `fsnotify` + NFS/SMB polling fallback and configurable stability window (default 30s).

### **Phase 3: Distributed Nodes & Automated Profiler**
13. **Remote Node Binary, Pairing & Heartbeat Recovery:** Standalone node binary, token/env pairing, capability reporting, and 60s heartbeat timeout recovery.
14. **gRPC Chunked File Streaming & Direct-Mount Auto-Detection:** Bidirectional gRPC chunked transfers, progress heartbeats, backpressure, and NAS direct-mount bypass check.
15. **Automated Bottleneck Profiler & Cost-Aware Remote Routing:** Synthetic benchmark (Library I/O, Cache I/O, Node Network), automatic worker/cache tuning, and `TransferTime` vs. `ComputeTime` routing.