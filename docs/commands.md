# Commands

All commands except `version` take `--config <file>`.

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

## restore

```sh
constellation-backup restore [--set <id>] --all
constellation-backup restore [--set <id>] --database identity
```

Options: `--terminate-connections`, `--drop-previous`, `--user`, `--password-file`, and `--password-env`. See `restore.md`.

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

- A dump file is a `pg_dump` custom-format file.
- The CLI writes `manifest.json` last. A set with no valid manifest is `incomplete`. A manifest with a `failed` entry makes the set `partial`.
- The manifest has the format version, the set ID, the times, the versions, and one entry for each database. An entry has the name, the file, the size, the SHA-256, the owner, the status, and the database properties.
- The files have mode `0600` and the folders have mode `0700`.
