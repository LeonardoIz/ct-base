# Images

| Image | Based on | Shell | Use it for |
| --- | --- | --- | --- |
| `ghcr.io/leonardoiz/ct-base:0.6-scratch` | `scratch` | no | static binaries, smallest attack surface |
| `ghcr.io/leonardoiz/ct-base:0.6-distroless` | `gcr.io/distroless/static-debian13` | no | static binaries that expect Debian's file layout |
| `ghcr.io/leonardoiz/ct-base:0.6-alpine` | `alpine:3.25` | yes | anything that needs packages (`apk add`) |
| `ghcr.io/leonardoiz/ct-base:0.6-debian` | `debian:trixie-slim` | yes | glibc software (`apt-get install`) |
| `ghcr.io/leonardoiz/ct` | `scratch` | no | just `/ct`, to copy into any image |

Every image is published for `linux/amd64` and `linux/arm64`, with an SBOM and build provenance attached.

## Contents

All `ct-base` images have:

- `/usr/bin/ct` as `ENTRYPOINT`;
- `HEALTHCHECK --interval=30s --timeout=5s --start-period=60s CMD ["/usr/bin/ct", "health"]`;
- an empty `/etc/ct/services.d/`;
- CA certificates and tzdata (set `TZ`);
- user and group `app` (1000:1000) with home `/home/app`, the account that `PUID`/`PGID` renumber.

The scratch and distroless images also have `root`, `nonroot` (65532) and `nobody` (65534), a `/tmp` with mode
1777 and a `/run`. The scratch image sets `PATH` and `SSL_CERT_FILE`.

## Tags

The base images are one package, `ghcr.io/leonardoiz/ct-base`, tagged `<version>-<variant>`, where the variant
is `scratch`, `distroless`, `alpine` or `debian`. `ghcr.io/leonardoiz/ct` uses the version alone.

| `ct-base` | `ct` | Points to |
| --- | --- | --- |
| `X.Y.Z-alpine` | `X.Y.Z` | a release, e.g. `0.6.0-alpine` |
| `X.Y-alpine` | `X.Y` | the latest patch release of `X.Y`, e.g. `0.6-alpine` |
| `alpine` | `latest` | the latest release |
| `edge-alpine` | `edge` | the latest commit on `main` |

`ct-base` has no `latest` tag: you always choose a variant.

Releases are immutable: `X.Y.Z` is built once and never replaced, so pinning `X.Y.Z` or its digest
(`image@sha256:…`) always gives the same image. Fixes, including updates of the underlying Alpine or Debian
image, ship as a new patch release, which moves the `X.Y` and latest tags. A new `edge` build deletes the previous one;
do not pin `edge` digests.

Release images are signed with cosign (keyless, GitHub OIDC). Verifying needs cosign 3 or later; cosign 2 does not find the signatures:

```sh
cosign verify ghcr.io/leonardoiz/ct-base:0.6.0-alpine \
  --certificate-identity-regexp 'https://github.com/LeonardoIz/ct-base/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Writing an image

```dockerfile
FROM ghcr.io/leonardoiz/ct-base:0.6-debian
RUN apt-get update && apt-get install -y --no-install-recommends nginx php-fpm \
 && rm -rf /var/lib/apt/lists/*
COPY ct/ /etc/ct/
RUN ["ct", "check"]
```

- Put one YAML file per service in `/etc/ct/services.d/`; see [configuration](configuration.md).
- Keep `CMD` for the process whose exit should stop the container, or leave it unset to supervise only services.
- Run `ct check` at build time: it catches typos, missing binaries and unknown users before you ship.
- Prefer `user:` in service files to `USER` in the Dockerfile: ct can then prepare directories as root
  and still run each service unprivileged. Running the whole container as non-root (`--user 1000`) also works,
  minus `caps`, `PUID`/`PGID` and chowning to other users.

## Using ct in another image

```dockerfile
FROM node:22-slim
COPY --from=ghcr.io/leonardoiz/ct:0.6 /ct /usr/bin/ct
ENTRYPOINT ["/usr/bin/ct"]
HEALTHCHECK CMD ["/usr/bin/ct", "health"]
CMD ["node", "server.js"]
```

ct needs nothing from the image: no shell, no libc. `PUID`/`PGID` only work if the image has a user named
`app`.

## Environment variables

See [configuration › environment](configuration.md#environment) for `PUID`, `PGID`, `UMASK`, `TZ`, secrets
(`FILE__NAME`, `NAME_FILE`) and `CT_*`.
