# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM node:22-bookworm-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.26-bookworm AS backend
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY web/embed.go web/
COPY --from=web /src/web/dist/ web/dist/
ARG SOURCE_REVISION=development
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-X main.buildRevision=${SOURCE_REVISION}" -o /out/logcenter ./cmd/logcenter

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/* \
    && install -d -o 10001 -g 10001 -m 0700 /var/lib/logcenter
WORKDIR /app
COPY --from=backend /out/logcenter /usr/local/bin/logcenter
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/logcenter"]
