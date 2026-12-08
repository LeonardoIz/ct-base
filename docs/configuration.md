# Configuration

ct-init reads its configuration from `$CT_INIT_DIR` (default `/etc/ct-init`):

```
/etc/ct-init/
├── ct-init.yaml        # optional global settings
├── services.d/*.yaml   # one service per file (*.yml also works)
└── hooks/
    ├── init.d/*        # executables run before the services
    └── finish.d/*      # executables run after everything stopped
```

A missing directory is not an error: with a command, ct-init then behaves like `tini`.
Unknown keys are errors, so typos fail loudly. Run `ct-init check` in your Dockerfile to validate everything
at build time.

## Global settings: `ct-init.yaml`

```yaml
shutdown_timeout: 10s   # default stop_timeout, and the time limit of each finish hook
log_format: text        # text | json
log_prefix: true        # text format: prefix service output with [name]
```

## Services: `services.d/<name>.yaml`

The service name is the file name without extension unless `name` is set. Names match `^[a-z0-9][a-z0-9_.-]*$`.

```yaml
exec: [/app/server, --port, "8080"]
user: app
depends: [migrate]
ready: {http: "http://127.0.0.1:8080/health"}
restart: on-failure
```

### Process

| Key | Default | Description |
| --- | --- | --- |
| `exec` | required | argv as a list; no shell involved |
| `type` | `longrun` | `longrun`, `oneshot` or `cron` (see [Lifecycle](#lifecycle)) |
| `schedule` | | `cron` only: 5-field cron expression, `@hourly`, `@daily`, `@weekly`, `@monthly`, `@yearly` or `@every 30s`; uses `$TZ` |
| `user` | ct-init's user | `name`, `uid`, `name:group` or `uid:gid`; sets `HOME` and `USER` |
| `env` | | extra environment variables |
| `dir` | image `WORKDIR` | working directory |
| `enabled` | `true` | boolean, may use `${VAR:-default}`, e.g. `enabled: ${WITH_WORKER:-true}`; see also `CT_INIT_DISABLE` |
| `replicas` | `1` | `longrun` only: runs `name-0` … `name-N-1`, each with `CT_INSTANCE=0…N-1` |

### Dependencies and preparation

| Key | Default | Description |
| --- | --- | --- |
| `depends` | | services that must be ready first. Depending on a replicated service means depending on all its replicas; a dependency on a disabled service is dropped |
| `dirs` | | `[{path, owner, mode, recursive}]`: create directories (with parents), set `mode` (octal string, e.g. `"0750"`) and chown them to `owner` (`user[:group]`, default the service `user`); `recursive: true` chowns the whole tree. `path` itself may not be a symlink |
| `templates` | | `[{src, dst, mode}]`: render `src` into `dst` with `${VAR}` substitution (see [`ct-init tmpl`](commands.md#tmpl)) using the service environment. `dst` is replaced atomically, owned by the service `user`, with `mode` (default `"0644"`) |
| `wait` | | targets that must be reachable: `tcp:host:port`, `http://…` (`https://` needs the [https module](extending.md#https-probes)) or `file:/path` |
| `wait_timeout` | `1m` | if a `wait` target is not reachable in time, the container exits with code 1 |

Before the first start of a service, ct-init applies `dirs`, then `templates`, then `wait`.
They run once per container, not on every restart.

### Health

| Key | Default | Description |
| --- | --- | --- |
| `ready` | ready once started | startup probe; dependents and `health` wait for it |
| `live` | | periodic probe; after `failures` consecutive failures the service is restarted |

### Restarts and shutdown

| Key | Default | Description |
| --- | --- | --- |
| `restart` | `never` | `never`, `on-failure` or `always`; backoff doubles from 1 s to 30 s and resets after 10 s of uptime |
| `restart_limit` | unlimited | `N/duration`, e.g. `5/1m`: more than N restarts within the window marks the service `failed` |
| `critical` | `false` | when the service ends for good (exits and is not restarted, or hits `restart_limit`), the container stops with its exit code |
| `stop_signal` | `SIGTERM` | `SIGTERM`, `SIGINT`, `SIGQUIT`, `SIGHUP`, `SIGUSR1`, `SIGUSR2`, `SIGKILL` or `SIGWINCH` |
| `stop_timeout` | `shutdown_timeout` | time between `stop_signal` and `SIGKILL` |
| `pre_stop` | | command run before `stop_signal`, e.g. to drain connections; limited to `stop_timeout`. Like exec probes, it runs with the service's user, environment and hardening |

### Hardening

| Key | Default | Description |
| --- | --- | --- |
| `caps` | unchanged | capabilities to keep, e.g. `[NET_BIND_SERVICE]`; `[]` drops all. Requires ct-init to run as root |
| `no_new_privs` | `false` | the service and its children cannot gain privileges (setuid binaries, file capabilities) |
| `rlimits` | | `{nofile: "65536", core: "0", nproc: "512:1024"}`: `soft[:hard]`, numbers or `unlimited` |

A service using any of these starts through [`ct-init setpriv`](commands.md#setpriv): it drops the bounding set,
switches user keeping the listed capabilities as *ambient* (so a non-root process really has them), sets
`no_new_privs` and the limits, then execs the service.

### Files

| Key | Default | Description |
| --- | --- | --- |
| `watch` | | paths or globs; when one changes, ct-init applies `on_change`. Polled every 2 s, which also catches atomic renames, symlink swaps (Kubernetes ConfigMaps) and bind mounts. A burst of changes triggers one action |
| `on_change` | `restart` | `restart` or a signal name, e.g. `SIGHUP` to make the service reload |
| `logs` | | globs of log files to follow; their new lines go to stdout as the service's output. Files present at start are followed from their end, new files from their beginning |

`restart`, `restart_limit`, `ready`, `live`, `replicas`, `pre_stop` and `watch` are only valid for `longrun` services.

## Probes

A probe has exactly one of:

| Kind | Passes when |
| --- | --- |
| `tcp: host:port` | a connection opens |
| `http: http://host[:port]/path` | the response status is below 400 (HTTP/1.0, no redirects) |
| `file: /path` | the file exists |
| `exec: [cmd, args]` | the command exits 0; it runs with the service's user and environment |

```yaml
ready: {http: "http://127.0.0.1:8080/health", timeout: 30s}              # timeout: total wait
live:  {exec: [pg_isready, -q], interval: 10s, timeout: 5s, failures: 3}  # timeout: per check
```

| Field | `ready` | `live` |
| --- | --- | --- |
| `timeout` | total time to become ready (default 30 s); checks run every 250 ms | limit of each check (default 5 s) |
| `interval` | n/a | time between checks (default 10 s) |
| `failures` | n/a | consecutive failures before a restart (default 3) |

`ready` runs again after every restart, and `health` reports the service as not ready until it passes.
If a service never becomes ready on its first start, it shows as `failed`; its dependents (main depends on
every service) cannot start, and the container exits with code 1. A `critical` service makes it exit at once.

## Lifecycle

**longrun** services run until they exit, then follow `restart`. When a service's process exits, whatever it
left in its process group is killed, so a restart never competes with stray workers.

**oneshot** services run to completion once, before their dependents. A failure on the first run stops the
container with the task's exit code. `ctl start` runs a finished oneshot again.

**cron** services run at each activation of `schedule`. A run still going when the next activation comes makes
that activation skip. `ctl start` runs the job now.

**main** is the container `CMD`, if any. It depends on every other service, keeps ct-init's stdin and process
group (so `docker run -it` works) and is `critical`: the container exits with its exit code. Signals that do
not stop the container (`SIGHUP`, `SIGUSR1`, `SIGUSR2`, `SIGWINCH`) are forwarded to it, or to every service
when there is no main.

Without main, the container keeps running while any non-cron service is running (or waiting to), and exits
with the code of the last service that exited. Cron jobs alone keep it running until it is stopped.

**Shutdown.** `SIGTERM`, `SIGINT` or `SIGQUIT` (also during init hooks), main exiting, a critical service
ending, or a failed oneshot stop every service: `pre_stop`, then `stop_signal`, then `SIGKILL` after
`stop_timeout`. A service stops once everything that depends on it has stopped; independent services stop in
parallel. As PID 1, ct-init finally sends `SIGTERM` and, after 2 s, `SIGKILL` to any process left. Then the
finish hooks run.

Docker kills the container 10 s after `docker stop` by default. If your longest dependency chain of
`stop_timeout`s plus the finish hooks needs more, raise it (`docker stop -t`, `stop_grace_period` in Compose).

## States

| State | Meaning | Healthy |
| --- | --- | --- |
| `waiting` | waiting for dependencies or `wait` targets | no |
| `starting` | started, waiting for its `ready` probe | no |
| `ready` | running (and ready) | yes |
| `running` | a oneshot or cron run in progress | cron only |
| `done` | oneshot finished successfully | yes |
| `scheduled` | cron job waiting for its next run | yes |
| `down` | stopped with `ctl stop` | yes |
| `restarting` | exited, restarting after backoff | no |
| `unready` | restarted but its `ready` probe timed out | no |
| `failed` | failed to start or become ready, or hit `restart_limit` | no |
| `exited` | exited and will not restart | no |
| `stopped` | stopped by shutdown or `ctl reload` | no |

## Environment

| Variable | Effect |
| --- | --- |
| `PUID`, `PGID` | renumber user and group `app` in `/etc/passwd` and `/etc/group` and chown its home (not recursively). Needs ct-init to run as root and a writable `/etc`; ignored with a warning otherwise |
| `UMASK` | octal umask (e.g. `022`) for ct-init and everything it starts |
| `FILE__NAME=/path` | sets `NAME` to the file's contents (linuxserver.io convention) |
| `NAME_FILE=/run/secrets/…` | the same, with the convention of official images (postgres, mariadb…). Only paths under `/run/secrets/` count, so variables like `SSL_CERT_FILE` keep their meaning |
| `CT_INIT_DISABLE` | comma-separated services not to start, e.g. `worker,backup` |
| `TZ` | time zone; all images ship tzdata, and cron schedules use it |
| `CT_INIT_DIR` | configuration directory (default `/etc/ct-init`) |
| `CT_INIT_SOCKET` | control socket (default `/run/ct-init.sock`, or `/tmp/ct-init.sock` when `/run` is not writable) |

ct-init sets `CT_INSTANCE` for replicas, `CT_INIT_PHASE` and `CT_INIT_EXIT_CODE` for hooks, and
`CT_INIT_ACTIVE` so that a nested `ct-init cmd` only execs `cmd`.

## Logs

- **text:** ct-init's own messages are `ct-init: …`; service output is `[name] line`, or the bare line with
  `log_prefix: false`. Main writes straight to the container output, so TTYs work.
- **json:** one object per line, `{"time","level","source","msg"}`, with `level` `info` (stdout) or `error`
  (stderr). Main and hooks are wrapped too, except an interactive main (`docker run -t`).

Lines longer than 64 KiB are split. ct-init keeps the last 500 lines of each service in memory for
[`ctl logs`](commands.md#ctl).
