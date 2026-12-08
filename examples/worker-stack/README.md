# Worker stack

A database container and an app container without `CMD`: ct-init runs a migration once the database is
reachable, then three workers and a cron job. The database password comes from a Docker secret.

```sh
docker compose up --build -d
docker compose logs -f app                                   # JSON logs
docker compose exec app ct-init ctl status
docker compose exec app ct-init ctl start cleanup            # run the cron job now
docker compose exec app ct-init run worker-0 -- psql -c 'SELECT worker, count(*) FROM jobs GROUP BY 1'
docker compose stop app                                      # pre_stop, then the finish hook
```

`ct-init run` executes `psql` as the worker does: user `app`, `PGHOST`, and the password loaded from
`PGPASSWORD_FILE`.

| Feature | Where |
| --- | --- |
| waiting for another container (`wait`, `wait_timeout`) | `migrate.yaml` |
| oneshot tasks that gate dependents | `migrate.yaml` |
| replicas with `CT_INSTANCE`, toggled with `enabled: ${VAR:-default}` | `worker.yaml` |
| `restart_limit`, `pre_stop`, `exec` liveness probe | `worker.yaml` |
| cron jobs (`type: cron`, `schedule`, `$TZ`) | `cleanup.yaml` |
| secrets with the `NAME_FILE` convention | `compose.yaml` |
| JSON logs, `shutdown_timeout`, finish hooks | `ct-init.yaml`, `hooks/finish.d/10-report` |
| a container without `CMD`, `ct-init run` | `Dockerfile`, above |
