# A base image with one mod, for mods/*/test.sh (see mods/lib.sh).
ARG BASE MOD
FROM ${MOD} AS mod
FROM ${BASE}
COPY --from=mod / /
RUN ["ct", "check"]
