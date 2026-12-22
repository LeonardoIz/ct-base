# caddy on scratch

One hardened service in a scratch image: caddy runs as `nonroot` with no capabilities. ct opens ports 80
and 443 (TCP, and UDP for HTTP/3) and passes them in, so they stay open while caddy restarts. A new caddy takes over
from the old one only once it is ready: a broken Caddyfile does not take the site down.

```sh
docker compose up --build -d
curl localhost:8080
curl -k https://localhost:8443
echo '# touched' >> rootfs/etc/caddy/Caddyfile     # ct restarts caddy within ~2 s
docker compose exec caddy ct ctl logs caddy
```

There is no shell in the image; `ct` provides `health`, `ctl` and `run`.

| Feature | Where |
| --- | --- |
| hardening (`user`, `caps`, `no_new_privs`, `rlimits`) | `caddy.yaml` |
| sockets passed to caddy (`sockets`, `bind fd/N`), fast first restart (`restart_delay`) | `caddy.yaml`, `Caddyfile` |
| directories created and owned by the service user (`dirs`) | `caddy.yaml` |
| readiness and liveness probes, `restart_limit`, `critical` | `caddy.yaml` |
| overlapping restarts (`restart_mode`, `ready: {notify: true}`) | `caddy.yaml` |
| restarting on a config change (`watch`, `on_change`) | `caddy.yaml`, `compose.yaml` |
| a scratch image with a binary copied from another image | `Dockerfile` |
