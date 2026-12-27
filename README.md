# ct-base

Container base images built around **ct**, a small init system and service supervisor written in Go.
One static binary (~3.5 MB, no libc, no shell) that runs as PID 1, supervises one or many services and
ships the utilities containers usually need. Images for `amd64` and `arm64`.

Read [why I built it and how it works](https://me.l7i3.dev/posts/ct-base/).

> **Status:** pre-1.0 ([latest release](https://github.com/LeonardoIz/ct-base/releases/latest)). The configuration format may still change before 1.0; breaking changes are listed in the [changelog](CHANGELOG.md).

## Why

s6-overlay, the linuxserver.io base and tini each cover part of the job. ct aims to cover all of it with
one declarative YAML file per service and no shell scripts:

- **PID 1 done right:** zombie reaping, signal forwarding, exit codes, ordered shutdown.
- **Supervision:** dependencies, readiness and liveness probes, restart policies with backoff and limits,
  oneshot tasks, cron jobs with timeouts, replicas, hooks on failures and recoveries.
- **Preparation without scripts:** wait for other containers, create and chown directories, render config
  templates, load Docker secrets and hand each one only to the services that need it.
- **Operations:** `health` for `HEALTHCHECK`, a control socket (`status`, `logs -f`, `restart`, `reload`…),
  `run` to execute commands as a service would.
- **Hardening:** per-service user, capabilities, `no_new_privs` and resource limits.
- **Sockets:** ct opens listening sockets and passes them in (systemd socket activation), so ports stay
  open while a service restarts and privileged ports need no privileges.
- **Extensible:** `${VAR}` in any setting, per-service override files, hooks, *mods* (drop-in images) and
  compiled-in Go modules.

## Quick start

```dockerfile
FROM ghcr.io/leonardoiz/ct-base:0.6-alpine
COPY app /app/server
COPY services.d/ /etc/ct/services.d/
RUN ["ct", "check", "/app/server"]   # fail the build on a bad config
CMD ["/app/server"]
```

`services.d/migrate.yaml` and `services.d/worker.yaml`:

```yaml
type: oneshot                 # runs once, before the services that depend on it
exec: [/app/server, migrate]
user: app
wait: ["tcp:db:5432"]         # another container
```

```yaml
exec: [/app/server, worker]
user: app
depends: [migrate]
replicas: 2
restart: on-failure
restart_limit: 5/1m
```

The `CMD` becomes the `main` service: it starts last, and the container stops when it exits.
Without a `CMD`, the container runs until every service has finished.
With neither a `CMD` nor services, ct behaves like `tini`.

```sh
docker exec app ct ctl status
docker exec app ct ctl logs -f worker-0
docker exec app ct run worker-0 -- /app/server shell
```

## Images

| Image | Based on | Contents |
| --- | --- | --- |
| `ghcr.io/leonardoiz/ct-base:0.6-scratch` | `scratch` | ct, CA certificates, tzdata, users |
| `ghcr.io/leonardoiz/ct-base:0.6-distroless` | `gcr.io/distroless/static-debian13` | ct, CA certificates, tzdata, users |
| `ghcr.io/leonardoiz/ct-base:0.6-alpine` | `alpine:3.25` | ct, tzdata, user `app` |
| `ghcr.io/leonardoiz/ct-base:0.6-debian` | `debian:trixie-slim` | ct, CA certificates, tzdata, user `app` |
| `ghcr.io/leonardoiz/ct` | `scratch` | only `/ct`, to copy into any image |

All `ct-base` images use ct as `ENTRYPOINT` and `ct health` as `HEALTHCHECK`.
See [docs/images.md](docs/images.md) for users, tags, environment variables and using ct in your own image.

## Documentation

| Document | Contents |
| --- | --- |
| [Configuration](docs/configuration.md) | `ct.yaml`, service files, sockets, probes, lifecycle, states |
| [Commands](docs/commands.md) | `health`, `ctl`, `run`, `check`, `wait`, `tmpl`, `setpriv` |
| [Images](docs/images.md) | variants, tags, users, environment variables |
| [Extending](docs/extending.md) | hooks, mods, compiled modules, `https://` probes |
| [Mods](mods) | ready-made add-ons: backups with restic, failure notifications, Prometheus and OpenTelemetry metrics, Tailscale, Cloudflare Tunnel |
| [Examples](examples) | nginx + php-fpm, a worker stack, caddy on scratch, tini mode, mods, modules |
| [Contributing](CONTRIBUTING.md) | layout, tests, CI |
| [Changelog](CHANGELOG.md) | changes per release |
| [Security](SECURITY.md) | security model and reporting |

## License

[Apache-2.0](LICENSE)
