# A single hardened service on scratch: no shell, no libc, only ct-init and caddy.
FROM caddy:2-alpine AS caddy

FROM ghcr.io/leonardoiz/ct-base-scratch:0.1
COPY --from=caddy /usr/bin/caddy /usr/bin/caddy
COPY rootfs/ /
ENV XDG_DATA_HOME=/data XDG_CONFIG_HOME=/config
RUN ["ct-init", "check"]
EXPOSE 80
