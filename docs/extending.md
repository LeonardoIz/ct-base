# Extending ct-init

From lightest to heaviest: hooks for one-off scripts, mods to share services between images, and compiled
modules for anything that must live inside the binary.

## Hooks

Executables in `/etc/ct-init/hooks/<phase>.d/` run in lexical order, as ct-init's user, with `CT_INIT_PHASE`
set. Their output goes to the container logs.

| Phase | When | On failure |
| --- | --- | --- |
| `init.d` | after `PUID`/`PGID`/`UMASK`/secrets, before any service | startup aborts with the hook's exit code |
| `finish.d` | after every service stopped; `CT_INIT_EXIT_CODE` holds the container's exit code | logged; each hook is limited to `shutdown_timeout` |

`SIGTERM`, `SIGINT` or `SIGQUIT` during an init hook stop it and the container (`docker stop` never hangs on a
stuck hook). Non-executable files are skipped with a warning, and `ct-init check` reports them as errors.

Prefer service keys (`dirs`, `templates`, `wait`, oneshot services) to hooks when they fit: they are declarative,
validated and per service.

## Mods

A mod is a `FROM scratch` image holding files for `/etc/ct-init/` (services, hooks, templates) and any binaries
they need. It is added at build time, so nothing is downloaded when the container starts:

```dockerfile
FROM ghcr.io/leonardoiz/ct-base-alpine:0.1
COPY --from=ghcr.io/you/mod-something:1 / /
```

Files with the same path overwrite each other when two mods are copied, so name service files and hooks after
the mod (`services.d/<mod>.yaml`, `hooks/init.d/50-<mod>`). Two files declaring the same `name:` are a
configuration error. Example: [`examples/mod`](../examples/mod).

## Compiled modules

For features that must run inside ct-init, write a Go package that registers them from `init()`:

| Function | Adds |
| --- | --- |
| `ctinit.RegisterCommand(name, usage, fn)` | a subcommand, `ct-init <name> args…` |
| `ctinit.RegisterHook("init"\|"finish", fn)` | a hook that runs before the hook files of that phase; an init error aborts startup |
| `ctinit.RegisterProbeScheme(scheme, defaultPort, dial)` | a URL scheme for http probes and `wait` targets |

Then build ct-init with a `main.go` that imports it:

```go
package main

import (
	"github.com/LeonardoIz/ct-base/ctinit"
	_ "example.com/your/module"
)

func main() { ctinit.Main() }
```

```dockerfile
FROM golang:1.27-alpine AS ct-init
WORKDIR /src
COPY main.go .
RUN go mod init ct-init-custom \
 && go get github.com/LeonardoIz/ct-base@v0.1.0 example.com/your/module \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /ct-init .

FROM ghcr.io/leonardoiz/ct-base-alpine:0.1
COPY --from=ct-init /ct-init /usr/bin/ct-init
```

Examples: [`examples/module`](../examples/module).

## HTTPS probes

[`modules/https`](../modules/https) adds `https://` to http probes and `wait`. It is not in the base binary
because `crypto/tls` adds about 2 MB. Build it as above with `_ "github.com/LeonardoIz/ct-base/modules/https"`,
or start from [`examples/module/ct-init-https`](../examples/module/ct-init-https).

The certificate is not verified: a probe checks that the service answers, and local probes usually reach
`127.0.0.1` or a self-signed certificate. Without the module, `ct-init check` and `ct-init wait` reject
`https://` targets with a clear error.
