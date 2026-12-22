# ct-mod-backup

Scheduled, encrypted and deduplicated backups with [restic](https://restic.net), for any ct-base image
(ct 0.5 or later), including scratch and distroless.

```dockerfile
FROM ghcr.io/leonardoiz/ct-base:0.6-alpine
COPY --from=ghcr.io/leonardoiz/ct-mod-backup:1 / /
```

```yaml
# compose.yaml
environment:
  BACKUP_NAME: myapp
  RESTIC_REPOSITORY: s3:https://s3.example.com/backups
  RESTIC_PASSWORD_FILE: /run/secrets/restic_password
  AWS_ACCESS_KEY_ID: …
  AWS_SECRET_ACCESS_KEY_FILE: /run/secrets/s3_key
```

It adds two cron services: `backup` (create the repository if it does not exist, run `BACKUP_PRE`, back up, delete
old snapshots) and `backup-check` (verify the repository). A failed run sends a `failed`
[event](../../docs/extending.md#events). The mod adds about 36 MB to the image.

**Keep the password somewhere else too.** Without it, nobody can read the backups.

## Settings

| Variable | Default | Description |
| --- | --- | --- |
| `BACKUP_NAME` | required | name of this container in the repository. Must be unique there: retention deletes old snapshots by name |
| `RESTIC_REPOSITORY` | required | any [restic repository](https://restic.readthedocs.io/en/stable/030_preparing_a_new_repo.html): `s3:…`, `sftp:…`, `rest:…`, `b2:…`, `/path`… with the variables its backend needs |
| `RESTIC_PASSWORD` | required | encryption password, or `RESTIC_PASSWORD_FILE=/run/secrets/…` |
| `BACKUP_PATHS` | `/data` | what to back up, separated by `:` |
| `BACKUP_EXCLUDE` | | [patterns](https://restic.readthedocs.io/en/stable/040_backup.html#excluding-files) to skip, separated by `:` |
| `BACKUP_SCHEDULE` | `30 3 * * *` | when, in `$TZ` |
| `BACKUP_KEEP` | `daily=7 weekly=4 monthly=6` | snapshots to keep: `last`, `hourly`, `daily`, `weekly`, `monthly`, `yearly`; `all` deletes nothing |
| `BACKUP_PRE` | | command to run first, e.g. a database dump. If it fails, there is no backup and the run fails. It runs with `/bin/sh -c`, or split on spaces in images without a shell |
| `BACKUP_CHECK_SCHEDULE` | `30 5 * * 0` | when to verify the repository |
| `BACKUP_CHECK_SUBSET` | `5%` | how much of the data the check downloads and reads |
| `BACKUP_TIMEOUT` | `6h` | limit of each run |
| `BACKUP_ENABLED` | `true` | `false` turns the mod off; its variables are then not required |

Anything else can be changed with an [override](../../docs/configuration.md#overrides-servicesdnamedyaml) in
`services.d/backup.d/`. Only the two backup services (and main) receive `RESTIC_PASSWORD`. To also keep the
credentials of your storage from the other services, add an override for **both** `backup` and `backup-check`:

```yaml
secrets: [RESTIC_PASSWORD, AWS_SECRET_ACCESS_KEY]
```

`sftp:` needs an `ssh` client in the image. A repository in a local path must be on a volume, better on another disk.

## Databases

Copying the files of a running database can give a corrupt backup. Dump it first:

```yaml
BACKUP_PRE: sqlite3 /data/app.db ".backup /data/app.backup.db"
BACKUP_EXCLUDE: /data/app.db*
```

```yaml
BACKUP_PRE: pg_dump -h db -U app -Fc -f /data/db.dump app
```

The tool (`sqlite3`, `pg_dump`) has to be in your image.

## Use

```sh
docker exec app ct ctl start backup               # back up now
docker exec app ct ctl logs backup
docker exec app ct run backup -- restic snapshots
docker exec app ct run backup -- restic restore latest --host myapp --target /restore
```

`ct run backup --` gives restic the repository and password. The restore above writes `/restore/data/…`; use
`--target /` to restore in place, with the app stopped (`ct ctl stop <service>`). Try a restore before you need one.
