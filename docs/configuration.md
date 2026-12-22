# Configuration

ct reads its configuration from `$CT_DIR` (default `/etc/ct`):

```
/etc/ct/
├── ct.yaml             # optional global settings
├── services.d/*.yaml   # one service per file (*.yml also works)
├── services.d/<name>.d/*.yaml   # overrides of that service
└── hooks/
    ├── init.d/*        # executables run before the services
    ├── event.d/*       # executables run when a service fails or recovers
    └── finish.d/*      # executables run after everything stopped
```

A missing directory is not an error: with a command, ct then behaves like `tini`.
Unknown keys are errors, so typos fail loudly. Run `ct check` in your Dockerfile to validate everything
at build time.

## Variables

Every value in `ct.yaml` and the service files, `exec` included, may use environment variables, with the
syntax of [`ct tmpl`](commands.md#tmpl): `${VAR}` (an error if unset), `${VAR:-default}`, `${VAR:?message}`
and `$${` for a literal `${`. `$VAR` without braces is left alone.

```yaml
type: cron
schedule: ${BACKUP_SCHEDULE:-@daily}
exec: [/usr/bin/backup, --keep, "${BACKUP_KEEP:-7}"]   # quotes are needed inside [ ] and { }
enabled: ${WITH_BACKUP:-true}
```

- They are read from the container's environment, after loading [secrets](#environment), when ct starts and on
  `ctl reload`. A service's own `env` and `CT_INSTANCE` are not available.
- A shell variable in a script needs the escape or no braces: `[sh, -c, 'for f in *; do echo "$${f}.bak"; done']`.
- A value stays one value: a variable cannot add keys or list items.
- The variables of a disabled service need not be set.
- Do not put secrets in `exec`: any user in the container can read command lines.

## Global settings: `ct.yaml`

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

### Overrides: `services.d/<name>.d/*.yaml`

To change part of a service that comes from a base image or a [mod](extending.md#mods), put the keys to change
in a file under `<name>.d/`, where `<name>` is the service's file name without extension:

```yaml
# services.d/backup.d/local.yaml
schedule: "@hourly"
env: {REGION: eu}      # merged with the service's env
user: null             # back to the default
```

Files apply in lexical order, before [variables](#variables) are expanded. A key replaces the original one
whole, lists and probes included; only `env` and `rlimits` are merged key by key. `null` removes a key. An
override of a service that does not exist is an error.

### Process

| Key | Default | Description |
| --- | --- | --- |
| `exec` | required | argv as a list; no shell involved |
| `type` | `longrun` | `longrun`, `oneshot` or `cron` (see [Lifecycle](#lifecycle)) |
| `schedule` | | `cron` only: 5-field cron expression, `@hourly`, `@daily`, `@weekly`, `@monthly`, `@yearly` or `@every 30s`; uses `$TZ` |
| `user` | ct's user | `name`, `uid`, `name:group` or `uid:gid`; sets `HOME` and `USER` |
| `env` | | extra environment variables |
| `secrets` | | names of variables that only the services listing them get; see [Secrets](#secrets) |
| `dir` | image `WORKDIR` | working directory |
| `enabled` | `true` | boolean, usually a [variable](#variables): `enabled: ${WITH_WORKER:-true}`; see also `CT_DISABLE` |
| `replicas` | `1` | `longrun` only: runs `name-0` … `name-N-1`, each with `CT_INSTANCE=0…N-1` |
| `timeout` | unlimited | `oneshot` and `cron` only: a run that takes longer gets `stop_signal`, then `SIGKILL` after `stop_timeout`, and fails with code 124 |

### Secrets

By default every service inherits the whole container environment, including the secrets loaded from
[`FILE__NAME` and `NAME_FILE`](#environment). Listing a variable in `secrets` reserves it for the services that
list it; several can share one:

```yaml
# web.yaml                          # worker.yaml
secrets: [DB_PASSWORD, SESSION_KEY] # secrets: [DB_PASSWORD]
```

Here no other service gets either variable, and `worker` does not get `SESSION_KEY`. It works for any variable,
however it was set. ct refuses to start if a listed one is missing, unless it is written with a `?`
(`secrets: ["API_TOKEN?"]`). Variables nobody lists still reach every
service, and main (the container `CMD`) and hooks get all of them. Exec probes, `pre_stop`, templates and
`ct run` see what their service sees; `${VAR}` in the configuration can use any variable.

### Dependencies and preparation

| Key | Default | Description |
| --- | --- | --- |
| `depends` | | services that must be ready first. Depending on a replicated service means depending on all its replicas; a dependency on a disabled service is dropped |
| `dirs` | | `[{path, owner, mode, recursive}]`: create directories (with parents), set `mode` (octal string, e.g. `"0750"`) and chown them to `owner` (`user[:group]`, default the service `user`); `recursive: true` chowns the whole tree. `path` itself may not be a symlink |
| `templates` | | `[{src, dst, mode}]`: render `src` into `dst` with `${VAR}` substitution (see [`ct tmpl`](commands.md#tmpl)) using the service environment. `dst` is replaced atomically, owned by the service `user`, with `mode` (default `"0644"`) |
| `wait` | | targets that must be reachable: `tcp:host:port`, `http://…` (`https://` needs the [https module](extending.md#https-probes)) or `file:/path` |
| `wait_timeout` | `1m` | if a `wait` target is not reachable in time, the container exits with code 1 |

Before the first start of a service, ct applies `dirs`, then `templates`, then `wait`.
They run once per container, not on every restart.

### Health

| Key | Default | Description |
| --- | --- | --- |
| `ready` | ready once started | startup probe; dependents and `health` wait for it |
| `live` | | periodic probe; after `failures` consecutive failures the service is restarted |

### Restarts and shutdown

| Key | Default | Description |
| --- | --- | --- |
| `restart` | `never` | `never`, `on-failure` or `always`; the wait before a restart starts at `restart_delay`, doubles up to 30 s and resets after 10 s of uptime |
| `restart_delay` | `1s` | wait before the first restart, e.g. `200ms` for a proxy whose [sockets](#sockets) hold connections meanwhile |
| `restart_limit` | unlimited | `N/duration`, e.g. `5/1m`: more than N restarts within the window marks the service `failed` |
| `restart_mode` | `stop` | `overlap`: `ctl restart` and `watch` start the new instance before stopping the old one; see [Overlapping restarts](#overlapping-restarts) |
| `critical` | `false` | when the service ends for good (exits and is not restarted, or hits `restart_limit`), the container stops with its exit code |
| `stop_signal` | `SIGTERM` | `SIGTERM`, `SIGINT`, `SIGQUIT`, `SIGHUP`, `SIGUSR1`, `SIGUSR2`, `SIGKILL` or `SIGWINCH` |
| `stop_timeout` | `shutdown_timeout` | time between `stop_signal` and `SIGKILL` |
| `pre_stop` | | command run before `stop_signal`, e.g. to drain connections; limited to `stop_timeout`. Like exec probes, it runs with the service's user, environment and hardening |

#### Overlapping restarts

```yaml
restart_mode: overlap
sockets: [{name: http, listen: "tcp:[::]:80"}]
ready: {notify: true}
```

`ctl restart`, or a change in a `watch`ed file, starts a second instance while the first one keeps serving. When
the new one reports `READY=1`, the old one gets `stop_signal` and has `stop_timeout` to finish what it is doing.
If the new one exits, or is not ready within `ready.timeout`, it is stopped and **the old one stays**: a broken
configuration or build does not take the service down. `ctl restart` then fails with the reason, and ct sends a
`failed` [event](extending.md#events).

- It needs [`sockets`](#sockets), which both instances share, and `ready: {notify: true}`, because the old instance
  could answer a probe of the port. It takes no `pre_stop`.
- For a moment two instances run at once: the service must not need exclusive access to its data or to another
  port (in Caddy, `admin off`).
- Other restarts work as always: after a crash or a failed `live` probe there is no good instance to keep, and
  `ctl reload` stops a changed service before starting it.
- What the old instance does with its last connections depends on the program. Go's `http.Server`, and so
  Caddy, may drop connections accepted at the very moment it shuts down: a few per restart in a test with Caddy
  under full load. In your own Go server, close the listener shortly before calling `Shutdown`.
- On a `udp` socket the instances take each other's packets while both are running, so some HTTP/3 connections
  can fail.

### Hardening

| Key | Default | Description |
| --- | --- | --- |
| `caps` | unchanged | capabilities to keep, e.g. `[NET_BIND_SERVICE]`; `[]` drops all. Requires ct to run as root |
| `no_new_privs` | `false` | the service and its children cannot gain privileges (setuid binaries, file capabilities) |
| `rlimits` | | `{nofile: "65536", core: "0", nproc: "512:1024"}`: `soft[:hard]`, numbers or `unlimited` |

A service using any of these starts through [`ct setpriv`](commands.md#setpriv): it drops the bounding set,
switches user keeping the listed capabilities as *ambient* (so a non-root process really has them), sets
`no_new_privs` and the limits, then execs the service.

### Sockets

```yaml
sockets:
  - {name: http, listen: "tcp:[::]:80"}
  - {name: https, listen: "tcp:[::]:443", reuseport: true}
  - {name: h3, listen: "udp:[::]:443"}
  - {name: admin, listen: "unix:/run/app/admin.sock", mode: "0660"}
```

ct opens these sockets once, as its own user (root, so ports below 1024 work for a service with
`user:` and no capabilities), and passes them to every instance of the service with systemd's socket
activation convention: fd 3, 4… in the order listed, `LISTEN_FDS`, `LISTEN_FDNAMES` (the names,
`:`-separated) and `LISTEN_PID`. Any program that supports socket activation can use them without
knowing about ct; for Caddy see [below](#caddy).

The sockets live as long as the container, not the service: while the service is down (crashed,
restarting, restarted by `live`, or stopped with `ctl stop`) new connections wait in the kernel's queue
and the next instance accepts them; they are not refused. Only connections the dead process had already
accepted are lost. In a crash loop the restart wait doubles up to 30 s, and queued clients may time out
before anyone accepts them; a low `restart_delay` keeps the first restart fast.

| Key | Default | Description |
| --- | --- | --- |
| `name` | required | unique within the service, `[a-z0-9][a-z0-9_.-]*` |
| `listen` | required | `tcp:host:port`, `udp:host:port` or `unix:/path`. `0.0.0.0` is IPv4 only, `[::]` is IPv4 and IPv6; so declare one or the other for a port, not both |
| `reuseport` | `false` | set `SO_REUSEPORT`, so another process (e.g. the ct of a new container on the host network) can listen on the same port while this one still does. Both sides need it |
| `mode` | `"0666"` | `unix` only. The socket file belongs to the service `user`; a stale file is replaced |

Replicas share their service's sockets, as does any service that declares the same `listen`. `ctl reload`
keeps a socket open while some service still declares its `listen`, and closes the rest. Changes to
`reuseport`, `mode` or the service `user` apply to the open socket, so queued connections are not lost; the
exception is turning `reuseport` off on a TCP port, which Linux only enforces once the port has been closed
(restart the container). The implicit main service (the container `CMD`) has no sockets.

A `tcp` probe against one of these sockets always passes, because the kernel accepts the connection
for the service. Use an `http` or `exec` probe for `ready` and `live`.

#### Caddy

Caddy 2.9 and later accept passed sockets as the network addresses `fd/N` (stream) and `fdgram/N`
(datagram), where `N` is the socket's fd: 3 for the first in the list. Earlier versions fail with
`unknown network fd`. Give HTTP/3 its own `udp` socket and split the protocols, or Caddy tries to run
HTTP/3 on the TCP fd and fails with `network 'fd' cannot handle HTTP/3 connections`. With the three
sockets `http`, `https`, `h3`, in that order:

```
http://:80 {
	bind fd/3
}

example.com {
	bind fd/4 {
		protocols h1 h2
	}
	bind fdgram/5 {
		protocols h3
	}
}
```

In JSON config (embedded Caddy) the same is `"listen": ["fd/4", "fdgram/5"]` with
`"listen_protocols": [["h1", "h2"], ["h3"]]` on the server. Tested with 2.9.1, 2.10.0, 2.10.2 and 2.11.9;
see [examples/caddy-scratch](../examples/caddy-scratch). Caddy 2.12 adds `{systemd.listen.<name>}`, which
reads `LISTEN_FDNAMES` so you can write `bind fd/{systemd.listen.https}` instead of the number.

Set Caddy's `grace_period` (e.g. `3s`): with its default unlimited grace period, a client that has used
HTTP/3 keeps Caddy from exiting on `SIGTERM` until `stop_timeout` runs out (seen with Caddy 2.11.9, with
or without passed sockets). New connections still wait in the socket queue meanwhile.

Official Caddy images before 2.11 give the binary the file capability `cap_net_bind_service=ep`. With
`caps: []` the kernel then refuses to run it (`ct setpriv: operation not permitted`). Keep
`caps: [NET_BIND_SERVICE]` or remove the file capability (`setcap -r`) for those versions.

### Files

| Key | Default | Description |
| --- | --- | --- |
| `watch` | | paths or globs; when one changes, ct applies `on_change`. Polled every 2 s, which also catches atomic renames, symlink swaps (Kubernetes ConfigMaps) and bind mounts. A burst of changes triggers one action |
| `on_change` | `restart` | `restart` or a signal name, e.g. `SIGHUP` to make the service reload |
| `logs` | | globs of log files to follow; their new lines go to stdout as the service's output. Files present at start are followed from their end, new files from their beginning |

`restart`, `restart_delay`, `restart_limit`, `restart_mode`, `ready`, `live`, `replicas`, `pre_stop` and `watch` are only valid for `longrun` services; `timeout`, for `oneshot` and `cron`.

## Probes

A probe has exactly one of:

| Kind | Passes when |
| --- | --- |
| `tcp: host:port` | a connection opens |
| `http: http://host[:port]/path` | the response status is below 400 (HTTP/1.0, no redirects) |
| `file: /path` | the file exists |
| `exec: [cmd, args]` | the command exits 0; it runs with the service's user and environment |
| `notify: true` | `ready` only: the service sends `READY=1` to `$NOTIFY_SOCKET`, systemd's `sd_notify` protocol |

```yaml
ready: {http: "http://127.0.0.1:8080/health", timeout: 30s}              # timeout: total wait
live:  {exec: [pg_isready, -q], interval: 10s, timeout: 5s, failures: 3}  # timeout: per check
```

| Field | `ready` | `live` |
| --- | --- | --- |
| `timeout` | total time to become ready (default 30 s); checks run every 250 ms | limit of each check (default 5 s) |
| `interval` | n/a | time between checks (default 10 s) |
| `failures` | n/a | consecutive failures before a restart (default 3) |

`notify` suits services with nothing to probe, such as queue workers, and those that share a port with another
instance. The program must support it (`Type=notify` in its systemd unit is a good sign). Each instance gets its
own socket, next to the control socket; messages other than `READY=1` are ignored.

`ready` runs again after every restart, and `health` reports the service as not ready until it passes.
If a service never becomes ready on its first start, it shows as `failed`; its dependents (main depends on
every service) cannot start, and the container exits with code 1. A `critical` service makes it exit at once.

## Lifecycle

**longrun** services run until they exit, then follow `restart`. When a service's process exits, whatever it
left in its process group is killed, so a restart never competes with stray workers.

**oneshot** services run to completion once, before their dependents. A failure on the first run stops the
container with the task's exit code. `ctl start` runs a finished oneshot again.

**cron** services run at each activation of `schedule`. A run still going when the next activation comes makes
that activation skip, so give jobs that may hang a `timeout`. `ctl start` runs the job now.

**main** is the container `CMD`, if any. It depends on every other service, keeps ct's stdin and process
group (so `docker run -it` works) and is `critical`: the container exits with its exit code. Signals that do
not stop the container (`SIGHUP`, `SIGUSR1`, `SIGUSR2`, `SIGWINCH`) are forwarded to it, or to every service
when there is no main.

Without main, the container keeps running while any non-cron service is running (or waiting to), and exits
with the code of the last service that exited. Cron jobs alone keep it running until it is stopped.

**Shutdown.** `SIGTERM`, `SIGINT` or `SIGQUIT` (also during init hooks), main exiting, a critical service
ending, or a failed oneshot stop every service: `pre_stop`, then `stop_signal`, then `SIGKILL` after
`stop_timeout`. A service stops once everything that depends on it has stopped; independent services stop in
parallel. Pending [event hooks](extending.md#events) finish, for at most `shutdown_timeout`. As PID 1, ct finally sends `SIGTERM` and, after 2 s, `SIGKILL` to any process left. Then the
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
| `PUID`, `PGID` | renumber user and group `app` in `/etc/passwd` and `/etc/group` and chown its home (not recursively). Needs ct to run as root and a writable `/etc`; ignored with a warning otherwise |
| `UMASK` | octal umask (e.g. `022`) for ct and everything it starts |
| `FILE__NAME=/path` | sets `NAME` to the file's contents (linuxserver.io convention) |
| `NAME_FILE=/run/secrets/…` | the same, with the convention of official images (postgres, mariadb…). Only paths under `/run/secrets/` count, so variables like `SSL_CERT_FILE` keep their meaning |
| `CT_DISABLE` | comma-separated services not to start, e.g. `worker,backup` |
| `TZ` | time zone; all images ship tzdata, and cron schedules use it |
| `CT_DIR` | configuration directory (default `/etc/ct`) |
| `CT_SOCKET` | control socket (default `/run/ct.sock`, or `/tmp/ct.sock` when `/run` is not writable) |

ct sets `CT_INSTANCE` for replicas, `CT_PHASE` and `CT_EXIT_CODE` for hooks, the variables of
[event hooks](extending.md#events), and `CT_ACTIVE` so that a nested `ct cmd` only execs `cmd`.

## Logs

- **text:** ct's own messages are `ct: …`; service output is `[name] line`, or the bare line with
  `log_prefix: false`. Main writes straight to the container output, so TTYs work.
- **json:** one object per line, `{"time","level","source","msg"}`, with `level` `info` (stdout) or `error`
  (stderr). Main and hooks are wrapped too, except an interactive main (`docker run -t`).

Lines longer than 64 KiB are split. ct keeps the last 500 lines of each service in memory for
[`ctl logs`](commands.md#ctl).
