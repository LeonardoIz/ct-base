# Extending ct

From lightest to heaviest: hooks for one-off scripts, mods to share services between images, and compiled
modules for anything that must live inside the binary.

## Hooks

Executables in `/etc/ct/hooks/<phase>.d/` run in lexical order, as ct's user, with `CT_PHASE`
set. Their output goes to the container logs.

| Phase | When | On failure |
| --- | --- | --- |
| `init.d` | after `PUID`/`PGID`/`UMASK`/secrets, before any service | startup aborts with the hook's exit code |
| `event.d` | when a service fails or recovers, see [Events](#events) | logged; each hook is limited to `shutdown_timeout` |
| `finish.d` | after every service stopped; `CT_EXIT_CODE` holds the container's exit code | logged; each hook is limited to `shutdown_timeout` |

`SIGTERM`, `SIGINT` or `SIGQUIT` during an init hook stop it and the container (`docker stop` never hangs on a
stuck hook). Non-executable files are skipped with a warning, and `ct check` reports them as errors.

Prefer service keys (`dirs`, `templates`, `wait`, oneshot services) to hooks when they fit: they are declarative,
validated and per service.

### Events

Hooks in `event.d` run on these events, one event at a time and without holding up the services:

| `CT_EVENT` | When |
| --- | --- |
| `restarting` | a service exited and is going to be restarted |
| `unhealthy` | a service failed its `live` probe and is being restarted, or is not ready after a restart |
| `failed` | a service exited with an error for good, hit `restart_limit`, did not become ready on its first start, or could not be prepared; or a oneshot or cron run failed; or an [overlapping restart](configuration.md#overlapping-restarts) failed and the old instance stays (each time, and without a later `recovered`) |
| `recovered` | after one of the above, the service has been running for 10 s (and passed a `live` check, if it has one), or the oneshot or cron run succeeded |

`CT_SERVICE` is the service, `CT_EXIT_CODE` its exit code (empty if there is none) and `CT_MESSAGE` a short
description. Hooks see the whole container environment, secrets included.

```sh
#!/bin/sh
# hooks/event.d/50-ntfy
exec wget -qO- --header "Title: $HOSTNAME: $CT_SERVICE $CT_EVENT" --post-data "$CT_MESSAGE" "$NTFY_URL"
```

Until a service recovers, only a worse event is sent: a crash loop sends one `restarting` and, if ct gives up, one
`failed`. `ctl stop`, `ctl restart` and a normal shutdown send nothing. If a failure stops the container, its hooks
finish first, within `shutdown_timeout`.

## Mods

Ready to use: [backup](../mods/backup) (restic), [metrics](../mods/metrics) (Prometheus, OpenTelemetry), [notify](../mods/notify) (ntfy, Discord, Telegram, webhook),
[tailscale](../mods/tailscale) and [tunnel](../mods/tunnel) (Cloudflare Tunnel). To write your own:

A mod is a `FROM scratch` image holding files for `/etc/ct/` (services, hooks, templates) and any binaries
they need. It is added at build time, so nothing is downloaded when the container starts:

```dockerfile
FROM ghcr.io/leonardoiz/ct-base:0.6-alpine
COPY --from=ghcr.io/you/mod-something:1 / /
```

Files with the same path overwrite each other when two mods are copied, so name service files and hooks after
the mod (`services.d/<mod>.yaml`, `hooks/init.d/50-<mod>`). Two files declaring the same `name:` are a
configuration error. Example: [`examples/mod`](../examples/mod).

Make a mod's settings [variables](configuration.md#variables) with defaults. Its users can change anything else with an
[override](configuration.md#overrides-servicesdnamedyaml).

## Compiled modules

For features that must run inside ct, write a Go package that registers them from `init()`:

| Function | Adds |
| --- | --- |
| `ct.RegisterCommand(name, usage, fn)` | a subcommand, `ct <name> args…` |
| `ct.RegisterHook("init"\|"finish", fn)` | a hook that runs before the hook files of that phase; an init error aborts startup |
| `ct.RegisterProbeScheme(scheme, defaultPort, dial)` | a URL scheme for http probes and `wait` targets |

Then build ct with a `main.go` that imports it:

```go
package main

import (
	"github.com/LeonardoIz/ct-base/ct"
	_ "example.com/your/module"
)

func main() { ct.Main() }
```

```dockerfile
FROM golang:1.27-alpine AS ct
WORKDIR /src
COPY main.go .
RUN go mod init ct-custom \
 && go get github.com/LeonardoIz/ct-base@v0.6.0 example.com/your/module \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /ct .

FROM ghcr.io/leonardoiz/ct-base:0.6-alpine
COPY --from=ct /ct /usr/bin/ct
```

Examples: [`examples/module`](../examples/module).

## HTTPS probes

[`modules/https`](../modules/https) adds `https://` to http probes and `wait`. It is not in the base binary
because `crypto/tls` adds about 2 MB. Build it as above with `_ "github.com/LeonardoIz/ct-base/modules/https"`,
or start from [`examples/module/ct-https`](../examples/module/ct-https).

The certificate is not verified: a probe checks that the service answers, and local probes usually reach
`127.0.0.1` or a self-signed certificate. Without the module, `ct check` and `ct wait` reject
`https://` targets with a clear error.
