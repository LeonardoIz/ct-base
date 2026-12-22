# Mods

Images that add a service to any [ct-base](../README.md) image with one `COPY`; see
[how mods work](../docs/extending.md#mods).

| Mod | Image | Adds |
| --- | --- | --- |
| [backup](backup) | `ghcr.io/leonardoiz/ct-mod-backup` | scheduled backups with restic |
| [metrics](metrics) | `ghcr.io/leonardoiz/ct-mod-metrics` | metrics of each service for Prometheus, OpenMetrics and OpenTelemetry (OTLP) |
| [notify](notify) | `ghcr.io/leonardoiz/ct-mod-notify` | messages when something fails or recovers: ntfy, Discord, Telegram, webhook |
| [tailscale](tailscale) | `ghcr.io/leonardoiz/ct-mod-tailscale` | access to the container from your Tailscale network |
| [tunnel](tunnel) | `ghcr.io/leonardoiz/ct-mod-tunnel` | a Cloudflare Tunnel, to publish the container without opening ports |

Each mod has its own versions and changelog. Tags: `1.2.3` (never replaced), `1.2`, `1`, `latest` and `edge` (the
latest commit on `main`), for amd64 and arm64, signed like the [base images](../docs/images.md#tags).

## Adding a mod

`mods/<name>/` holds a `Dockerfile` (built from the repository root, `FROM scratch`), `rootfs/`, `test.sh`,
`README.md` and `CHANGELOG.md`. `mods/<name>/test.sh VARIANT` builds everything and tests it on one base variant;
CI runs it on the four. Name every file after the mod, use variables with defaults for the settings, ship no
shell scripts (scratch and distroless have no shell), and include the licenses of third-party binaries.
Add it to the `arm64` job of `mods.yml`, to the default packages of `cleanup.yml` and to `dependabot.yml`.

To release, add the version to the mod's changelog and push a tag `mods/<name>/vX.Y.Z`.
