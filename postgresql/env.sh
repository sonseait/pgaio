#!/bin/bash
# Official names take precedence; export aliases for existing integrations.
export POSTGRES_DB="${POSTGRES_DB:-${POSTGRESQL_DATABASE:-${POSTGRES_USER:-postgres}}}"
export POSTGRES_USER="${POSTGRES_USER:-${POSTGRESQL_USERNAME:-postgres}}"
export POSTGRES_PASSWORD="${POSTGRES_PASSWORD:-${POSTGRESQL_PASSWORD:-}}"
export POSTGRESQL_USERNAME="$POSTGRES_USER"
export POSTGRESQL_PASSWORD="$POSTGRES_PASSWORD"
export POSTGRESQL_DATABASE="$POSTGRES_DB"
export PGDATA="${PGDATA:-/bitnami/postgresql/data}"
export PGHOST="${PGHOST:-/tmp}" PGPORT="${PGPORT:-5432}"
export PGUSER="$POSTGRES_USER" PGPASSWORD="$POSTGRES_PASSWORD" PGDATABASE="$POSTGRES_DB"
export PG_LOG_PATH="${PG_LOG_PATH:-/var/log/postgresql/postgresql.log}"
