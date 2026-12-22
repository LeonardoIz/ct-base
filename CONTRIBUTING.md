# Contributing

## Layout

| Path | Contents |
| --- | --- |
| `cmd/ct` | the binary's `main`, and end-to-end tests that run the real binary |
| `ct` | public package: entry point, subcommands, module registration API |
| `internal/supervisor` | PID 1, service lifecycle, probes, control socket, hooks, reload |
| `internal/config` | YAML loading, defaults and validation |
| `internal/priv` | privilege dropping (user, capabilities, `no_new_privs`, rlimits) |
| `internal/cron`, `internal/tmpl` | cron expressions, `${VAR}` templates |
| `modules/https` | optional module adding `https://` probes |
| `images/rootfs` | files shared by the scratch and distroless images |
| `test/e2e` | image tests: `testsvc` (a tiny workload, no shell needed) and `run.sh` |
| `mods` | published mods, each with its own image, version and tests (see [mods/README.md](mods/README.md)) |
| `examples` | example configurations, a mod and compiled modules |
| `docs` | user documentation |

## Development

Requirements: Go (see `go.mod`), Docker with buildx for image tests.

```sh
make test                  # go vet + unit and binary tests with the race detector
make e2e VARIANT=alpine    # build the e2e image for one variant and run test/e2e/run.sh
make e2e-all               # the same for scratch, distroless, alpine and debian
make build                 # static ct in dist/
```

- `cmd/ct` tests build the real binary and run it as a subreaper with `/bin/sh` workloads.
- `test/e2e/run.sh` runs a base image as a real container (PID 1, root, `PUID`/`PGID`, capabilities, secrets,
  rootless mode). It only needs `docker`.
- arm64 runs in CI under QEMU.

## Guidelines

- **Binary size matters.** Every image carries ct. Avoid `net/http`, `encoding/json`, `crypto/*` and
  heavy dependencies in the main binary; put optional features in a module (see `modules/https`).
- **One binary.** Each extra Go binary adds ~1.5 MB of runtime to every image, so utilities are subcommands.
- **Declarative and strict.** New configuration keys need validation in `internal/config`, a check in
  `ct check` when something can be verified at build time, and documentation in `docs/`.
- **Tests.** New behaviour needs a test: unit tests next to the code, a `cmd/ct` test for anything that
  involves processes or signals, and `test/e2e` for what only a real container shows (root, PID 1, caps).
- Code, comments, docs and commit messages are in English. Format with `gofmt`.

## CI

`.github/workflows/ci.yml` runs on every push and pull request:

1. `go vet`, `staticcheck` and `go test -race`.
2. For each image: the e2e test on amd64 and arm64, a Grype scan (fixable high/critical vulnerabilities fail
   the build), then a multi-arch push to GHCR with SBOM and provenance (not for pull requests).
3. Keyless cosign signatures (cosign 3, recorded in the public Rekor log).

Base images and actions are pinned by digest/SHA and updated by Dependabot.

Every Monday `scan.yml` scans the latest release of each image and keeps an issue labelled `vulnerabilities` with
what has a fix. Publish a patch version of the images it lists; the next scan closes it. To run the scan locally:
`.github/scan-published.sh` (needs `grype` and `jq`).

## Releases

Releases follow [semantic versioning](https://semver.org). To release, update `CHANGELOG.md` and push a tag
`vX.Y.Z`; CI publishes `ct:X.Y.Z`, `ct:X.Y` and `ct:latest`, and for each
variant `ct-base:X.Y.Z-<variant>`, `ct-base:X.Y-<variant>` and `ct-base:<variant>`.

- CI also creates the GitHub release, with that version's changelog section as its notes.
- Releases are immutable: CI refuses to publish an `X.Y.Z` that already exists. Never move or re-push a
  release tag; release a new patch version instead.
- Base image updates (Dependabot PRs) ship as a patch release, so users of `X.Y` and `latest` get them.
- In 0.x, a minor version may break compatibility; from 1.0 on, only a major version may. Every breaking
  change gets a migration note in the changelog.
- Only the latest minor version gets fixes.
- After each build, CI deletes the previous `edge` build. Release builds are kept forever.
