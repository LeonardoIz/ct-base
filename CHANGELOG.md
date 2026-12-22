# Changelog

All notable changes are documented here. The format follows [Keep a Changelog](https://keepachangelog.com),
and versions follow [semantic versioning](https://semver.org).

## [Unreleased]

## [0.6.1] - 2026-12-22

### Added

- `ct version`, the same as `ct --version`.

### Fixed

- `docker exec app ct <not a subcommand>` no longer starts a second ct, which ran every service again and left the
  container without control socket (`ct ctl` and `ct health` failed until it was restarted). It is now an error.

## [0.6.0] - 2026-12-22

### Added

- `restart_mode: overlap`: `ctl restart` and `watch` start the new instance while the old one keeps serving, and
  keep the old one if the new one fails. See
  [Overlapping restarts](docs/configuration.md#overlapping-restarts).
- `ctl status --json` has `failures`, `started_at`, `finished_at` and `succeeded_at`.
- `secrets: ["NAME?"]`: a secret that may be missing.
- Mods `ct-mod-notify` (messages when something fails), `ct-mod-tailscale` and `ct-mod-metrics` (Prometheus and
  OpenTelemetry). See [mods](mods).
- The published images are scanned for vulnerabilities every week.

### Fixed

- Starting an instance no longer changes the mode of `sockets` that other running processes share (replicas, or
  services with the same `listen`). A server could get stuck in `accept`, ignore `stop_signal` until
  `stop_timeout` and lose a connection.

## [0.5.1] - 2026-12-22

### Added

- Mods, each with its own image and versions: `ct-mod-backup` (restic) and `ct-mod-tunnel` (Cloudflare Tunnel).
  See [mods](mods).

### Fixed

- A service with a `live` probe only sends the `recovered` event once a check passes. Before, 10 s of uptime were
  enough, so one that never got healthy alternated between `unhealthy` and `recovered`.

## [0.5.0] - 2026-12-22

### Added

- `${VAR}`, `${VAR:-default}` and `${VAR:?message}` work in every value of `ct.yaml` and the service files, not
  only in `enabled`. `ct check` warns about services whose variables are not set at build time.
- Overrides: `services.d/<name>.d/*.yaml` changes some keys of a service without copying its file.
- `timeout` for oneshot and cron services, so a hung job no longer blocks the following runs.
- `secrets`: variables that only the services listing them receive.
- Event hooks: executables in `hooks/event.d` run when a service fails, restarts, is unhealthy or recovers.
- `ready: {notify: true}`: the service reports that it is ready with systemd's `sd_notify` protocol.

### Changed

- **Breaking:** as `exec` and the other keys now expand `${VAR}`, write `$${VAR}` (or `$VAR`) where the text must
  reach the program as is, e.g. a shell variable in `[sh, -c, 'echo $${x}']`.

## [0.4.2] - 2026-12-22

### Fixed

- `ctl reload` applies changes to a socket's `reuseport` and `mode`, and to the `user` that owns a unix
  socket. Before, they were ignored while the address stayed the same. Queued connections are kept.
- Services no longer inherit `LISTEN_FDS`, `LISTEN_FDNAMES` and `LISTEN_PID` when ct itself was started with
  them (podman or systemd socket activation).
- Opening a unix socket no longer changes ct's umask for a moment, which during a reload could affect files
  created at the same time.

## [0.4.1] - 2026-12-22

### Changed

- Built with Go 1.27.5, on updated Alpine and Debian base images. `ct-base:*-debian` is about 37 MB smaller
  (amd64), since the base already has the security updates the build used to apply on top.
- CI creates the GitHub release of each tag.

## [0.4.0] - 2026-12-22

### Changed

- **Breaking:** the base images are now one package, `ghcr.io/leonardoiz/ct-base`, with the variant in the tag.
  The `ct-base-*` packages have been removed. `ghcr.io/leonardoiz/ct` keeps its name.

  | 0.3 | 0.4 |
  | --- | --- |
  | `ct-base-scratch:0.3` | `ct-base:0.4-scratch` |
  | `ct-base-distroless:0.3` | `ct-base:0.4-distroless` |
  | `ct-base-alpine:0.3` | `ct-base:0.4-alpine` |
  | `ct-base-debian:0.3` | `ct-base:0.4-debian` |
  | `ct-base-alpine:latest` | `ct-base:alpine` |

## [0.3.0] - 2026-12-09

### Added

- `sockets:` per service: ct opens TCP, UDP and unix listening sockets and passes them to the service
  with systemd's socket activation convention (`LISTEN_FDS`, `LISTEN_FDNAMES`, `LISTEN_PID`). They stay
  open while the service crashes or restarts, so new connections wait instead of being refused, and ports
  below 1024 work for services without privileges. `reuseport: true` lets another process (such as a new
  container on the host network) listen on the same port. Works with Caddy 2.9+ (`bind fd/N`, `fdgram/N`).
- `restart_delay`: the wait before the first restart, previously fixed at 1 s.
- `ctl status` and `ctl status --json` list each service's sockets.

### Changed

- The `caddy-scratch` example gets its ports from ct (HTTP, HTTPS and HTTP/3) and runs without capabilities.
- A new `edge` build deletes the previous one right away, instead of a week later.

## [0.2.1] - 2026-12-09

### Changed

- Images apply the distribution's security updates at build time (`apk upgrade`, `apt-get upgrade`), so they
  do not wait for Alpine or Debian to publish a new base image. Fixes glibc CVE-2026-84243 and CVE-2026-136270
  in `ct-base-debian`.
- Releases are immutable: CI refuses to republish an existing `X.Y.Z`; fixes ship as patch releases.
- No more `sha-<commit>` tags; `edge` builds are deleted a week after `edge` moves on.

## [0.2.0] - 2026-12-08

### Changed

- **Breaking:** ct-init is now called `ct`, since it does more than init. Update your images:

  | 0.1 | 0.2 |
  | --- | --- |
  | `/usr/bin/ct-init`, `ct-init health`, `ct-init ctl …` | `/usr/bin/ct`, `ct health`, `ct ctl …` |
  | `/etc/ct-init/`, `ct-init.yaml` | `/etc/ct/`, `ct.yaml` |
  | `CT_INIT_*` variables (`CT_INIT_DIR`, `CT_INIT_SOCKET`, `CT_INIT_DISABLE`…) | `CT_*` (`CT_DIR`, `CT_SOCKET`, `CT_DISABLE`…) |
  | `/run/ct-init.sock` | `/run/ct.sock` |
  | image `ghcr.io/leonardoiz/ct-init` (binary at `/ct-init`) | `ghcr.io/leonardoiz/ct` (binary at `/ct`) |
  | Go package `github.com/LeonardoIz/ct-base/ctinit` | `github.com/LeonardoIz/ct-base/ct` |

- CI signs every published image.

## [0.1.0] - 2026-12-08

First release.

### Images

- `ct-base-scratch`, `ct-base-distroless`, `ct-base-alpine`, `ct-base-debian` and the bare `ct-init` image,
  for `linux/amd64` and `linux/arm64`, with SBOM, provenance and a built-in `HEALTHCHECK`.

### ct-init

- PID 1: zombie reaping, subreaper outside PID 1, signal forwarding, exit codes, ordered shutdown,
  tini-compatible mode.
- Services from YAML: `longrun`, `oneshot` and `cron` types, dependencies, `ready` and `live` probes
  (`tcp`, `http`, `file`, `exec`), restart policies with backoff and `restart_limit`, `critical`, `replicas`,
  `enabled` and `CT_INIT_DISABLE`.
- Preparation: `wait` for external targets, `dirs`, `templates`; `PUID`/`PGID`/`UMASK`; secrets from
  `FILE__NAME` and `NAME_FILE=/run/secrets/…`.
- Operations: `pre_stop`, `watch`/`on_change`, `logs` (follow log files), text or JSON logs.
- Hardening: per-service `user`, `caps`, `no_new_privs` and `rlimits`.
- Commands: `health`, `ctl` (`status [--json]`, `logs [-f]`, `start`, `stop`, `restart`, `signal`,
  `reload`), `run`, `check`, `wait`, `tmpl`, `setpriv`.
- Extension points: init/finish hooks, mods, compiled modules (`ctinit` package), and the `modules/https`
  module for `https://` probes.

[0.6.1]: https://github.com/LeonardoIz/ct-base/releases/tag/v0.6.1
[0.6.0]: https://github.com/LeonardoIz/ct-base/releases/tag/v0.6.0
[0.5.1]: https://github.com/LeonardoIz/ct-base/releases/tag/v0.5.1
[0.5.0]: https://github.com/LeonardoIz/ct-base/releases/tag/v0.5.0
[0.4.2]: https://github.com/LeonardoIz/ct-base/releases/tag/v0.4.2
[0.4.1]: https://github.com/LeonardoIz/ct-base/releases/tag/v0.4.1
[0.4.0]: https://github.com/LeonardoIz/ct-base/releases/tag/v0.4.0
[0.3.0]: https://github.com/LeonardoIz/ct-base/releases/tag/v0.3.0
[0.2.1]: https://github.com/LeonardoIz/ct-base/releases/tag/v0.2.1
[0.2.0]: https://github.com/LeonardoIz/ct-base/releases/tag/v0.2.0
[0.1.0]: https://github.com/LeonardoIz/ct-base/releases/tag/v0.1.0
