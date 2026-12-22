# syntax=docker/dockerfile:1
# ct-mod-tunnel. Build from the repository root: docker build -f mods/tunnel/Dockerfile .
FROM cloudflare/cloudflared:2026.12.2@sha256:1984c699f48667554b8249e4f4953bf3d217ec20a9f6974a3770fb79712087e4 AS cloudflared

FROM scratch
COPY mods/tunnel/rootfs/ /
COPY --from=cloudflared --chown=0:0 /usr/local/bin/cloudflared /usr/bin/cloudflared
