# Migrating Bitnami PostgreSQL 18 volumes to PostgreSQL 18.7

PGAIO now uses the digest-pinned official `postgres:18.7-bookworm` image on
`linux/amd64`. WAL-G 3.0.8, PgBouncer 1.24.0, pg_idkit 0.4.0, pg_repack 1.5.3,
and the dashboard remain bundled. This is a same-major physical migration,
not a major-version upgrade. Never initialize or dump/import the existing volume
as part of the physical migration procedure below.

## Runtime configuration

- `PGDATA` still defaults to `/bitnami/postgresql/data`. Restore, restart,
  monitoring, and tuning use this variable.
- Dashboard settings and the generated password remain in `/bitnami/postgresql`.
  A mount directly at `PGDATA` must also persist that parent directory separately.
- `POSTGRES_USER`, `POSTGRES_PASSWORD`, and `POSTGRES_DB` are preferred.
  `POSTGRESQL_USERNAME`, `POSTGRESQL_PASSWORD`, and `POSTGRESQL_DATABASE` remain
  aliases. The default user is `postgres`; official `POSTGRES_USER` also sets
  the default database name. A legacy username-only configuration keeps the
  old `postgres` database default. New clusters require a password under the official entrypoint rules.
  Existing credentials are never changed by startup or migration: provide the
  credentials already stored in the cluster.
- The official entrypoint initializes only empty clusters and runs
  `/docker-entrypoint-initdb.d` scripts. Existing unmarked clusters require the
  explicit `migrate-volume` operation. PostgreSQL, PgBouncer, and the API run as
  the Debian `postgres` user. Startup uses root only to prepare ownership and
  then drops privileges. Already prepared volumes can run with `--user postgres`.
- Migrated configuration is saved under `PGDATA/pgaio-config` and copied to
  `/etc/pgaio` at startup (fresh clusters use their initial configuration);
  generated settings enable logging, sockets in `/tmp`, and pg_stat_statements.
  `ALTER SYSTEM` settings remain in `PGDATA/postgresql.auto.conf`.
- Logs default to `/var/log/postgresql/postgresql.log`; set `PG_LOG_PATH` to
  change this path. WAL archiving is enabled when `WALG_S3_PREFIX` is set.
- Extension files use `pg_config --pkglibdir` and `--sharedir`. No Bitnami
  runtime or installation paths remain. Build-time linkage checks and runtime
  extension tests verify the bundled binaries on Debian.

## Stop, export configuration, and make a rollback copy

First run the integration suite below with a local copy of the old image.
For an actual migration, substitute local resource names through environment
variables. Keep runtime credentials in a git-ignored environment file.

```bash
export OLD_CONTAINER=old-pgaio
export DATA_VOLUME=existing-pgaio-data
export ROLLBACK_VOLUME=pgaio-rollback
export NEW_IMAGE=pgaio:18.7-migration-test
export CONFIG_DIR="$(mktemp -d)"
export MOUNT_PATH=/bitnami/postgresql
# For a volume mounted directly at PGDATA, instead use:
# export MOUNT_PATH=/bitnami/postgresql/data

docker stop --time 60 "$OLD_CONTAINER"
docker cp "$OLD_CONTAINER":/opt/bitnami/postgresql/conf/. "$CONFIG_DIR/"
docker volume create "$ROLLBACK_VOLUME"
docker run --rm --platform linux/amd64 --user root --entrypoint bash \
  -v "$DATA_VOLUME":/source:ro -v "$ROLLBACK_VOLUME":/rollback \
  "$NEW_IMAGE" -c 'cp -a /source/. /rollback/'
```

Also copy each separate state, tablespace, WAL, certificate, and configuration
mount needed for rollback. For a direct `PGDATA` mount, preserve the dashboard
state volume at `/bitnami/postgresql` independently. Export the complete active
configuration, including `conf.d`, custom includes, HBA rules, and ident rules.
Review custom include/certificate paths and third-party extensions before moving
between distributions. Keep exported configuration outside the repository.

## Migrate the same volume

Remove the stopped old container only after the physical rollback copy succeeds.
Do not use `docker compose down -v` or delete the existing volume.

```bash
docker rm "$OLD_CONTAINER"
docker run --rm --platform linux/amd64 --user root \
  -v "$DATA_VOLUME":"$MOUNT_PATH" \
  -v "$CONFIG_DIR":/migration-config:ro \
  "$NEW_IMAGE" migrate-volume /migration-config
```

For a direct data mount, first copy the stopped dashboard state volume too:

```bash
export STATE_VOLUME=existing-pgaio-state
export STATE_ROLLBACK_VOLUME=pgaio-state-rollback
docker run --rm --platform linux/amd64 --user root --entrypoint bash \
  -v "$STATE_VOLUME":/source:ro -v "$STATE_ROLLBACK_VOLUME":/rollback \
  "$NEW_IMAGE" -c 'cp -a /source/. /rollback/'
docker run --rm --platform linux/amd64 --user root \
  -e PGDATA="${PGDATA:-/bitnami/postgresql/data}" \
  -v "$STATE_VOLUME":/bitnami/postgresql -v "$DATA_VOLUME":"$MOUNT_PATH" \
  -v "$CONFIG_DIR":/migration-config:ro \
  "$NEW_IMAGE" migrate-volume /migration-config
```

Supply the same `PGDATA` environment variable to migration and startup if using
a custom data path. Keep the state volume mounted on the new service too. Configure the new service with
the **same original data volume**, same credentials and backup environment, then
start it using your existing Compose service. The development Compose volume
name may differ from an existing deployment; explicitly map the existing volume
with `external: true` and `name: ${DATA_VOLUME}` before starting it.

