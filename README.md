# Squisharr

Declarative media transcoder with GPU/CPU/I/O worker pools, distributed remote `squisharr-node` workers, smart Test Mode sampling, and a live web dashboard.

![Squisharr Dashboard](docs/dashboard.png)

## Features

- **Declarative Target Profiles**: Configure desired container (`mkv`, `mp4`, `m4v`, `webm`, `mov`), metadata/chapter stripping, accepted video codecs (`hevc`, `av1`, `h264`, `vp9`), quality presets & advanced encoder overrides (`cq`, `ten_bit`, `encoder_preset`, `max_bitrate_kbps`), resolution rules, HDR/Dolby Vision Profile 5 handling, audio codec/channel/language rules, subtitle policies, size guardrails, and idle CPU/GPU overflow backfill.
- **Siloed Worker Pools & Intelligent Hardware Queuing**: Separate concurrency limits (persisted in SQLite) for **GPU** (video transcodes), **CPU** (audio-only transcodes), and **I/O** (stream-copy remuxes & track filtering), with optional idle CPU↔GPU backfill and an adaptive auto-scaler that tunes concurrency dynamically.
- **Distributed Remote Nodes (`squisharr-node`)**: Pair external Windows or Linux machines over gRPC (`SQUISHARR_GRPC_PORT`) using UI-generated pairing tokens. Remote nodes stream media chunks/files securely, report real-time progress and hardware capabilities, and auto-update when the server version changes.
- **Smart Diverse Sampling (Test Mode)**: Scans a library for unique media signatures and tests one file per signature into a custom output directory without touching original files or mixing with production jobs/history.
- **Live Dashboard**: Interactive **Graph** (animated transfer & node topology with live per-file compression ratio) and **Table** views for active jobs, a **Complete** tab, real-time FPS/speed, per-job ETA, Global Queue ETA, Total Space Saved, Transcode Throughput charts (`Minute`, `Hourly`, `Daily`, `Weekly`), and optional Developer Mode (`pprof` bundle export & failure log summaries).

---

## Quick Start (Docker Compose)

1. Review [docker-compose.yml](docker-compose.yml) and adjust the `./sample-media:/media` volume mount to point at your media library.
2. Build and start the container:
   ```bash
   docker compose up -d --build
   ```
3. Open the web UI at **http://localhost:8484**.

> **Note:** `docker-compose.yml` is configured for NVIDIA GPU passthrough (`NVENC`/`NVDEC`). If running without an NVIDIA GPU, remove the `deploy.resources.reservations.devices` section and Squisharr will fall back to CPU software encoding.

---

## Using Squisharr

### 1. Libraries & Profiles (`/libraries`)
- Click **New Profile** (or **Edit** on an existing profile) to configure your Target Profile.
- Add a library pointing to your media path (e.g., `/media`), attach a Target Profile, and click **Scan** to probe files and enqueue non-compliant items.

### 2. Test Mode (`/test-mode`)
- Select a library, Target Profile, and output folder (default `/cache/test-output`).
- Click **Test Profile** to run one representative file per unique media signature in complete isolation from production queues and history.
- Use **Stop Test** to halt active test jobs, **Re-roll Diverse Batch** to sample other files, or **Clear Test History** to reset test records.

### 3. Dashboard (`/`)
- Switch between the **Graph** view (live server, storage, and remote node topology with real-time compression ratios) and the **Table** view for active jobs, or browse finished items in the **Complete** tab.
- Adjust **GPU**, **CPU**, and **I/O** worker counts on the fly (or enable **Intelligent Hardware Queuing**), and use **Run** / **Pause** in the header to control the production scheduler.
- Click any job row or the history icon to inspect per-file job attempts and full FFmpeg logs; click outside the drawer to close it.

### 4. Remote Nodes (`/nodes`)
- Generate a pairing token in the **Nodes** tab and download the `squisharr-node` binary for Linux or Windows directly from the server to offload transcodes to other machines.

---

## Configuration

All settings can be configured via environment variables in `docker-compose.yml`:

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
To wipe and regenerate `./sample-media` with 240 thirty-minute heuristic test videos (covering GPU, CPU, and I/O tasks with subtitles and multi-language audio) and trigger a library scan:
```powershell
.\scripts\regen-test-library.ps1 -TriggerScan
```

---

## License

Squisharr is licensed under the [Squisharr Non-Commercial License](LICENSE). Commercial or for-profit use, sale, or monetization of the Software or any derivative work is strictly prohibited.
