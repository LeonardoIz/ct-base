# An app container with no CMD: a migration, queue workers and a cron job, all from YAML.
FROM ghcr.io/leonardoiz/ct-base-alpine:0.1
RUN apk add --no-cache postgresql18-client
COPY rootfs/ /
RUN ["ct-init", "check"]
