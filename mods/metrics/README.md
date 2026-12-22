# ct-mod-metrics

Metrics of every service in the container: health, restarts, failures, the last good run of each cron job, CPU and
memory. For any ct-base image (ct 0.6 or later), including scratch and distroless.

- **To be scraped**, in the Prometheus and OpenMetrics formats: Prometheus, VictoriaMetrics, Grafana Alloy, Telegraf…
- **Pushed** with OTLP over HTTP: OpenTelemetry collectors, and services that accept OTLP directly.

```dockerfile
FROM ghcr.io/leonardoiz/ct-base:0.6-alpine
COPY --from=ghcr.io/leonardoiz/ct-mod-metrics:1 / /
```

```yaml
# prometheus.yml
scrape_configs:
  - job_name: myapp
    static_configs: [{targets: ["myapp:9465"]}]
```

It needs no settings: `http://<container>:9465/metrics` answers as soon as the container is up. Do not publish that
port to the internet, or set `METRICS_TOKEN`. To push instead, or as well:

```yaml
# compose.yaml
environment:
  METRICS_NAME: myapp
  METRICS_OTLP_ENDPOINT: http://collector:4318
```

For Prometheus' own OTLP receiver (`--web.enable-otlp-receiver`) the endpoint is `http://prometheus:9090/api/v1/otlp`.

## Metrics

All have the label `service`. OTLP names use dots and carry the unit apart (`ct.service.cpu`, `s`); Prometheus turns
them into the names below, so queries and dashboards work either way.

| Metric | Type | Description |
| --- | --- | --- |
| `ct_service_healthy` | gauge | 1 if ct considers it healthy; also has the label `type` |
| `ct_service_state` | gauge | 1 for the current [state](../../docs/configuration.md#states) in the label `state`, 0 for the others |
| `ct_service_starts_total` | counter | times it was started |
| `ct_service_failures_total` | counter | times it ended with an error or failed its `live` probe, not counting stops and restarts on request |
| `ct_service_last_exit_code` | gauge | exit code of the last run that ended |
| `ct_service_last_start_timestamp_seconds` | gauge | when it last started |
| `ct_service_last_finish_timestamp_seconds` | gauge | when it last ended |
| `ct_service_last_success_timestamp_seconds` | gauge | when it last ended with code 0 |
| `ct_service_cpu_seconds_total` | counter | CPU time of its processes |
| `ct_service_memory_bytes` | gauge | resident memory of its processes; memory they share counts in each |
| `ct_service_processes` | gauge | number of processes |

A metric without a value yet, such as the last success of a job that has not run, is left out. Everything starts from
zero with a new container. Useful alerts:

```yaml
- alert: ServiceUnhealthy
  expr: ct_service_healthy == 0
  for: 5m
- alert: BackupTooOld      # no good run for two days
  expr: time() - ct_service_last_success_timestamp_seconds{service="backup"} > 2 * 86400
- alert: CrashLoop
  expr: increase(ct_service_failures_total[15m]) > 3
```

## Settings

| Variable | Default | Description |
| --- | --- | --- |
| `METRICS_LISTEN` | `:9465` | address to serve `/metrics` on, or `off` to only push |
| `METRICS_TOKEN` | | require `Authorization: Bearer <token>`. Or `METRICS_TOKEN_FILE=/run/secrets/…` |
| `METRICS_OTLP_ENDPOINT` | | base URL to push to; `/v1/metrics` is added, as with `OTEL_EXPORTER_OTLP_ENDPOINT` |
| `METRICS_OTLP_HEADERS` | | headers for it, e.g. `Authorization=Basic%20…,X-Scope-OrgID=1` (values percent-encoded, as in `OTEL_EXPORTER_OTLP_HEADERS`). Or `METRICS_OTLP_HEADERS_FILE=/run/secrets/…` |
| `METRICS_OTLP_INTERVAL` | `60s` | time between pushes |
| `METRICS_NAME` | host name | `service.name` of what is pushed; becomes the label `job` in Prometheus |
| `METRICS_ENABLED` | `true` | `false` turns the mod off |

OTLP uses HTTP with the JSON encoding (port 4318 in most collectors), not gRPC (4317).

It adds one service, `metrics`, that runs as root, because only root can ask ct for the state of the services, but
without capabilities. Containers run with `--user` are not supported. Other services do not receive
`METRICS_TOKEN` or `METRICS_OTLP_HEADERS`. The mod adds about 7 MB to the image.

## Use

```sh
docker exec app ct-metrics print
```
