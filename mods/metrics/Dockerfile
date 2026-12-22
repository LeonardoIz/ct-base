# syntax=docker/dockerfile:1
# ct-mod-metrics. Build from the repository root: docker build -f mods/metrics/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
COPY mods/metrics/cmd ./mods/metrics/cmd
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/ct-metrics ./mods/metrics/cmd/ct-metrics

FROM scratch
COPY mods/metrics/rootfs/ /
COPY --from=build /out/ct-metrics /usr/bin/ct-metrics
