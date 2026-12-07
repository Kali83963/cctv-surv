# One image per service (REQ-001-3):
#   docker build --build-arg SERVICE=api-gateway -t campusvision/api-gateway .
FROM golang:1-alpine AS build
ARG SERVICE
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN test -n "$SERVICE" && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/app ./cmd/${SERVICE}

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
COPY web /web
COPY deploy/seed /deploy/seed
ENV WEB_DIR=/web
ENTRYPOINT ["/app"]
