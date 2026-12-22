# ct-mod-notify

Sends a message when a service fails, restarts, is unhealthy or recovers, to ntfy, Discord, Telegram or any
webhook. For any ct-base image (ct 0.5.1 or later), including scratch and distroless.

```dockerfile
FROM ghcr.io/leonardoiz/ct-base:0.5-alpine
COPY --from=ghcr.io/leonardoiz/ct-mod-notify:1 / /
```

```yaml
# compose.yaml
environment:
  NOTIFY_NAME: myapp
  NOTIFY_URL_FILE: /run/secrets/notify_url
```

> 🔴 myapp: backup failed: run failed with code 1
>
> 🟢 myapp: backup recovered: run done

It sends ct's [events](../../docs/extending.md#events), which do not repeat while a problem lasts. The settings are
checked when the container starts, so a mistake stops it instead of going unnoticed. Send a test message with:

```sh
docker exec app ct-notify test
```

It runs inside the container, so it cannot tell you that the server is off, the network is down or the container
was killed. Use an external monitor for that. The mod adds about 6 MB to the image.

## Settings

| Variable | Default | Description |
| --- | --- | --- |
| `NOTIFY_URL` | required | where to send, see below; several, separated by spaces. Or `NOTIFY_URL_FILE=/run/secrets/…` |
| `NOTIFY_NAME` | host name | name of this container in the messages |
| `NOTIFY_EVENTS` | `failed unhealthy restarting recovered` | events to send. Without `restarting` you will not hear of a service that crashes forever, unless it has a `restart_limit` |
| `NOTIFY_ENABLED` | `true` | `false` turns the mod off; `NOTIFY_URL` is then not required |

| To | `NOTIFY_URL` |
| --- | --- |
| ntfy | `ntfy://ntfy.sh/TOPIC`, `ntfy://TOKEN@host/TOPIC` or `ntfy://USER:PASSWORD@host/TOPIC`; `ntfy+http://` without TLS |
| Discord | the webhook URL as Discord gives it: `https://discord.com/api/webhooks/…` |
| Telegram | `telegram://BOT_TOKEN@CHAT_ID`, e.g. `telegram://123456:ABC-DEF@987654`; group ids are negative; for a public channel, its name without `@` |
| Webhook | any other `https://` or `http://` URL |

ntfy is tested against a real server. Discord and Telegram have not been tried with real accounts yet, only their
requests are tested, so send a test message first.

Other services do not receive `NOTIFY_URL`, except main (the container `CMD`).

A webhook gets a `POST` with this JSON. Slack and Mattermost show `text`:

```json
{
  "name": "myapp", "event": "failed", "service": "backup", "exit_code": 1,
  "message": "run failed with code 1", "time": "2026-12-22T03:30:12Z",
  "text": "🔴 myapp: backup failed: run failed with code 1"
}
```

Failed deliveries are retried for up to 9 seconds and then logged. ct stops hooks after `shutdown_timeout` (10 s by
default), so do not set it much lower.
