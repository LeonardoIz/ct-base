# syntax=docker/dockerfile:1
# ct-mod-backup. Build from the repository root: docker build -f mods/backup/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
COPY mods/backup/cmd ./mods/backup/cmd
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/ct-backup ./mods/backup/cmd/ct-backup

# restic from source, see restic/go.mod. The tag leaves out gRPC features it does not use, as in its releases.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS restic
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY mods/backup/restic/go.mod mods/backup/restic/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    version=$(go list -m -f '{{.Version}}' github.com/restic/restic) \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -tags disable_grpc_modules -ldflags="-s -w -X main.version=${version#v}" \
    -o /out/restic github.com/restic/restic/cmd/restic

FROM scratch
COPY mods/backup/rootfs/ /
COPY --from=restic /out/restic /usr/bin/restic
COPY --from=build /out/ct-backup /usr/bin/ct-backup
