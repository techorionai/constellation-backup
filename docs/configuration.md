# Configuration

The CLI reads one YAML file. The path comes from `--config` or from `BACKUP_CONFIG`. The default path is `/etc/constellation-backup/config.yaml`.

The parser refuses unknown fields. The file has no secret value.

## Example

```yaml
server:
  host: postgres
  port: 5432
  user: backup
  passwordFile: /run/secrets/backup_db_password
  sslMode: disable
  sslRootCert: ""
  connectTimeout: 10s
  maintenanceDatabase: postgres
discover: true
exclude: []
databases: []
lockWaitTimeout: 5m
target:
  type: local
  path: /var/lib/constellation-backup
retention:
  keep: ${BACKUP_KEEP:-7}
encryption:
  recipients: []
  recipientsFile: ""
  identityFile: ""
  allowUnencrypted: false
schedule:
  cron: "0 2 * * *"
  stopTimeout: 30m
```

An S3 target replaces the `target` block. See `s3.md`.

```yaml
target:
  type: s3
  bucket: constellation-backups
  prefix: prod
  region: us-east-1
  endpoint: ""
  usePathStyle: false
  partSize: 16MiB
  accessKeyIdFile: /run/secrets/backup_s3_access_key_id
  secretAccessKeyFile: /run/secrets/backup_s3_secret_access_key
```

## Fields

| Field | Default | Rule |
| ----- | ------- | ---- |
| `server.host` | None | Required. |
| `server.port` | `5432` | 1 to 65535. |
| `server.user` | None | Required. |
| `server.passwordFile` | None | Path of a file with the password. The CLI removes one line break at the end. |
| `server.passwordEnv` | None | Name of an environment variable with the password. |
| `server.sslMode` | `disable` | `disable`, `require`, `verify-ca`, or `verify-full`. |
| `server.sslRootCert` | None | Absolute path of a PEM file. It is required for `verify-ca` and `verify-full`. The file must exist. |
| `server.connectTimeout` | `10s` | 2s to 300s, in whole seconds. |
| `server.maintenanceDatabase` | `postgres` | A valid database name. |
| `discover` | `false` | If `true`, the CLI backs up each database of the server that accepts connections. |
| `exclude` | Empty | Names that `discover` leaves out. |
| `databases` | Empty | Names to back up. With `discover: true`, the CLI backs up both lists. |
| `lockWaitTimeout` | `5m` | 1s to 24h. It is the `--lock-wait-timeout` of `pg_dump`. |
| `target.type` | `local` | `local` or `s3`. |
| `target.path` | None | Local target only. Absolute path of the folder for the backup sets. |
| `target.bucket` | None | S3 target only. Required. The name of the bucket. |
| `target.prefix` | Empty | S3 target only. No `/` at the start or at the end, no `\`, and no `..`. It can be empty. |
| `target.region` | `us-east-1` | S3 target only. |
| `target.endpoint` | Empty | S3 target only. An `http` or `https` URL for S3-compatible storage. Empty means AWS S3. |
| `target.usePathStyle` | `false` | S3 target only. Set it to `true` for MinIO and other stores that need path-style addresses. |
| `target.partSize` | `16MiB` | S3 target only. An integer and the unit `MiB`, from `5MiB` to `512MiB`. Other units and a value with no unit are errors. |
| `target.accessKeyIdFile` | None | S3 target only. Path of a file with the access key ID. |
| `target.secretAccessKeyFile` | None | S3 target only. Path of a file with the secret access key. |
| `retention.keep` | `7` | 1 to 1000. |
| `encryption.recipients` | Empty | A list of `age1...` public keys. A value turns on encryption. See `encryption.md`. |
| `encryption.recipientsFile` | None | Path of a file with one public key on each line. Lines that start with `#` and empty lines do not count. It cannot be used together with `recipients`. |
| `encryption.identityFile` | None | Path of the `age` identity file for `restore`. The option `--identity-file` replaces it. |
| `encryption.allowUnencrypted` | `false` | If `false`, the S3 target refuses a backup with no recipient. |
| `schedule.cron` | `0 2 * * *` | A cron expression with 5 fields. The time zone is UTC. Descriptors such as `@daily` are not allowed. |
| `schedule.stopTimeout` | `30m` | 1s to 24h. The time that `schedule` waits for an active run after `SIGTERM`. |

`accessKeyIdFile` and `secretAccessKeyFile` must both have a value or both be empty. If both are empty, the default AWS credential chain applies (environment variables, a shared file, or a role).

`passwordFile` and `passwordEnv` cannot both have a value. With `discover: false`, `databases` needs one or more names.

A database name must match `^[a-z][a-z0-9_]*$` and have a maximum of 32 characters.

`discover` leaves out `postgres`, `template0`, `template1`, the maintenance database, the names in `exclude`, and each name that ends with `__restore` or contains `__pre_`.

## Environment variables in the file

Before the parse, the CLI replaces `${NAME}` and `${NAME:-default}` with the value of the environment variable. No other form is replaced. An unset variable with no default is an error with the variable name. The fields `passwordFile` and `passwordEnv` do not allow a `${...}` form.

## Process settings

| Variable | Default | Rule |
| -------- | ------- | ---- |
| `BACKUP_CONFIG` | `/etc/constellation-backup/config.yaml` | Absolute path. |
| `BACKUP_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error`. |
| `BACKUP_ADMIN__ADDR` | `:9090` | Address of the admin server of the command `schedule`. It is a process setting, not a field of the config file. |
| `OTEL_*` | None | Standard OpenTelemetry variables. With no `OTEL_EXPORTER_OTLP_ENDPOINT`, the CLI only writes logs. |

## TLS

Use `sslMode: verify-full` and `sslRootCert` for an external or managed server. The image has no home folder for the user `65532`, so the CLI does not use a default root certificate.

## Free space

A backup set is a compressed dump of each database. The CLI keeps `retention.keep` complete sets. It can also keep partial sets. Plan free space for a maximum of `2 x keep` sets.

## Metrics

| Metric | Type | Attributes |
| ------ | ---- | ---------- |
| `constellation.backup.runs` | Counter | `command`, `outcome` |
| `constellation.backup.database.duration` | Histogram, unit `s` | `command`, `database`, `outcome` |
| `constellation.backup.database.size` | Histogram, unit `By` | `database` |
| `constellation.backup.last_success` | Gauge, unit `s` | None. The value is the Unix time of the last complete set. In the mode `schedule`, the value stays between the runs. At the start, `schedule` reads the newest complete set of the target. If the target has no complete set, the gauge has no value. |
| `constellation.backup.schedule.skipped` | Counter | `reason`. `busy` is a time that came while the previous run was active. `locked` is a run that found the lock of another container. |
