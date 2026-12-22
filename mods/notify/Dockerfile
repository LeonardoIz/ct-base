# syntax=docker/dockerfile:1
# ct-mod-notify. Build from the repository root: docker build -f mods/notify/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
COPY mods/notify/cmd ./mods/notify/cmd
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/ct-notify ./mods/notify/cmd/ct-notify

# rootfs has the hooks: links to the binary, which tells them apart by CT_PHASE.
FROM scratch
COPY mods/notify/rootfs/ /
COPY --from=build /out/ct-notify /usr/bin/ct-notify
