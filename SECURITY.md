# Security

## Reporting a vulnerability

Please report vulnerabilities privately through
[GitHub security advisories](https://github.com/LeonardoIz/ct-base/security/advisories/new), not in public
issues. Expect an answer within a week.

## Security model

- **Control socket.** `ctl` commands can stop, restart and signal services. The socket is created with mode
  0600, so only ct's own user (usually root) can use it. Anyone who can `docker exec` into the container
  already has that power.
- **Privileges.** ct usually runs as root so it can prepare files and then run each service with `user`,
  `caps`, `no_new_privs` and `rlimits`. Capabilities are dropped from the bounding set before switching user,
  and the kept ones are raised as ambient capabilities only. Services without hardening keys inherit the
  container's capabilities when they run as root.
- **Files.** `dirs` and `templates` run as root. A `dirs` path that is a symlink is refused, so a service
  cannot redirect root's chmod/chown, and `recursive: true` changes symlinks themselves, never their targets.
  Rendered templates are written to a temporary file in the destination directory and renamed into place, so
  a service never reads a partial file. Use `mode: "0600"` for templates that contain secrets.
- **Secrets.** `FILE__NAME` and `NAME_FILE` read files once at startup and pass the values to services as
  environment variables, which any process of the same user can read in `/proc/<pid>/environ`. `secrets` keeps a
  variable from the services that do not list it, which protects it from services running as other users, not
  from root or from services that share a user.
- **Probes and `pre_stop`** run with the same user, environment and hardening as their service.
- **HTTPS probes** (optional module) do not verify certificates; they check availability, not identity.
- **Rootless containers.** When `/run` is not writable the socket goes to `/tmp/ct.sock`; set
  `CT_SOCKET` to a private directory if other users share the container's `/tmp`.
- **Supply chain.** Base images and CI actions are pinned by digest; images ship an SBOM and provenance and are
  scanned with Grype on every build. The latest releases are scanned again every week, and fixable high or
  critical vulnerabilities are listed in an issue.
