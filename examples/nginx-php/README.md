# nginx + php-fpm

Two cooperating services in one container: php-fpm, then nginx once php-fpm accepts connections.

```sh
docker compose up --build -d
curl -c /tmp/c -b /tmp/c localhost:8080     # Hello from php-fpm (uid 1000), visit 1
docker compose exec web ct-init ctl status
docker compose exec web ct-init ctl logs -f nginx
```

| Feature | Where |
| --- | --- |
| dependencies and readiness (`depends`, `ready: tcp/http`) | `nginx.yaml`, `php-fpm.yaml` |
| liveness probe, `restart: always`, graceful `stop_signal` | `nginx.yaml` |
| config templates (`templates`, `${PORT:-8080}`) | `nginx.yaml`, `default.conf.tmpl` |
| following log files (`logs`) | `nginx.yaml` |
| directories owned by the service user (`dirs`) | `php-fpm.yaml` |
| crash-loop protection (`restart_limit`) | `php-fpm.yaml` |
| `PUID`/`PGID`, `TZ`, `ct-init check` at build time | `compose.yaml`, `Dockerfile` |
