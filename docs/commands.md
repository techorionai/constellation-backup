# Commands

All commands except `version`, `healthcheck`, and `keygen` take `--config <file>`.

## Exit codes

| Code | Meaning |
| ---- | ------- |
| 0 | The command succeeded. |
| 1 | Other error. |
| 2 | Config or usage error. |
| 3 | One or more databases failed in `create`. |
| 4 | Another backup run is active. |
| 5 | A session uses a database that `restore` must rename. |

## create

```sh
constellation-backup create --all
constellation-backup create --database identity --database events
```

`--all` backs up the databases that the config selects. `--database` backs up the named databases. A database that is not on the server gives a `failed` entry and exit code 3. A name that does not match the name rule gives exit code 2.

The CLI takes an advisory lock, checks the version of `pg_dump`, and dumps each database in sequence. If one database fails, it continues with the next. After exit code 0 or 3, it runs `prune`.

If the config has `encryption.recipients` or `encryption.recipientsFile`, the CLI encrypts each dump with `age`. The file name is `<db>.dump.age`. See `encryption.md`. An S3 target refuses a backup with no recipient, unless `encryption.allowUnencrypted` is `true`. The exit code is 2 in that case.

## restore

```sh
constellation-backup restore [--set <id>] --all
constellation-backup restore [--set <id>] --database identity
```

Options: `--terminate-connections`, `--drop-previous`, `--user`, `--password-file`, `--password-env`, and `--identity-file`. See `restore.md`.

`--identity-file <file>` gives the `age` identity file for an encrypted set. It replaces `encryption.identityFile`. The file must exist, or the exit code is 2.

## list

```sh
constellation-backup list [--json]
```

Prints one line for each set: the ID, the state, the number of databases, the size, and the failed databases. The states are `complete`, `partial`, and `incomplete`.

## prune

```sh
constellation-backup prune
```

Keeps the newest `retention.keep` complete sets. It also keeps the newest `retention.keep` partial sets that are newer than the oldest kept complete set. It deletes an incomplete set only if it is older than the newest complete or partial set.

## config check

```sh
constellation-backup config check
```

Loads the config, connects to the server, lists the databases that `create --all` backs up, and checks the version of `pg_dump` and the target.

For an S3 target, the check does `HeadBucket`, writes the object `<prefix>/.constellation-backup-check`, and deletes it. It also checks that each recipient is a valid `age` public key.

## schedule

```sh
constellation-backup schedule [--run-now]
```

Runs `create --all` at the times of `schedule.cron`. The command runs until `SIGTERM`. The exit code is 0 after `SIGTERM`, and 2 for a config error.

- The CLI does not start a run while the previous run is active. It logs the skipped run and counts it in `constellation.backup.schedule.skipped`.
- After exit code 1 or 3, `schedule` continues with the next time. Exit code 4 (the lock of another container) is a skipped run.
- The command does not run at the start unless you set `--run-now`.
- At the start, `schedule` runs the config check. If it fails, the command stops with the exit code of the error.
- On `SIGTERM`, `schedule` waits for the active run up to `schedule.stopTimeout`. Then it stops the run.

Docker Compose sends `SIGKILL` 10 seconds after `SIGTERM` by default. Set `stop_grace_period` of the service equal to or longer than `schedule.stopTimeout`. Otherwise Compose stops an active run too early.

The command starts the admin server on `BACKUP_ADMIN__ADDR` (default `:9090`). `/livez` is always good. `/readyz` is good after the config check at the start. The admin server has no authentication. Do not publish its port.

## healthcheck

```sh
constellation-backup healthcheck [--addr <host:port>]
```

Calls `/readyz` of the admin server of `schedule`. The address comes from `--addr` or from `BACKUP_ADMIN__ADDR`. The exit code is 0 for the status 200 and 1 in all other cases. The image has no `curl`, so use this command for the health check of a container.

## keygen

```sh
constellation-backup keygen --out <file>
```

Makes an `age` key pair. The CLI writes the identity to `<file>` with mode `0600` and prints the recipient (the public key) to standard output. The CLI never prints the identity. If `<file>` exists, the exit code is 2 and the file does not change. See `encryption.md`.

## version

Prints the CLI version and the version of `pg_dump`.

## Backup set format

```txt
<path>/
|---- 20261201T020000Z/
|------- identity.dump
|------- events.dump
|------- manifest.json
```

An encrypted set has the files `<db>.dump.age`. An S3 target has the same layout under the object key `<prefix>/<set id>/<file>`. See `s3.md`.

- A dump file is a `pg_dump` custom-format file.
- The CLI writes `manifest.json` last. A set with no valid manifest is `incomplete`. A manifest with a `failed` entry makes the set `partial`.
- The manifest has the format version, the set ID, the times, the versions, and one entry for each database. An entry has the name, the file, the size, the SHA-256, the owner, the status, and the database properties.
- An encrypted entry has `encrypted: true` and the list `recipients`. Its `size` and `sha256` are the values of the stored (encrypted) file. A set with one or more encrypted entries has `formatVersion` 2. A set with no encrypted entry has `formatVersion` 1. The CLI reads both versions.
- The manifest is not encrypted.
- The files have mode `0600` and the folders have mode `0700`.
