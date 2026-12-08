# A mod is a scratch image with files under /etc/ct (plus any binaries it needs).
# Build: docker build -t mod-heartbeat examples/mod
# Use:   COPY --from=mod-heartbeat / /
# This one uses /bin/sh, so it is for ct-base-alpine and ct-base-debian only.
FROM scratch
COPY services.d/ /etc/ct/services.d/
COPY hooks/ /etc/ct/hooks/
