# Restore procedure

A restore changes all selected databases or no database.

## Steps

1. Stop the services that use the databases.
2. Run `restore`.
3. Start the services.
4. Delete the old database copies (`<db>__pre_<set key>`) when you do not need them.

```sh
constellation-backup restore --all
constellation-backup restore --set 20261201T020000Z --database identity
```

Use `--set` to select a set. The default is the newest `complete` set. A `partial` set needs `--set` and `--database` for `ok` entries.

## Restore of an encrypted set

An encrypted set needs the identity file of one of the recipients.

```sh
constellation-backup restore --all --identity-file /run/secrets/backup_identity
```

- With no identity, the CLI stops with exit code 2 and the message `set <id> is encrypted, give --identity-file`.
- Before phase 1, the CLI opens each selected entry and reads its `age` header with the identity. If a header does not decrypt, the CLI stops with exit code 1. It makes no `<db>__restore` database and changes no database.
- In phase 1, the size and SHA-256 check examines the stored (encrypted) bytes. A decryption error in phase 1 is a phase 1 failure. The CLI drops all `__restore` databases of the run and stops with exit code 1.

See `encryption.md`.

## Restore from S3

The command is the same. The config has the S3 target (see `s3.md`) and the credentials. The restore role needs `s3:GetObject` and `s3:ListBucket` only. A restore reads each file as a stream, so it needs no space on the local disk.

## The two phases

Phase 1: for each database, the CLI makes `<db>__restore` with the owner and the properties of the manifest. It runs `pg_restore --exit-on-error --single-transaction` into it. It checks the size and the SHA-256. If one database fails, the CLI drops all `__restore` databases of the run and changes no current database. The exit code is 1.

Phase 2: the CLI sets `ALLOW_CONNECTIONS false` on each current database. If a session uses a database, the CLI stops with exit code 5. Use `--terminate-connections` to end the sessions. The CLI renames `<db>` to `<db>__pre_<set key>` and `<db>__restore` to `<db>`. If a rename fails, the CLI renames back and changes no database.

The option `--drop-previous` deletes the `__pre_` copies after all swaps succeed.

## Restore to a new server

Make the roles first, for example with `provision/postgres.sh` of `constellation-deploy`. The CLI stops with exit code 2 if an owner role or a role of the database ACL does not exist. If `<db>` does not exist, the CLI renames `<db>__restore` to `<db>` and makes no `__pre_` copy.

## Free space

Phase 1 needs space for a second copy of each selected database on the server.

## Versions

The image version of each service must be the same as or newer than the version at the backup time. A service runs its migrations at the next start.

## Rights

See `permissions.md`.
