# PostgreSQL 18.7 migration validation

Validation date: 2026-11-21. All resources are isolated Docker test containers,
networks, and volumes. No image was pushed or production service changed.

## Images and environment

- New local image: `pgaio:18.7.0-local`, image ID
  `sha256:5dc548aa13ba279b885cd984a133522cdf6af2afdec213e4c2ad71e55e1863a8`.
- Official base: `postgres:18.7-bookworm`, pinned index digest
  `sha256:194e55feb2597b1465dbee81cc9fd8d204566cd2eb42c8d22fd6c931a38781b1`.
- Unchanged legacy PGAIO image ID:
  `sha256:30e9b06d00381f2f2ff6683a71f1133535f989591d2e8a2519948265401495e7`,
  PostgreSQL 18.6 on Photon. No current code was mounted into this image.
- Runtime platform: linux/amd64 under Docker Desktop emulation on arm64;
  Docker Engine 29.9.2. Host Go checks used Go 1.26.5.
- WAL-G 3.0.8, PgBouncer 1.24.0, pg_repack 1.5.3, pg_idkit 0.4.0.
  Shared-library resolution and bundled CLI version checks passed on Debian.
  The image includes Debian's CA bundle; an HTTPS request to the PostgreSQL
  website validated its certificate successfully.

## Results

| Check | Result |
| --- | --- |
| Local image build | PASS |
| `make build`, `make test`, `make vet` | PASS |
| Bash syntax and development/build Compose validation | PASS |
| Fresh official initialization | PASS |
| Official environment precedence and legacy username-only database default | PASS |
| Runtime port and log-path validation | PASS |
| Custom official user/default database, dashboard, and PgBouncer | PASS |
| System CA bundle and HTTPS certificate validation | PASS (HTTP 200) |
| Backup API integration with custom PGDATA and special-character password | PASS |
| Same-volume migration, parent and direct PGDATA layouts | PASS |
| Legacy full/incremental/PITR restore and new backup cycles | PASS |

Both fixtures reused the exact original data volume after a clean legacy stop;
physical rollback copies were created first. Offline page checksum scans passed
on both images. System identifiers, logical checksums, roles/passwords, grants,
indexes, sequences, extensions, and persisted dashboard password/settings were
preserved. Migration reruns were no-ops. Restart and recreation passed, as did
PgBouncer queries, the file-log API, monitoring, tuning, and API restart.

Each fixture restored the legacy full backup, both incremental backups, and a
PITR target between two transactions. New full backups created after volume
migration and after legacy recovery restored successfully. Retention kept one
full backup when configured to do so. Collation indexes were rebuilt before
version refresh, including template maintenance without refreshing unversioned
metadata. In both PITR cases the primary sequence advanced from the expected
minimum 1001 to 1033, and its next value was usable; the second database retained
1000. All other restore fingerprints matched exactly.

The backup API suite verified full and multiple incremental backups, checksums,
PITR with a timezone offset and newer backup present, invalid-request rejection,
recovery failure reporting, and retry through the same API process. It also
verified monitoring/tuning disk detection and API restart at
`PGDATA=/test/postgresql/data`. Its unreachable-target restore intentionally
failed; the following retry succeeded.

The first migration test incorrectly attempted to refresh the unversioned
`template0` collation and failed with `invalid collation version change`.
The test now rebuilds affected indexes before refreshing versioned databases,
and leaves unversioned metadata unchanged. Photon reports libc collation 2.43;
Debian reports 2.36. Another initial assertion incorrectly required exact sequence
values after PITR; PostgreSQL legitimately preallocates sequence values in WAL.
The corrected check verifies the restored minimum and a usable next value, while
still comparing all other data and metadata exactly. Docker's ephemeral host
port is also resolved again after container restart. These were harness failures;
the final results use these corrected checks.

## Commands and artifacts

See [the migration guide](postgresql-migration.md) for exact original-volume,
configuration export, rollback copy, migration, and direct-state-volume commands.
The final validation commands are:

```bash
docker build --platform linux/amd64 -t pgaio:18.7.0-local .
python3 tests/integration/runtime_migration.py \
  --legacy-image "$LEGACY_IMAGE" --image pgaio:18.7.0-local \
  --output /tmp/pgaio-18.7.0-migration
python3 tests/integration/backup_api.py --image pgaio:18.7.0-local \
  --pgdata /test/postgresql/data --output /tmp/pgaio-18.7.0-backup
make build
make test
make vet
bash tests/check_postgres_env.sh
bash -n docker-entrypoint.sh postgresql/*.sh
POSTGRES_PASSWORD=test-only docker compose config --quiet
REGISTRY=registry.example.com PROJECT=example IMAGE_TAG=18.7.0 \
  docker compose -f build/compose.yaml config --quiet
```

The large public Go module and Debian package downloads stalled on the first
cold build attempts. Local build caches were populated with the same public
artifacts; Debian package SHA-256 checks and normal package authentication were
retained. No application dependency versions or runtime registry configuration were changed.

Detailed JSON reports, API transcripts, redacted runtime/WAL-G logs, and page
checksum logs remain in `/tmp/pgaio-18.7.0-migration` and
`/tmp/pgaio-18.7.0-backup` on the validation machine. Temporary exported legacy
configuration and test resources are removed by the suites.

These results cover only the recorded fixtures. They do not establish support
for arbitrary third-party extensions, external tablespace/WAL mounts, custom
collations, certificates, or a major-version upgrade. Native amd64 performance
and production deployments were not tested.
