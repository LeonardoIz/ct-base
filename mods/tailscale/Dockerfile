# syntax=docker/dockerfile:1
# ct-mod-tailscale. Build from the repository root: docker build -f mods/tailscale/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
COPY mods/tailscale/cmd ./mods/tailscale/cmd
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/ct-tailscale ./mods/tailscale/cmd/ct-tailscale

# tailscaled with the CLI inside, run as either depending on the name: 46 MB instead of 78.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS tailscale
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY mods/tailscale/tailscale/go.mod mods/tailscale/tailscale/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    version=$(go list -m -f '{{.Version}}' tailscale.com) && version=${version#v} \
 && mkdir -p /out/usr/bin && ln -s tailscaled /out/usr/bin/tailscale \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -tags ts_include_cli \
    -ldflags="-s -w -X tailscale.com/version.shortStamp=$version -X tailscale.com/version.longStamp=$version-ct" \
    -o /out/usr/bin/tailscaled tailscale.com/cmd/tailscaled

FROM scratch
COPY mods/tailscale/rootfs/ /
COPY --from=tailscale /out/ /
COPY --from=build /out/ct-tailscale /usr/bin/ct-tailscale
