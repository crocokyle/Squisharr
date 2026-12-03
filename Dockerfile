# syntax=docker/dockerfile:1

FROM golang:1.26-bookworm AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/squisharr ./cmd/squisharr

FROM lscr.io/linuxserver/ffmpeg:latest
COPY --from=builder /out/squisharr /usr/local/bin/squisharr

ENV SQUISHARR_PORT=8484 \
    SQUISHARR_CONFIG_DIR=/config \
    SQUISHARR_CACHE_DIR=/cache \
    NVIDIA_VISIBLE_DEVICES=all \
    NVIDIA_DRIVER_CAPABILITIES=compute,video,utility

VOLUME ["/config", "/cache", "/media"]
EXPOSE 8484

ENTRYPOINT ["/usr/local/bin/squisharr"]
