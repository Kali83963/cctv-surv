# One image per service (REQ-001-3):
#   docker build --build-arg SERVICE=api-gateway -t campusvision/api-gateway .
#   docker build --target vision-worker -t campusvision/vision-worker .   # cgo + FFmpeg (ADR-014)

# ---- pure-Go services (CGO disabled, static) ----
FROM golang:1-alpine AS build
ARG SERVICE
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN test -n "$SERVICE" && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/app ./cmd/${SERVICE}

# ---- cgo toolchain with FFmpeg 7.1 headers: builds the vision-worker and runs `go test -tags ffmpeg` ----
FROM golang:1 AS gobuild-ffmpeg
RUN apt-get update && apt-get install -y --no-install-recommends pkg-config \
      libavcodec-dev libavdevice-dev libavfilter-dev libavformat-dev libswresample-dev libswscale-dev libavutil-dev \
    && rm -rf /var/lib/apt/lists/*

FROM gobuild-ffmpeg AS build-ffmpeg
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=1 go build -tags ffmpeg -trimpath -ldflags="-s -w" -o /out/app ./cmd/vision-worker

# ---- vision-worker runtime: FFmpeg shared libraries only ----
FROM debian:trixie-slim AS vision-worker
RUN apt-get update && apt-get install -y --no-install-recommends \
      libavcodec61 libavdevice61 libavfilter10 libavformat61 libswresample5 libswscale8 libavutil59 ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build-ffmpeg /out/app /app
COPY deploy/seed /deploy/seed
USER 65532:65532
ENTRYPOINT ["/app"]

# ---- default: pure-Go services ----
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
COPY web /web
COPY deploy/seed /deploy/seed
ENV WEB_DIR=/web
ENTRYPOINT ["/app"]
