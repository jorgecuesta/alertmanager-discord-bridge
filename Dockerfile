# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS builder
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -buildvcs=false \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/alertmanager-discord-bridge ./cmd/alertmanager-discord-bridge

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
LABEL org.opencontainers.image.source="https://github.com/jorgecuesta/alertmanager-discord-bridge" \
      org.opencontainers.image.description="Posts Prometheus Alertmanager webhooks to Discord as readable embeds" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=builder /out/alertmanager-discord-bridge /alertmanager-discord-bridge
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD ["/alertmanager-discord-bridge", "healthcheck"]
ENTRYPOINT ["/alertmanager-discord-bridge"]
