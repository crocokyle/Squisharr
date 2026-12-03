# syntax=docker/dockerfile:1

FROM golang:1.26-bookworm AS builder
WORKDIR /src

COPY go.mod ./
RUN go mod download || true

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/squisharr ./cmd/squisharr

FROM lscr.io/linuxserver/ffmpeg:latest AS ffmpeg-bin

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    tzdata \
    libgomp1 \
    && rm -rf /var/lib/apt/lists/*

COPY --from=ffmpeg-bin /usr/local/bin/ffmpeg /usr/local/bin/ffmpeg
COPY --from=ffmpeg-bin /usr/local/bin/ffprobe /usr/local/bin/ffprobe
COPY --from=builder /out/squisharr /usr/local/bin/squisharr

ENV SQUISHARR_PORT=8484 \
    SQUISHARR_CONFIG_DIR=/config \
    SQUISHARR_CACHE_DIR=/cache \
    NVIDIA_VISIBLE_DEVICES=all \
    NVIDIA_DRIVER_CAPABILITIES=compute,video,utility

VOLUME ["/config", "/cache", "/media"]
EXPOSE 8484

ENTRYPOINT ["/usr/local/bin/squisharr"]
