# Squisharr

Shrink your video library without losing quality. Point Squisharr at your media folders, pick the formats you want, and let your server and spare PCs handle the rest from a single web UI.

![Squisharr Dashboard](docs/dashboard.png)

---

## Quick Start

1. Open [docker-compose.yml](docker-compose.yml) and change `./sample-media:/media` to your media folder.
2. Start Squisharr:
   ```bash
   docker compose up -d
   ```
3. Open **http://localhost:8484** in your browser.
4. Create a **Profile** (Settings → Profiles), add a **Library** (Settings → Libraries), and press **Play** in the top bar.

> **NVIDIA GPU note:** `docker-compose.yml` enables NVIDIA NVENC/NVDEC out of the box. If you don't have an NVIDIA GPU, remove the `deploy.resources.reservations.devices` section and Squisharr will use CPU encoding.

---

## Features

### Live Dashboard & Hardware Metrics
Track queue ETA, conversion progress, total space saved, and per-node CPU, GPU, encoder, decoder, and I/O charts in real time. Rearrange or resize any dashboard card with the **Pencil** icon in the header.

![Squisharr Metrics and Active Jobs Table](docs/active-jobs-table.png)

### Active Jobs Table & Graph
Watch files move between your Server, Library Disk, and Remote Nodes in real time. Switch between the **Table** view (with live FPS, ETA, bottleneck hints, and compression ratios) and the **Graph** view.

![Squisharr Active Jobs Graph](docs/active-jobs-graph.gif)

### Intelligent Hardware Queueing
Instead of guessing how many workers each machine can handle, Squisharr watches live encoding speed across your server and remote nodes and automatically finds each machine's sweet spot. It tests adding more work when there's headroom, scales back immediately if a machine slows down, mixes different task types (including CPU/GPU overflow) to keep your hardware busy without bottlenecks, and keeps your server's disk and network from getting overloaded. Turn it off anytime to use fixed worker limits and manual queue sorting.

### Before / After Quality Slider
Every video transcode saves a peak-bitrate screenshot from both the source and output so you can drag the slider to compare quality before keeping the result.

![Squisharr Before/After Frame Quality Comparison](docs/before-after.gif)

### Built-In Web Video Player
Click the **Play** button on any queued, succeeded, or completed job to preview the video directly in your browser (with automatic MP4 remux/transcode fallback for MKV and HEVC files).

![Squisharr Built-in Video Player](docs/video-player.png)

### Library Storage Map
Open **Storage Map** on any library to see which shows, movies, and codecs are taking up the most space.

![Squisharr Library Storage Map](docs/storage-map.png)

### Node Scheduling & Remote Workers
Pair extra Linux or Windows machines with `squisharr-node` to share the workload, and set a 7×24 schedule per node (**Active**, **Off**, or **Custom Worker Limits**).

![Squisharr Node Scheduling](docs/node-scheduling.gif)

### Burned-In Subtitle Removal (Beta)
Remove hardcoded subtitles using PaddleOCR, RAFT optical flow, and LaMa inpainting on your server or GPU nodes — with an optional **Draw Region** box to target where subtitles appear.

![Squisharr Burned-In Subtitle Removal](docs/subtitle-removal.png)

### Frame Trivia
Once 10 jobs with preview screenshots are complete, play **Frame Trivia** right in the web UI — choose **High Score** (3 strikes and you're out) or a **Classic 10** round.

![Squisharr Frame Trivia Setup](docs/frame-trivia-setup.png)

![Squisharr Frame Trivia Question](docs/frame-trivia.png)

![Squisharr Frame Trivia Strike](docs/frame-trivia-strike.png)

### Additional Tools
- **Custom Target Profiles**: Pick your container (`mkv`, `mp4`, `m4v`, `webm`, `mov`), video codec (`hevc`, `av1`, `h264`, `vp9`), quality preset or custom `cq` / bitrate cap, max resolution, HDR10 preservation or SDR tonemapping, audio/subtitle language filters, and size guardrails.
- **Test Mode**: Try your profile on one sample per unique media type in `/cache/test-output` without touching your real library.
- **Auto Scaling**: Let Squisharr adjust GPU, CPU, and I/O worker counts automatically, or switch to manual limits at any time.

---

## Configuration

Set environment variables in [docker-compose.yml](docker-compose.yml):

| Variable | Default | Description |
| --- | --- | --- |
| `SQUISHARR_PORT` | `8484` | Web UI & API port |
| `SQUISHARR_GRPC_PORT` | `9494` | Port for remote `squisharr-node` workers |
| `SQUISHARR_CONFIG_DIR` | `/config` (or `./config`) | Config & SQLite database folder |
| `SQUISHARR_CACHE_DIR` | `/cache` (or `./cache`) | Temporary transcode & Test Mode folder |
| `SQUISHARR_AUTH_ENABLED` | `false` | Enable web login |
| `SQUISHARR_AUTH_USERNAME` | `admin` | Login username when auth is enabled |
| `SQUISHARR_AUTH_PASSWORD` | `""` | Login password when auth is enabled |
| `PUID` / `PGID` | `1000` | User/group IDs inside the container |

---

## License

Squisharr is licensed under the [Squisharr Non-Commercial License](LICENSE). Commercial or for-profit use, sale, or monetization of the Software or any derivative work is strictly prohibited.
