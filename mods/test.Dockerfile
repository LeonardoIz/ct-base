# A base image with one mod, for mods/*/test.sh (see mods/lib.sh). /test/busybox stands in for an
# app; there is still no /bin/sh in the variants without a shell.
ARG BASE MOD
FROM ${MOD} AS mod
FROM busybox:1.38-musl AS busybox
RUN mkdir -p /test/www && cp /bin/busybox /test/ && echo "test page" >/test/www/index.html
FROM ${BASE}
COPY --from=busybox /test /test
COPY --from=mod / /
RUN ["ct", "check"]
