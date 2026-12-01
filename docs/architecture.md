# Architecture

The CLI follows the hexagonal architecture guide of the planner repository.

| Package | Content |
| ------- | ------- |
| `internal/domain` | Set ID, manifest, name rule, retention, version check. |
| `internal/ports/dumper` | `Dumper` port: `Version`, `Dump`, `Restore`. |
| `internal/ports/catalog` | `Catalog` port: the database server. |
| `internal/ports/target` | `Target` port: the place of the backup sets. `Checker` is an optional part of a target. |
| `internal/ports/crypto` | `Encrypter` and `Decrypter` ports. |
| `internal/app/commands` | `CreateBackup`, `RestoreBackup`, `Prune`. |
| `internal/app/queries` | `ListSets`, `CheckConfig`, `LastSuccess`. |
| `internal/app/obs` | Metrics and traces. |
| `internal/adapters/pgtools` | `Dumper` with `pg_dump` and `pg_restore` child processes. |
| `internal/adapters/postgres` | `Catalog` with pgx. |
| `internal/adapters/localdir` | `Target` for a local folder. |
| `internal/adapters/s3target` | `Target` for S3-compatible storage with `aws-sdk-go-v2`. |
| `internal/adapters/agecrypt` | `Encrypter` and `Decrypter` with `age`. |
| `internal/handlers/cli` | Command parsing, output, and exit codes. |
| `internal/handlers/scheduler` | The cron loop of the command `schedule`. |
| `internal/config` | The YAML file and the environment settings. |
| `internal/services` | Composition root. |

The depguard rules in `.golangci.yml` enforce the layers. The app layer cannot call `pg_dump` directly.

## Flow of create

1. Take the advisory lock. Exit code 4 if it is held.
2. Compare the major version of `pg_dump` with the server.
3. Select the databases.
4. For each database, stream `pg_dump` to the target. With encryption, the stream goes through the `Encrypter` first. A SHA-256 hash counts the bytes that go to the target. A failure gives a `failed` entry.
5. Write the manifest, run `prune`, and return exit code 0 or 3.

## Flow of restore

1. Take the advisory lock. Select the set and the entries.
2. Check the roles and the existing work databases.
3. For an encrypted entry, read the `age` header with the identity. Stop if it does not decrypt.
4. Phase 1: restore into `<db>__restore` and check the checksum of the stored bytes. An encrypted entry goes through the `Decrypter`.
5. Phase 2: stop connections, check sessions, and swap the names.

## Flow of schedule

1. Start the admin server. Run the config check. Read `last_success` from the newest complete set.
2. Mark the admin server ready.
3. At each time of `schedule.cron`, run `create --all` if no run is active.
4. On `SIGTERM`, wait for the active run up to `schedule.stopTimeout`, and then stop the admin server.
