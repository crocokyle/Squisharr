# Squisharr

Declarative media transcoder with GPU/CPU/I/O worker pools, distributed remote `squisharr-node` workers, smart Test Mode sampling, and a live customizable web dashboard.

![Squisharr Dashboard](docs/dashboard.png)

![Squisharr Active Jobs Table](docs/active-jobs-table.png)

![Squisharr Active Jobs Graph](docs/active-jobs-graph.png)

## Features

- **Declarative Target Profiles**: Choose your target container (`mkv`, `mp4`, `m4v`, `webm`, `mov`), video codecs (`hevc`, `av1`, `h264`, `vp9`), quality presets or custom `cq` / `10-bit` / bitrate caps, resolution limits, HDR / Dolby Vision Profile 5 handling, audio & subtitle rules, and size guardrails.
- **Siloed Worker Pools & Intelligent Hardware Queuing**: Separate **GPU** (video), **CPU** (audio), and **I/O** (remux/copy) concurrency pools with automatic bottleneck detection and dynamic auto-scaling.
- **Distributed Remote Nodes (`squisharr-node`)**: Offload transcodes to extra Linux or Windows machines over gRPC (`9494`) with UI-generated pairing tokens, live progress streaming, and automatic node updates.
- **Live Active Jobs Graph & Table**: Watch files move between your Server, Library Disk, and Remote Nodes in real time with live per-file compression ratios, or switch to the **Table** view and **Complete** tab. Drag nodes, zoom/pan, resize cards, or click the **Pencil** icon in the header to rearrange the entire Dashboard.
- **WinDirStat-Style Storage Map**: Open **Storage Map** on any library in Settings to inspect folder/file sizes and video codecs with an interactive treemap.
- **Smart Test Mode**: Automatically picks one file per unique media signature and transcodes into an isolated output folder so you can verify your profile before running on your live library.
- **Before / After Frame Quality Comparison**: For every video transcode, Squisharr automatically samples the peak-bitrate frame from the source and output so you can interactively inspect visual quality in the File Job History drawer.
- **Node Scheduling**: Configure a 7×24 active-hours grid per node with **Active**, **Off** (graceful drain), and **Custom Worker Limits** modes so nodes only process during the hours you choose.

![Squisharr Before/After Frame Quality Comparison](docs/before-after.gif)

![Squisharr Node Scheduling](docs/node-scheduling.gif)

![Squisharr Library Storage Map](docs/storage-map.png)

---

## Quick Start (Docker Compose)

1. Open [docker-compose.yml](docker-compose.yml) and change `./sample-media:/media` to your media folder.
2. Start Squisharr:
   ```bash
   docker compose up -d
   ```
3. Open **http://localhost:8484** in your browser.

> **Note:** `docker-compose.yml` enables NVIDIA GPU acceleration (`NVENC`/`NVDEC`). If you don't have an NVIDIA GPU, remove the `deploy.resources.reservations.devices` block and Squisharr will use CPU encoding automatically.

---

## Simple User Guide

1. **Create a Profile** (**Settings → Profiles → New Profile**)
   Pick what you want your media to look like (for example: `MKV`, `HEVC`, `1080p` max, `AAC` audio).
2. **Add Your Library** (**Settings → Libraries → New Library**)
   Point it at `/media` (or a subfolder), attach your Profile, and save. Squisharr scans your library and queues any files that don't match your profile. Click **Storage Map** on any library to see what's taking up space.
3. **Try Test Mode First (Optional)** (**Test Mode**)
   Click **Test Profile** to transcode a small diverse sample into `/cache/test-output` without modifying your original files.
4. **Press Play** (**Top Header Play Button**)
   Click **Play** in the top bar to start processing. Adjust worker limits (or leave **Auto Scaling** enabled), and optionally pair extra computers under **Settings → Nodes** & **Node Downloads**.

---

## Configuration

Environment variables can be set in [docker-compose.yml](docker-compose.yml):

| Variable | Default | Description |
| --- | --- | --- |
| `SQUISHARR_PORT` | `8484` | HTTP web UI & API port |
| `SQUISHARR_GRPC_PORT` | `9494` | gRPC hub port for remote `squisharr-node` workers |
| `SQUISHARR_CONFIG_DIR` | `/config` (or `./config`) | Config & SQLite directory |
| `SQUISHARR_CACHE_DIR` | `/cache` (or `./cache`) | Temporary transcode & Test Mode output directory |
| `SQUISHARR_DOWNLOADS_DIR` | `/usr/local/share/squisharr/downloads` (or `./bin/downloads`) | Directory serving `squisharr-node` binaries for download/auto-update |
| `SQUISHARR_DB_PATH` | `<config>/squisharr.db` | SQLite database path |
| `SQUISHARR_LOGS_DIR` | `<config>/logs` | Per-job FFmpeg log directory |
| `SQUISHARR_AUTH_ENABLED` | `false` | Enable session-based login |
| `SQUISHARR_AUTH_USERNAME` | `admin` | Login username when auth is enabled |
| `SQUISHARR_AUTH_PASSWORD` | `""` | Login password when auth is enabled |
| `SQUISHARR_LOG_RETENTION_MAX_BYTES` | `10737418240` | Max log storage (10 GiB) |
| `SQUISHARR_LOG_RETENTION_MAX_JOBS` | `20` | Max retained job logs per file |
| `SQUISHARR_LOG_RETENTION_MAX_DAYS` | `90` | Max log age in days |
| `PUID` / `PGID` | `1000` | User/group IDs inside the container |

---

## Development & Testing

### Go Unit Tests
```bash
go test ./...
```

### Playwright E2E UI Tests (via Docker)
With Squisharr running on `http://localhost:8484`:
```powershell
.\scripts\run-e2e.ps1
```
This runs the Chromium E2E suite in [web/e2e/squisharr.spec.ts](web/e2e/squisharr.spec.ts) inside `mcr.microsoft.com/playwright:v1.52.0-noble` without requiring Node.js on the host.

### Regenerate Sample Test Library
To wipe and regenerate `./sample-media` with 240 thirty-minute heuristic test videos and trigger a library scan:
```powershell
.\scripts\regen-test-library.ps1 -TriggerScan
```

---

## License

Squisharr is licensed under the [Squisharr Non-Commercial License](LICENSE). Commercial or for-profit use, sale, or monetization of the Software or any derivative work is strictly prohibited.
