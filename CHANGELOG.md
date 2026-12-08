# Changelog

All notable changes are documented here. The format follows [Keep a Changelog](https://keepachangelog.com),
and versions follow [semantic versioning](https://semver.org).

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

[0.1.0]: https://github.com/LeonardoIz/ct-base/releases/tag/v0.1.0
