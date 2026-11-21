#!/bin/bash
set -Eeuo pipefail
repo="$(cd "$(dirname "$0")/.." && pwd)"
check() {
    local expected="$1"
    shift
    env -i PATH="$PATH" "$@" bash -c '
        source "$1/postgresql/env.sh"
        actual="$POSTGRES_USER:$POSTGRES_PASSWORD:$POSTGRES_DB"
        [ "$actual" = "$2" ] || { echo "PostgreSQL environment alias check failed" >&2; exit 1; }
        [ "$POSTGRESQL_USERNAME" = "$POSTGRES_USER" ]
        [ "$POSTGRESQL_PASSWORD" = "$POSTGRES_PASSWORD" ]
        [ "$POSTGRESQL_DATABASE" = "$POSTGRES_DB" ]
    ' _ "$repo" "$expected"
}
check 'postgres::postgres'
check 'legacy:old:postgres' POSTGRESQL_USERNAME=legacy POSTGRESQL_PASSWORD=old
check 'official:new:official' POSTGRES_USER=official POSTGRES_PASSWORD=new
check 'official:new:chosen' POSTGRES_USER=official POSTGRES_PASSWORD=new POSTGRES_DB=chosen \
    POSTGRESQL_USERNAME=legacy POSTGRESQL_PASSWORD=old POSTGRESQL_DATABASE=other
check 'legacy:old:chosen' POSTGRESQL_USERNAME=legacy POSTGRESQL_PASSWORD=old POSTGRESQL_DATABASE=chosen
echo 'PASS: official PostgreSQL variables and legacy aliases'
