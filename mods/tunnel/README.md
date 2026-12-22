# ct-mod-tunnel

Publishes a container through a [Cloudflare Tunnel](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/),
without opening ports, for any ct-base image (ct 0.5 or later), including scratch and distroless.

```dockerfile
FROM ghcr.io/leonardoiz/ct-base:0.6-alpine
COPY --from=ghcr.io/leonardoiz/ct-mod-tunnel:1 / /
```

1. In the Cloudflare dashboard, create a tunnel and copy its token.
2. Add a public hostname to the tunnel that points to your app inside the container, e.g. `http://localhost:8080`.
3. Run the container with the token:

```yaml
# compose.yaml
environment:
  TUNNEL_TOKEN_FILE: /run/secrets/tunnel_token
```

It adds one service, `tunnel`, which runs `cloudflared` as `nobody`, without capabilities. Only it (and main)
receives the token. The app does not wait for the tunnel: if Cloudflare cannot be reached, the container starts and
stays healthy. After about two minutes without any connection ct restarts `cloudflared` and sends an `unhealthy`
[event](../../docs/extending.md#events). The mod adds about 40 MB to the image.

Anyone who knows the hostname can reach the app, so protect it with Cloudflare Access if it has no login.

## Settings

| Variable | Default | Description |
| --- | --- | --- |
| `TUNNEL_TOKEN` | required | the tunnel's token, or `TUNNEL_TOKEN_FILE=/run/secrets/…` |
| `TUNNEL_ENABLED` | `true` | `false` turns the mod off; the token is then not required |
| `TUNNEL_METRICS_PORT` | `20241` | local port for metrics and the liveness probe; change it if the app uses it |
| `TUNNEL_STOP_TIMEOUT` | `10s` | how long `cloudflared` may take to finish open requests when stopping |

`cloudflared` also reads its own `TUNNEL_*` variables, such as `TUNNEL_LOGLEVEL` or `TUNNEL_TRANSPORT_PROTOCOL`.
Anything else can be changed with an [override](../../docs/configuration.md#overrides-servicesdnamedyaml) in
`services.d/tunnel.d/`. If the whole container runs as non-root (`--user`), it needs one:

```yaml
user: null
caps: null
```
