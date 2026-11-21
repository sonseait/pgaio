#!/bin/bash
set -Eeuo pipefail
source /usr/local/bin/pgaio-env.sh
[[ "$PGDATA" = /* && "$(realpath -m "$PGDATA")" != / ]] || { echo 'PGDATA must be an absolute cluster directory' >&2; exit 1; }
[[ "$PGPORT" =~ ^[0-9]{1,5}$ ]] && ((10#$PGPORT > 0 && 10#$PGPORT <= 65535)) || { echo 'Invalid PGPORT' >&2; exit 1; }
for value in "$POSTGRES_USER" "$POSTGRES_PASSWORD"; do
    [[ "$value" != *$'\n'* && "$value" != *$'\r'* ]] || { echo 'PgBouncer credentials cannot contain newlines' >&2; exit 1; }
done
[[ "$PG_LOG_PATH" = /* && "$(realpath -m "$(dirname "$PG_LOG_PATH")")" != / ]] || { echo 'PG_LOG_PATH must use an absolute log directory below root' >&2; exit 1; }
if [ "${1:-}" = migrate-volume ]; then
    shift
    exec /usr/local/bin/pgaio-migrate-volume "$@"
fi
if [ -s "$PGDATA/PG_VERSION" ] && [ ! -f "$PGDATA/.pgaio-official-runtime" ]; then
    echo 'Existing cluster requires explicit migrate-volume; see docs/postgresql-migration.md' >&2
    exit 1
fi
if [ "$(id -u)" = 0 ]; then
    mkdir -p "$PGDATA" /bitnami/postgresql /etc/pgaio /etc/pgbouncer "$(dirname "$PG_LOG_PATH")"
    chown postgres:postgres /bitnami/postgresql /etc/pgaio /etc/pgbouncer "$(dirname "$PG_LOG_PATH")"
    find "$PGDATA" ! -user postgres -exec chown postgres:postgres {} +
    find /bitnami/postgresql -maxdepth 1 -type f -name '.pgaio*' -exec chown postgres:postgres {} +
    exec gosu postgres "$0" "$@"
fi
export PGAIO_PORT="${PGAIO_PORT:-8080}"
export PGBOUNCER_ADMIN_ADDR="${PGBOUNCER_ADMIN_ADDR:-127.0.0.1:6432}"
export PGBOUNCER_ADMIN_USER="${PGBOUNCER_ADMIN_USER:-pgbouncer}"
export AWS_S3_FORCE_PATH_STYLE="${AWS_S3_FORCE_PATH_STYLE:-true}"
export WALG_COMPRESSION_METHOD="${WALG_COMPRESSION_METHOD:-lz4}"
export WALG_UPLOAD_CONCURRENCY="${WALG_UPLOAD_CONCURRENCY:-2}"
export WALG_DOWNLOAD_CONCURRENCY="${WALG_DOWNLOAD_CONCURRENCY:-4}"

cleanup() {
    trap - SIGTERM SIGINT EXIT
    for child in ${PGAIO_PID:-} ${PGB_PID:-}; do kill "$child" 2>/dev/null || true; done
    # Recovery may have replaced the original postmaster.
    pg_ctl stop -D "$PGDATA" -m fast -t 30 2>/dev/null || true
    for child in ${PG_PID:-} ${PGAIO_PID:-} ${PGB_PID:-}; do wait "$child" 2>/dev/null || true; done
}
trap cleanup SIGTERM SIGINT EXIT
/docker-entrypoint-pg.sh &
PG_PID=$!
for ((i=0; i<90; i++)); do
    kill -0 "$PG_PID" 2>/dev/null || { echo 'PostgreSQL startup failed' >&2; exit 1; }
    # Do not mistake the official initialization server for the final server.
    if [ -f "$PGDATA/.pgaio-official-runtime" ] && psql -XAtqc "SELECT NOT pg_is_in_recovery()" 2>/dev/null | grep -qx t; then break; fi
    sleep 1
done
[ "$i" -lt 90 ] || { echo 'PostgreSQL readiness timed out' >&2; exit 1; }
for db in template1 "$POSTGRES_DB"; do
    psql -X -v ON_ERROR_STOP=1 -d "$db" <<'EOF_SQL'
CREATE SCHEMA IF NOT EXISTS extensions;
CREATE EXTENSION IF NOT EXISTS pg_stat_statements SCHEMA extensions;
CREATE EXTENSION IF NOT EXISTS pg_idkit SCHEMA extensions;
CREATE EXTENSION IF NOT EXISTS pg_repack SCHEMA extensions;
EOF_SQL
done
echo 'Extensions ready'
# Double quotes are escaped according to PgBouncer auth_file syntax.
escape_auth() { local value="${1//\"/\"\"}"; printf '%s' "$value"; }
umask 077
printf '"%s" "%s"\n' "$(escape_auth "$POSTGRES_USER")" "$(escape_auth "$POSTGRES_PASSWORD")" > /etc/pgbouncer/userlist.txt
printf '"pgbouncer" "%s"\n' "$(escape_auth "$POSTGRES_PASSWORD")" >> /etc/pgbouncer/userlist.txt
if [ -f /tmp/pgbouncer.pid ]; then
    stale_pid="$(cat /tmp/pgbouncer.pid)"
    if [[ "$stale_pid" =~ ^[0-9]+$ ]] && kill -0 "$stale_pid" 2>/dev/null; then
        echo 'PgBouncer is already running' >&2; exit 1
    fi
    rm /tmp/pgbouncer.pid
fi
sed -i "s/^\* = .*/\* = host=\/tmp port=$PGPORT/" /etc/pgbouncer/pgbouncer.ini
pgbouncer /etc/pgbouncer/pgbouncer.ini &
PGB_PID=$!
/usr/local/bin/pgaio &
PGAIO_PID=$!
# Keep the API available after failed recovery, including retry operations.
wait -n "$PGB_PID" "$PGAIO_PID"
