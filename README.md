# constellation-backup

Go CLI to back up and restore the PostgreSQL databases of Constellation services.

- `create` backs up one database or all databases to a local folder.
- `restore` restores one database or all databases from a backup set.
- `list`, `prune`, `config check`, and `version`.
- Backups can go to S3-compatible storage and can be encrypted with `age`.
- `schedule` runs `create --all` at the times of a cron expression. `healthcheck` and `keygen` support it.

See `docs/` for the configuration, the commands, the restore procedure, the encryption, the S3 target, and the permissions.
