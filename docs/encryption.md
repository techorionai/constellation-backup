# Encryption

The CLI can encrypt each dump file with `age` (https://age-encryption.org/v1). `create` needs only public keys. `restore` needs an identity file. A thief of the backup host gets no data, because the scheduled job has no key to decrypt the backups.

## Make a key pair

Run `keygen` with the user of the operator. The image runs as the user `65532`, and this user cannot write in a folder of the operator. With `--user "$(id -u)"`, the identity file has the owner of the operator.

```sh
docker run --rm --user "$(id -u)" -v "$PWD:/keys" \
  ghcr.io/techorionai/constellation-backup:v0.2.0 keygen --out /keys/backup-identity.txt
```

The command prints the recipient (`age1...`). It writes the identity (`AGE-SECRET-KEY-...`) to the file with mode `0600`. The CLI never prints the identity. If the file exists, the command stops with exit code 2 and does not change the file.

## Turn on encryption

```yaml
encryption:
  recipients:
    - age1...
```

Or use `recipientsFile`, a file with one public key on each line. Use only one of the two fields. An empty list turns encryption off. The S3 target refuses a backup with no encryption, unless `allowUnencrypted` is `true`.

The file of an encrypted dump is `<db>.dump.age`.

## More than one recipient

Each recipient can decrypt each backup. Add a second key that you keep offline. If the first identity is lost, the second identity still decrypts the sets.

## Keep the identity safe

- Keep the identity file offline or in a secret store. Do not put it on the host that runs the scheduled job.
- A lost identity file makes all encrypted sets useless. Keep a second recipient offline. Test a restore with the identity.
- Give the identity to `restore` with `--identity-file` or `encryption.identityFile`.

## Writer authentication

age encryption does not authenticate the writer. The manifest lists the public recipients in clear text, and the SHA-256 of a dump is in an object that a writer can change. A principal with write access to the bucket can encrypt a new dump to a listed recipient and write a matching manifest. Then `restore` applies the new data. The backup role can write to the bucket, so an attacker on the backup host can do this too.

To lower the risk:

- Use S3 Object Lock or bucket versioning, so that a writer cannot replace a stored set.
- Give the restore role no superuser right on the database server.
- Give write access to the bucket only to the backup role. Keep the restore credentials separate.

A signed manifest can be a follow-up.

## Key rotation

New sets use the new recipients. Old sets still need the old identity. To rotate a key, add the new recipient, remove the old one, and keep the old identity until the old sets are deleted by `retention.keep`.

## What is not encrypted

The manifest (`manifest.json`) is not encrypted, so `list` works with no key. The manifest has no table data. It has the database names, the owner, the role names of the ACL, the sizes, and the `ALTER DATABASE ... SET` values. Keep secrets out of `ALTER DATABASE ... SET`, because the values are in clear text on the target.

## Format versions and rollback

A set with one or more encrypted entries has the manifest `formatVersion` 2. A set with no encrypted entry has `formatVersion` 1. The CLI `v0.2.0` reads both. The CLI `v0.1.0` treats a `formatVersion` 2 set as `incomplete`, and `restore` stops with exit code 2. If you roll the image back to `v0.1.0`, the old CLI changes no database with an encrypted set. It does not send `age` data to `pg_restore`.

## The checksum

The `size` and the `sha256` of an encrypted entry are the values of the stored (encrypted) file. The restore checks them before the decryption. The metric `constellation.backup.database.size` gives the same size.
