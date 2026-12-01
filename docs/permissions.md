# Permissions

The CLI uses two roles. The backup role runs each night. The restore role runs by hand.

## Backup role

The backup role needs only read rights. It must not have admin rights.

```sql
CREATE ROLE backup LOGIN PASSWORD '<password>';
GRANT pg_read_all_data TO backup;
GRANT CONNECT ON DATABASE postgres TO backup;
-- Do this for each service database:
GRANT CONNECT ON DATABASE identity TO backup;
```

- `pg_read_all_data` exists since PostgreSQL 14.
- The CLI connects to the maintenance database (`postgres` by default). It reads the database list there. It also takes the advisory lock there.
- `provision/postgres.sh` of `constellation-deploy` revokes `CONNECT` from `PUBLIC`. Thus the backup role needs `CONNECT` on each service database.

## Restore role

The restore role needs these rights:

- `CREATEDB`.
- Membership in each owner role of the databases that it restores, with `INHERIT TRUE` and `SET TRUE`.
- Membership in `pg_signal_backend`, for the option `--terminate-connections`.
- `CONNECT` on the maintenance database.

```sql
CREATE ROLE restorer LOGIN PASSWORD '<password>' CREATEDB;
GRANT pg_signal_backend TO restorer;
GRANT CONNECT ON DATABASE postgres TO restorer;
-- Do this for each service role:
GRANT identity TO restorer WITH INHERIT TRUE, SET TRUE;
```

The restore role does not need `SUPERUSER`. Thus it works on managed PostgreSQL.

Since PostgreSQL 16, a role that is not a superuser needs `SET` on the owner role to make a database for it. `INHERIT` gives the owner rights for `ALTER DATABASE`, the rename, the drop, and the grants.

A dump that has an extension that is not trusted needs a superuser for the restore. Use `--user`, `--password-file`, or `--password-env` of the `restore` command to use a superuser for one run.
