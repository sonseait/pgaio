#!/bin/bash
set -Eeuo pipefail
source /usr/local/bin/pgaio-env.sh
source /usr/local/bin/docker-entrypoint.sh

docker_setup_env
docker_create_db_directories
if [ -z "$DATABASE_ALREADY_EXISTS" ]; then
    docker_verify_minimum_env
    docker_init_database_dir
    pg_setup_hba_conf postgres
    export PGPASSWORD="$POSTGRES_PASSWORD"
    docker_temp_server_start postgres
    docker_setup_db
    docker_process_init_files /docker-entrypoint-initdb.d/*
    docker_temp_server_stop
    touch "$PGDATA/.pgaio-official-runtime"
fi

# Keep runtime config outside PGDATA: old WAL-G backups may omit external
# Bitnami config files, and recovery replaces the contents of PGDATA.
config_source="$PGDATA"
if [ -d "$PGDATA/pgaio-config" ]; then config_source="$PGDATA/pgaio-config"; fi
rm -rf /etc/pgaio/*
if [ "$config_source" = "$PGDATA" ]; then
    cp -a "$PGDATA/postgresql.conf" "$PGDATA/pg_hba.conf" "$PGDATA/pg_ident.conf" /etc/pgaio/
else
    cp -a "$config_source/." /etc/pgaio/
fi
mkdir -p "$(dirname "$PG_LOG_PATH")"
# Values embedded in PostgreSQL configuration must not contain quote/newline syntax.
for value in "$PGDATA" "$PG_LOG_PATH" "$PGPORT"; do
    [[ "$value" != *"'"* && "$value" != *$'\n'* ]] || { echo 'Invalid PostgreSQL path/port' >&2; exit 1; }
done
cat >> /etc/pgaio/postgresql.conf <<EOF_CONFIG

data_directory = '$PGDATA'
hba_file = '/etc/pgaio/pg_hba.conf'
ident_file = '/etc/pgaio/pg_ident.conf'
external_pid_file = ''
listen_addresses = '*'
port = '$PGPORT'
unix_socket_directories = '/tmp'
logging_collector = on
log_directory = '$(dirname "$PG_LOG_PATH")'
log_filename = '$(basename "$PG_LOG_PATH")'
log_truncate_on_rotation = off
log_rotation_age = 1d
log_rotation_size = 100MB
log_min_messages = info
log_line_prefix = '%t [%p] %q%u@%d '
pg_stat_statements.track = all
search_path = '"\$user", public, extensions'
EOF_CONFIG
preload="$(postgres -D "$PGDATA" -c config_file=/etc/pgaio/postgresql.conf -C shared_preload_libraries)"
if [[ ",$preload," != *pg_stat_statements* ]]; then
    printf "shared_preload_libraries = '%s'\n" "${preload:+$preload,}pg_stat_statements" >> /etc/pgaio/postgresql.conf
fi
if [ -n "${WALG_S3_PREFIX:-}" ]; then
    cat >> /etc/pgaio/postgresql.conf <<'EOF_CONFIG'
archive_mode = on
archive_command = 'wal-g wal-push "%p"'
archive_timeout = 300
wal_level = replica
EOF_CONFIG
fi
exec /usr/local/bin/docker-entrypoint.sh postgres -D "$PGDATA" -c config_file=/etc/pgaio/postgresql.conf
