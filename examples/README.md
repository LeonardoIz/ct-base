# Examples

| Example | Shows |
| --- | --- |
| [`nginx-php`](nginx-php) | two cooperating services in one container: php-fpm, then nginx, with templates and log files |
| [`worker-stack`](worker-stack) | no `CMD`: a migration waiting for another container, worker replicas, a cron job, secrets, JSON logs, a finish hook |
| [`caddy-scratch`](caddy-scratch) | one hardened service on scratch: non-root without capabilities, on ports 80/443 (with HTTP/3) that ct opens and keeps open across restarts |
| [`tini`](tini) | no configuration: ct as a plain init for the `CMD` |
| [`web`](web/services.d) | service files for a typical web app: migration, hardened web service, workers, nightly cron |
| [`mod`](mod) | a mod: a scratch image adding a service and an init hook to any ct-base image |
| [`module/hello`](module/hello) | a compiled module adding a subcommand and an init hook |
| [`module/ct-hello`](module/ct-hello) | a ct build with the hello module |
| [`module/ct-https`](module/ct-https) | a ct build with `https://` probes |

## Features by example

| Feature | Examples |
| --- | --- |
| `depends`, `ready` probes (tcp, http, exec) | nginx-php, caddy-scratch, web |
| `live` probes | nginx-php, caddy-scratch, worker-stack, web |
| `restart`, `restart_limit`, `critical` | nginx-php, caddy-scratch, worker-stack |
| `stop_signal`, `pre_stop` | nginx-php, worker-stack, web |
| `type: oneshot`, `type: cron` | worker-stack, web |
| `replicas`, `enabled: ${VAR:-…}` | worker-stack, web |
| `wait` for another container | worker-stack, web |
| `dirs`, `templates` | nginx-php, caddy-scratch, web |
| `watch` / `on_change`, `logs` | caddy-scratch, nginx-php, web |
| `user`, `caps`, `no_new_privs`, `rlimits` | caddy-scratch, web |
| `sockets`, `restart_delay` | caddy-scratch |
| `NAME_FILE` secrets, `log_format: json`, finish hooks | worker-stack |
| `PUID`/`PGID`, `TZ` | nginx-php, worker-stack |
| `ct check` at build time | nginx-php, worker-stack, caddy-scratch |
| init hooks, mods | mod |
| compiled modules, `https://` probes | module |

The service files are validated by the test suite (`internal/config`), and the modules are built by it.
Each runnable example has a README with what to try.
