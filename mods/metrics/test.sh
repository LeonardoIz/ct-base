#!/usr/bin/env bash
# End-to-end test of ct-mod-metrics on one base image with a real Prometheus, which scrapes the
# container and also receives its OTLP metrics.
# usage: mods/metrics/test.sh VARIANT
source "$(dirname "$0")/../lib.sh" metrics "$1"
prometheus=prom/prometheus:v3.17.0@sha256:a6f2ddb4d32d78318cb4b13444db5bc15121785be19b74599ae1067a9a20761c
tmp=$(mktemp -d)
cleanup() {
  docker rm -fv "${boxes[@]}" >/dev/null 2>&1 || true
  docker network rm "$id" >/dev/null 2>&1 || true
  rm -r "$tmp"
}
trap cleanup EXIT
docker network create "$id" >/dev/null

cat >"$tmp/prometheus.yml" <<'Y'
global: {scrape_interval: 1s}
scrape_configs:
  - job_name: scraped
    authorization: {credentials: s3cret}
    static_configs: [{targets: ["app:9465"]}]
Y
# A job that fails until /tmp/fixed exists
cat >"$tmp/job.yaml" <<'Y'
type: cron
schedule: "@yearly"
exec: [ct, wait, -t, 100ms, "file:/tmp/fixed"]
Y
echo s3cret >"$tmp/token"
chmod -R a+rX "$tmp"
start "$id-prom" --network "$id" --network-alias prom -v "$tmp/prometheus.yml:/etc/prometheus/prometheus.yml:ro" \
  "$prometheus" --config.file=/etc/prometheus/prometheus.yml --web.enable-otlp-receiver
box=$id-app
start "$box" --network "$id" --network-alias app -e METRICS_NAME=pushed -e METRICS_TOKEN_FILE=/run/secrets/token \
  -e METRICS_OTLP_ENDPOINT=http://prom:9090/api/v1/otlp -e METRICS_OTLP_INTERVAL=1s -e METRICS_OTLP_HEADERS=X-Test=k3y \
  -v "$tmp/token:/run/secrets/token:ro" -v "$tmp/job.yaml:/etc/ct/services.d/job.yaml:ro" "$img" /test/busybox sleep 600
retry 50 docker exec "$box" ct health >/dev/null || fail "not healthy"

# value QUERY: of its only result, empty if there is none
value() { docker exec "$id-prom" promtool query instant -o json http://127.0.0.1:9090 "$1" | jq -r 'if length == 1 then .[0].value[1] else empty end'; }
is() { [ "$(value "$1")" = "$2" ]; }
for job in scraped pushed; do
  retry 100 is "ct_service_healthy{job=\"$job\",service=\"main\"}" 1 || fail "no metrics with job=$job"
  retry 25 is "ct_service_state{job=\"$job\",service=\"job\",state=\"scheduled\"}" 1 || fail "state, job=$job"
  retry 25 is "ct_service_memory_bytes{job=\"$job\",service=\"main\"} > bool 10000" 1 || fail "memory, job=$job"
  retry 25 is "ct_service_failures_total{job=\"$job\",service=\"job\"}" 0 || fail "failures before, job=$job"
done
docker exec "$box" ct ctl start job >/dev/null
for job in scraped pushed; do
  retry 50 is "ct_service_failures_total{job=\"$job\",service=\"job\"}" 1 || fail "failed run, job=$job"
  is "ct_service_last_success_timestamp_seconds{job=\"$job\",service=\"job\"}" "" || fail "success before any, job=$job"
done
docker cp -q "$tmp/token" "$box:/tmp/fixed"
docker exec "$box" ct ctl start job >/dev/null
for job in scraped pushed; do
  retry 50 is "time() - ct_service_last_success_timestamp_seconds{job=\"$job\",service=\"job\"} < bool 60" 1 || fail "successful run, job=$job"
done
# Both ways give the same names
names() { docker exec "$id-prom" promtool query instant -o json http://127.0.0.1:9090 "group by (__name__) ({job=\"$1\",__name__=~\"ct_.+\"})" | jq -r '.[].metric.__name__' | sort; }
[ "$(names scraped | wc -l)" = 11 ] || fail "scraped: $(names scraped)"
[ "$(names scraped)" = "$(names pushed)" ] || fail "different names: $(diff <(names scraped) <(names pushed))"

docker exec "$box" ct-metrics print >"$tmp/text"
lint=$(docker exec -i "$id-prom" promtool check metrics <"$tmp/text" 2>&1) || fail "promtool: $lint"
[ -z "$lint" ] || fail "promtool: $lint"

# Without the token, nothing; and the other services do not get the secrets
code=$(docker exec "$box" /test/busybox wget -qO- http://127.0.0.1:9465/metrics 2>&1) && fail "answers without a token"
grep -q 401 <<<"$code" || fail "without a token: $code"
[ "$(echo '${METRICS_TOKEN:-none} ${METRICS_OTLP_HEADERS:-none}' | docker exec -i "$box" ct run job -- ct tmpl)" = "none none" ] || fail "secrets reach other services"
ps=$(docker top "$box" -eo pid,args)
pid=$(awk '/ct-metrics run/{print $1; exit}' <<<"$ps")
docker run --rm --pid host --cap-drop ALL --entrypoint /test/busybox "$img" grep -E '^(CapEff|NoNewPrivs)' "/proc/$pid/status" | tr -d '\t\n' | grep -q 'CapEff:0000000000000000NoNewPrivs:1' || fail "has capabilities"

# Without settings it works too; a mistake is logged and the app goes on
start "$id-plain" "$img" /test/busybox sleep 600
retry 50 docker exec "$id-plain" /test/busybox wget -qO- http://127.0.0.1:9465/metrics >/dev/null 2>&1 || fail "without settings"
docker exec "$id-plain" ct-metrics check || fail "check"
start "$id-bad" -e METRICS_LISTEN=9465 "$img" /test/busybox sleep 600
retry 50 sh -c "docker logs $id-bad 2>&1 | grep -q 'METRICS_LISTEN must look like'" || fail "unclear error"
[ "$(field "$id-bad" main state)" = ready ] || fail "the app does not start with a bad setting"
docker run --rm -e METRICS_ENABLED=false "$img" ct wait -t 5s file:/etc/ct || fail "does not start when disabled"
echo "ok: metrics on $variant"
