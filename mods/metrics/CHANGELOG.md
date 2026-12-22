# Changelog of ct-mod-metrics

## [1.0.0] - 2026-12-22

First release.

- State, restarts, failures, last runs, CPU and memory of every service, in the Prometheus and OpenMetrics formats on
  `/metrics` and pushed with OTLP over HTTP. Works on every ct-base variant, with ct 0.6 or later.