The migration checks major 18, clean shutdown, and known installation paths;
rejects external tablespaces/WAL for separate review; copies the exported
configuration; translates known Bitnami paths; changes ownership to `postgres`;
and marks the volume as prepared. It never runs `initdb` or changes SQL roles or
passwords. A second migration of a marked, cleanly stopped volume makes no
changes. Unknown Bitnami paths cause an error. Resolve and review them before
retrying. A failed migration can have updated configuration/ownership; use the
rollback copy to return to the old image.

Validate system identifier, row checksums, roles, grants, sequences, extensions,
dashboard login/settings, PgBouncer, logging, tuning, and API restart. Restart
and recreate the new container to verify persistence. Keep the rollback copy
until these checks and a fresh backup/restore cycle pass.

## Locale and collation

Photon and Debian can have different libc/ICU collation versions. Inspect all
databases before allowing application writes:

```sql
SELECT datname, datlocprovider, datcollate, datctype, datcollversion,
       pg_database_collation_actual_version(oid) AS actual_version
FROM pg_database;
```

For each affected database, rebuild affected indexes (or use `REINDEX DATABASE
"database_name"` while connected to it), resolve any new uniqueness conflicts,
and only then run `ALTER DATABASE "database_name" REFRESH COLLATION VERSION`.
Inspect explicitly named collations with `pg_collation_actual_version(oid)` and
rebuild their dependent objects before `ALTER COLLATION ... REFRESH VERSION`.
For an unversioned database (`datcollversion IS NULL`, normally `template0`),
PostgreSQL rejects `REFRESH COLLATION VERSION`. Rebuild affected indexes when
the underlying actual version changed, but keep that database unversioned.
Temporarily allow connections to `template0` only for maintenance and restore
its original `ALLOW_CONNECTIONS` setting afterward.

Do not merely refresh version metadata to suppress warnings. Test template
and user databases, installed extension functions, and representative sorting
and indexed lookups. Restore of an old physical backup can reintroduce old
collation metadata and requires these checks again.

## Old backups, new backups, and rollback

Use the unchanged backup API for old full/incremental backups and WAL/PITR.
Restore preserves the migrated runtime configuration when legacy backups omit
external config, normalizes known paths in `postgresql.auto.conf`, and persists
configuration for container recreation. Dashboard state stays outside PGDATA.
The API remains available after a recovery failure for inspection and retry.
PITR may advance sequences beyond the last visible row because PostgreSQL
preallocates sequence values in WAL. Validate that the next value remains usable
and above existing IDs; sequence gaps after recovery are expected.

Create a new full backup after recovery to start a new backup chain, verify WAL
archiving and retention, and restore that new backup in isolation.

To roll back, stop and remove the new container and mount the untouched rollback
copy at the original path with the **old image**, original state/configuration
mounts, and original environment. Do not reuse the migrated volume with the old
image or copy old data over a running cluster. Changes after the migration are
not present in the rollback copy.

For the original PGAIO 18.6 image (UID 1001, group 0), restore the exported
configuration into its own volume before starting the rollback container.
Set `LEGACY_IMAGE` and `LEGACY_ENV_FILE` to the original image and git-ignored
original runtime environment file; the old image needs its `POSTGRESQL_*` names.
The following example uses a parent-volume mount:

```bash
export NEW_CONTAINER=new-pgaio
export ROLLBACK_CONTAINER=pgaio-rollback
export CONFIG_ROLLBACK_VOLUME=pgaio-rollback-config
docker stop --time 60 "$NEW_CONTAINER"
docker rm "$NEW_CONTAINER"
docker run --rm --platform linux/amd64 --user root --entrypoint bash \
  -v "$CONFIG_DIR":/source:ro -v "$CONFIG_ROLLBACK_VOLUME":/rollback \
  "$NEW_IMAGE" -c 'cp -a /source/. /rollback/ && chown -R 1001:0 /rollback'
docker run -d --platform linux/amd64 --name "$ROLLBACK_CONTAINER" \
  --env-file "$LEGACY_ENV_FILE" \
  -v "$ROLLBACK_VOLUME":"$MOUNT_PATH" \
  -v "$CONFIG_ROLLBACK_VOLUME":/opt/bitnami/postgresql/conf \
  "$LEGACY_IMAGE"
```

For a direct PGDATA mount, add
`-v "$STATE_ROLLBACK_VOLUME":/bitnami/postgresql` to the final command before
the data mount. Reapply the original network, ports, and other required mounts;
verify the rollback cluster privately before reconnecting applications. Retain
the migrated volume as a separate recovery source.

## Isolated validation

```bash
docker build --platform linux/amd64 -t pgaio:18.7-migration-test .
python3 tests/integration/runtime_migration.py \
  --legacy-image "$LEGACY_IMAGE" --image pgaio:18.7-migration-test \
  --output /tmp/pgaio-migration-results
python3 tests/integration/backup_api.py --image pgaio:18.7-migration-test
make build
make test
make vet
bash -n docker-entrypoint.sh postgresql/*.sh
POSTGRES_PASSWORD=test-only docker compose config --quiet
```

`LEGACY_IMAGE` must identify the unchanged old PGAIO Bitnami 18.6 image already
available locally. The migration suite creates two independent fixtures for
parent and direct-data mounts, records baselines, creates legacy backups,
cleanly stops the old image, makes physical rollback copies, and attaches each
original volume to the new image. It checks repeated migration, restart,
recreation, legacy full/incremental/PITR restore, and new backup/restore. It
removes only its randomly named test resources, exports redacted reports/logs,
and removes temporary exported configuration. No image is pushed and no
production service is changed. Compatibility claims apply only to successful
cases recorded in the [validation report](postgresql-migration-validation.md).
