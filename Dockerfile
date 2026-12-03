# syntax=docker/dockerfile:1

FROM node:22-alpine AS web-builder
WORKDIR /web
COPY web/package.json ./
RUN npm install
COPY web/ ./
RUN npm run build

FROM golang:1.26-bookworm AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
COPY --from=web-builder /internal/web/dist ./internal/web/dist
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/squisharr ./cmd/squisharr && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/squisharr-node ./cmd/squisharr-node

FROM lscr.io/linuxserver/ffmpeg:latest
COPY --from=builder /out/squisharr /usr/local/bin/squisharr
COPY --from=builder /out/squisharr-node /usr/local/bin/squisharr-node

ENV SQUISHARR_PORT=8484 \
    SQUISHARR_GRPC_PORT=9494 \
    SQUISHARR_CONFIG_DIR=/config \
    SQUISHARR_CACHE_DIR=/cache \
    NVIDIA_VISIBLE_DEVICES=all \
    NVIDIA_DRIVER_CAPABILITIES=compute,video,utility

VOLUME ["/config", "/cache", "/media"]
EXPOSE 8484 9494

ENTRYPOINT ["/usr/local/bin/squisharr"]
