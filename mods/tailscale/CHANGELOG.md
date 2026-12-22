# Changelog of ct-mod-tailscale

## [1.0.0] - 2026-12-22

First release.

- Joins the container to a tailnet with Tailscale 1.106.7, as an unprivileged user and without `/dev/net/tun`.
  Optionally publishes the app with HTTPS in the tailnet, or on the internet with Funnel. Works on every ct-base
  variant, with ct 0.5.1 or later.
