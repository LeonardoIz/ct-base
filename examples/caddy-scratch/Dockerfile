# A single hardened service on scratch: no shell, no libc, only ct and caddy.
FROM caddy:2-alpine AS caddy

FROM ghcr.io/leonardoiz/ct-base-scratch:0.3
COPY --from=caddy /usr/bin/caddy /usr/bin/caddy
COPY rootfs/ /
ENV XDG_DATA_HOME=/data XDG_CONFIG_HOME=/config
RUN ["ct", "check"]
EXPOSE 80 443 443/udp
