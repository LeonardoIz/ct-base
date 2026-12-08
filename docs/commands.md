# Commands

```
ct-init [--] [cmd args...]               init and supervisor (the image ENTRYPOINT)
ct-init health                           exit 0 if every service is healthy
ct-init ctl <command>                    talk to the running ct-init
ct-init run <svc> [--] cmd args          run cmd with a service's user, env, dir and limits
ct-init check [cmd args...]              validate the configuration
ct-init wait [-t 30s] TARGET...          wait for tcp:host:port, http(s)://..., file:/path
ct-init tmpl [IN [OUT]]                  expand ${VAR} templates
ct-init setpriv [flags] -- cmd args      drop privileges and exec
ct-init --version | --help
```

A `CMD` that is named like a subcommand (`health`, `wait`…) needs `--` in front: `ct-init -- wait`.

## health

Exits 0 when every service is in a healthy [state](configuration.md#states), 1 otherwise (printing the
unhealthy ones). It is the `HEALTHCHECK` of every `ct-base-*` image.

## ctl

Talks to the running ct-init over its control socket (see `CT_INIT_SOCKET`). The socket is only accessible to
ct-init's own user (root in most containers). Exit code 0 on success, 1 on error.

| Command | Effect |
| --- | --- |
| `status` | one line per service: name, state, pid |
| `status --json` | `[{"name","type","state","healthy","pid","exit_code","runs"}]` |
| `logs <svc> [n]` | last `n` (default 100) lines of a service's output |
| `logs -f <svc> [n]` | the same, then follow new lines until interrupted |
| `start <svc>` | start a `down`, `exited` or `failed` service, run a finished oneshot again, or run a cron job now |
| `stop <svc>` | stop a longrun service until `ctl start`; this is not a failure, even for critical services. Also stops a service caught in a restart loop |
| `restart <svc>` | restart a running longrun service at once, or cut a restart backoff short |
| `signal <svc> <SIG>` | send a signal (`HUP`, `SIGUSR1`…) to the service's process group |
| `reload` | re-read `services.d` and apply the difference (see below) |

`ctl logs` covers every service except main, whose output goes straight to the container.

**reload** starts new services, stops removed ones and replaces changed ones; unchanged services keep running.
An invalid configuration is rejected without changing anything, and so is a reload while init hooks are still
running. It does not touch main or `ct-init.yaml`, and
running services that depend on a replaced one are not restarted (services still waiting for it wait for the
new instance). The reply lists what changed:

```
added: extra
changed: worker-0 worker-1
removed: old
```

## run

```sh
docker exec app ct-init run web -- /app/server migrate --dry-run
```

Runs a command exactly as service `web` would run: its user (and `HOME`/`USER`), environment, working
directory, capabilities, `no_new_privs` and rlimits. It also applies `FILE__*`/`*_FILE` secrets and `UMASK`,
which `docker exec` does not inherit from ct-init. The command replaces ct-init, so its exit code and signals
are the command's own.

Exit codes: 2 for usage errors or an unknown service, 127 if the command is not found, 126 if it cannot be
started, 1 for other errors.

## check

```dockerfile
RUN ["ct-init", "check", "/app/server", "--port", "80"]
```

Loads the configuration exactly as at startup (with the given command as main) and checks it: YAML and keys,
dependencies and cycles, probe and wait targets, users, executables on each service's `PATH` (`exec`, exec
probes, `pre_stop`), template sources, directory owners and hook permissions. Prints `ok: N services` and
exits 0, or prints the problems and exits 1.

## wait

```sh
ct-init wait -t 60s tcp:db:5432 http://auth:8080/health file:/run/ready
```

Waits until every target is reachable, in order, checking every 250 ms. Exits 0 when all are, 1 on timeout
(default 30 s) and 2 for bad arguments. For services, prefer the [`wait` key](configuration.md#dependencies-and-preparation).

## tmpl

```sh
ct-init tmpl /etc/nginx/nginx.conf.tmpl /etc/nginx/nginx.conf
echo 'listen ${PORT:-80};' | ct-init tmpl
```

Substitutes environment variables, only in their braced form, so `$host` in an nginx configuration stays as is:

| Syntax | Result |
| --- | --- |
| `${VAR}` | value of `VAR`; an error if unset |
| `${VAR:-default}` | `default` if `VAR` is unset or empty |
| `${VAR:?message}` | an error with `message` if `VAR` is unset or empty |
| `$${` | a literal `${` |

`-` (the default) means stdin or stdout. For services, prefer the
[`templates` key](configuration.md#dependencies-and-preparation).

## setpriv

```sh
ct-init setpriv --user app --caps NET_BIND_SERVICE --no-new-privs --rlimit nofile=4096 -- /app/server
```

| Flag | Effect |
| --- | --- |
| `--user U[:G]` | switch user and group (name or number) |
| `--caps CAP,...` | keep only these capabilities, as ambient too; empty drops all. Needs root |
| `--no-new-privs` | set `no_new_privs` |
| `--rlimit NAME=SOFT[:HARD]` | set a resource limit (`nofile`, `nproc`, `core`, `memlock`…); repeatable |

The supervisor uses it to start services that have `caps`, `no_new_privs` or `rlimits`. It replaces `gosu`
and `su-exec`. Exits 127 if the command is not found, 126 if privileges cannot be dropped, 2 for usage errors.
