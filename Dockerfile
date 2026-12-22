# syntax=docker/dockerfile:1
# Targets: ct, ct-base-scratch, ct-base-distroless, ct-base-alpine, ct-base-debian,
# and e2e (the $BASE image plus testsvc, used by test/e2e/run.sh).
# Go cross-compiles on the build host; only the alpine/debian RUN steps need emulation.
# Base images are pinned by digest; Dependabot keeps tag and digest up to date.

ARG BASE=ct-base-alpine

FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X github.com/LeonardoIz/ct-base/ct.Version=${VERSION}" -o /out/ct ./cmd/ct

FROM build AS testsvc
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /out/testsvc ./test/e2e/testsvc \
 && mkdir -p /out/hooks/init.d /out/hooks/event.d /out/hooks/finish.d \
 && ln -s /usr/bin/testsvc /out/hooks/init.d/10-hook && ln -s /usr/bin/testsvc /out/hooks/event.d/10-hook && ln -s /usr/bin/testsvc /out/hooks/finish.d/10-hook

# Minimal rootfs shared by scratch and distroless: users, CA bundle, tzdata, /tmp, /run, config dir.
FROM --platform=$BUILDPLATFORM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS rootfs
COPY images/rootfs/ /out/
RUN apk add --no-cache tzdata && mkdir -p /out/usr/share && cp -a /usr/share/zoneinfo /out/usr/share/ \
 && mkdir -p /out/tmp /out/run /out/root /out/home/app /out/home/nonroot /out/etc/ssl/certs /out/etc/ct/services.d \
 && chmod 1777 /out/tmp && chmod 700 /out/root \
 && chown 1000:1000 /out/home/app && chown 65532:65532 /out/home/nonroot \
 && cp /etc/ssl/certs/ca-certificates.crt /out/etc/ssl/certs/

# Just the binary, for `COPY --from=ghcr.io/leonardoiz/ct /ct /usr/bin/ct`.
FROM scratch AS ct
COPY --from=build /out/ct /ct
ENTRYPOINT ["/ct"]

FROM scratch AS ct-base-scratch
COPY --from=rootfs /out/ /
COPY --from=build /out/ct /usr/bin/ct
ENV PATH=/usr/local/bin:/usr/bin:/bin SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt
ENTRYPOINT ["/usr/bin/ct"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s CMD ["/usr/bin/ct", "health"]

FROM gcr.io/distroless/static-debian13@sha256:4c2cd1dee442c9a99924a378c7c126fac8fef14771579ef567c3f2bdd7a5122a AS ct-base-distroless
COPY --from=rootfs /out/etc/passwd /out/etc/group /etc/
COPY --from=rootfs /out/etc/ct/ /etc/ct/
COPY --from=rootfs /out/home/app/ /home/app/
COPY --from=build /out/ct /usr/bin/ct
ENTRYPOINT ["/usr/bin/ct"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s CMD ["/usr/bin/ct", "health"]

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS ct-base-alpine
RUN apk upgrade --no-cache \
 && apk add --no-cache tzdata \
 && addgroup -g 1000 app && adduser -D -u 1000 -G app -h /home/app -s /sbin/nologin app \
 && mkdir -p /etc/ct/services.d
COPY --from=build /out/ct /usr/bin/ct
ENTRYPOINT ["/usr/bin/ct"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s CMD ["/usr/bin/ct", "health"]

FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979 AS ct-base-debian
RUN apt-get update \
 && apt-get upgrade -y \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd -g 1000 app && useradd -u 1000 -g app -m -s /usr/sbin/nologin app \
 && mkdir -p /etc/ct/services.d
COPY --from=build /out/ct /usr/bin/ct
ENTRYPOINT ["/usr/bin/ct"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s CMD ["/usr/bin/ct", "health"]

FROM ${BASE} AS e2e
COPY --from=testsvc /out/testsvc /usr/bin/testsvc
COPY --from=testsvc /out/hooks/ /etc/ct/hooks/
COPY test/e2e/rootfs/ /
# Rootless run (--user 1000): no caps service, ct cannot drop the bounding set.
COPY test/e2e/rootfs/etc/ct/services.d/init.yaml test/e2e/rootfs/etc/ct/services.d/web.yaml /etc/ct-rootless/services.d/
RUN ["/usr/bin/ct", "check", "testsvc", "sleep"]
CMD ["testsvc", "sleep"]
