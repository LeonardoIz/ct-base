# ct-mod-tailscale

Joins a container to your [Tailscale](https://tailscale.com) network, so your devices reach the app without opening
ports. For any ct-base image (ct 0.5.1 or later), including scratch and distroless. To publish a website to everyone
with your own domain, see [ct-mod-tunnel](../tunnel).

```dockerfile
FROM ghcr.io/leonardoiz/ct-base:0.5-alpine
COPY --from=ghcr.io/leonardoiz/ct-mod-tailscale:1 / /
```

```yaml
# compose.yaml
environment:
  TS_HOSTNAME: myapp
  TS_AUTHKEY_FILE: /run/secrets/ts_authkey
  TS_SERVE_PORT: 8080
volumes:
  - tailscale:/var/lib/tailscale
```

The app is then at `https://myapp.<your tailnet>.ts.net`, and also at `http://myapp:8080`.

**Keep `/var/lib/tailscale` on a volume.** It holds the identity of the node. Without it every new container is
another device in your tailnet, and needs a key that still works. Do not share the volume between containers.

It adds one service, `tailscale`, which runs as `nobody`, without capabilities or `/dev/net/tun`. The app does not
wait for it: if Tailscale cannot be reached, the container starts and stays healthy. After about two minutes without
a connection ct restarts it and sends an `unhealthy` [event](../../docs/extending.md#events). The mod adds about
48 MB to the image.

## Who can reach what

In this mode (userspace networking) every TCP port that listens in the container is reachable from your tailnet,
**including those that only listen on `127.0.0.1`**. Limit it with the access rules of your tailnet, for example by
giving the node a tag.

## Settings

| Variable | Default | Description |
| --- | --- | --- |
| `TS_HOSTNAME` | required | name of the container in the tailnet |
| `TS_AUTHKEY` | required | [auth key](https://tailscale.com/kb/1085/auth-keys), or `TS_AUTHKEY_FILE=/run/secrets/…`. Only used to log in the first time or when the node's own key has expired, so a one-time key is enough. Set it empty to log in with the link in the logs |
| `TS_SERVE_PORT` | | local HTTP port to publish with HTTPS. HTTPS certificates have to be enabled in your tailnet; if not, the logs show a link to do it |
| `TS_FUNNEL` | `false` | `true` also publishes `TS_SERVE_PORT` **to the internet** with [Funnel](https://tailscale.com/kb/1223/funnel) |
| `TS_PROXY` | | address for a local SOCKS5 and HTTP proxy, e.g. `localhost:1055`. The app needs it to connect *to* other devices of the tailnet |
| `TS_EXTRA_ARGS` | | more options for `tailscale up`, separated by spaces, e.g. `--advertise-tags=tag:apps` or `--login-server=…` for Headscale |
| `TS_ENABLED` | `true` | `false` turns the mod off; its variables are then not required |

Node keys expire after 180 days by default. Disable expiry for the node in the admin console, or use a tag, so the
container does not have to log in again. `tailscaled` sends its own logs to Tailscale; `TS_NO_LOGS_NO_SUPPORT=true`
turns that off.

Only the `tailscale` service (and main) receives the key. Anything else can be changed with an
[override](../../docs/configuration.md#overrides-servicesdnamedyaml) in `services.d/tailscale.d/`. The container has to
start as root (the default), so that ct can prepare the directories; containers run with `--user` are not supported.

## Use

```sh
docker exec app tailscale status
docker exec app tailscale serve status
```
