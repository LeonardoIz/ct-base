# caddy on scratch

One hardened service in a scratch image: caddy runs as `nonroot` with only `NET_BIND_SERVICE`, so it can
listen on port 80 without root.

```sh
docker compose up --build -d
curl localhost:8080
echo '# touched' >> rootfs/etc/caddy/Caddyfile     # ct-init restarts caddy within ~2 s
docker compose exec caddy ct-init ctl logs caddy
```

There is no shell in the image; `ct-init` provides `health`, `ctl` and `run`.

| Feature | Where |
| --- | --- |
| hardening (`user`, `caps`, `no_new_privs`, `rlimits`) | `caddy.yaml` |
| directories created and owned by the service user (`dirs`) | `caddy.yaml` |
| readiness and liveness probes, `restart_limit`, `critical` | `caddy.yaml` |
| restarting on a config change (`watch`, `on_change`) | `caddy.yaml`, `compose.yaml` |
| a scratch image with a binary copied from another image | `Dockerfile` |
