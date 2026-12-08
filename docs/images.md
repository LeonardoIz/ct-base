# Images

| Image | Based on | Shell | Use it for |
| --- | --- | --- | --- |
| `ghcr.io/leonardoiz/ct-base-scratch` | `scratch` | no | static binaries, smallest attack surface |
| `ghcr.io/leonardoiz/ct-base-distroless` | `gcr.io/distroless/static-debian13` | no | static binaries that expect Debian's file layout |
| `ghcr.io/leonardoiz/ct-base-alpine` | `alpine:3.25` | yes | anything that needs packages (`apk add`) |
| `ghcr.io/leonardoiz/ct-base-debian` | `debian:trixie-slim` | yes | glibc software (`apt-get install`) |
| `ghcr.io/leonardoiz/ct-init` | `scratch` | no | just `/ct-init`, to copy into any image |

Every image is published for `linux/amd64` and `linux/arm64`, with an SBOM and build provenance attached.

## Contents

All `ct-base-*` images have:

- `/usr/bin/ct-init` as `ENTRYPOINT`;
- `HEALTHCHECK --interval=30s --timeout=5s --start-period=60s CMD ["/usr/bin/ct-init", "health"]`;
- an empty `/etc/ct-init/services.d/`;
- CA certificates and tzdata (set `TZ`);
- user and group `app` (1000:1000) with home `/home/app`, the account that `PUID`/`PGID` renumber.

The scratch and distroless images also have `root`, `nonroot` (65532) and `nobody` (65534), a `/tmp` with mode
1777 and a `/run`. The scratch image sets `PATH` and `SSL_CERT_FILE`.

## Tags

| Tag | Points to |
| --- | --- |
| `X.Y.Z` | a release, e.g. `0.1.0` |
| `X.Y` | the latest patch release of `X.Y`, e.g. `0.1` |
| `latest` | the latest release |
| `edge` | the latest commit on `main` |
| `sha-<commit>` | a specific commit |

Pin production images by digest (`image@sha256:…`) or by `X.Y.Z`. Release images are signed with cosign
(keyless, GitHub OIDC). Verifying needs cosign 3 or later; cosign 2 does not find the signatures:

```sh
cosign verify ghcr.io/leonardoiz/ct-base-alpine:0.1.0 \
  --certificate-identity-regexp 'https://github.com/LeonardoIz/ct-base/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Writing an image

```dockerfile
FROM ghcr.io/leonardoiz/ct-base-debian:0.1
RUN apt-get update && apt-get install -y --no-install-recommends nginx php-fpm \
 && rm -rf /var/lib/apt/lists/*
COPY ct-init/ /etc/ct-init/
RUN ["ct-init", "check"]
```

- Put one YAML file per service in `/etc/ct-init/services.d/`; see [configuration](configuration.md).
- Keep `CMD` for the process whose exit should stop the container, or leave it unset to supervise only services.
- Run `ct-init check` at build time: it catches typos, missing binaries and unknown users before you ship.
- Prefer `user:` in service files to `USER` in the Dockerfile: ct-init can then prepare directories as root
  and still run each service unprivileged. Running the whole container as non-root (`--user 1000`) also works,
  minus `caps`, `PUID`/`PGID` and chowning to other users.

## Using ct-init in another image

```dockerfile
FROM node:22-slim
COPY --from=ghcr.io/leonardoiz/ct-init:0.1 /ct-init /usr/bin/ct-init
ENTRYPOINT ["/usr/bin/ct-init"]
HEALTHCHECK CMD ["/usr/bin/ct-init", "health"]
CMD ["node", "server.js"]
```

ct-init needs nothing from the image: no shell, no libc. `PUID`/`PGID` only work if the image has a user named
`app`.

## Environment variables

See [configuration › environment](configuration.md#environment) for `PUID`, `PGID`, `UMASK`, `TZ`, secrets
(`FILE__NAME`, `NAME_FILE`) and `CT_INIT_*`.
