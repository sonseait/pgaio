#!/bin/bash
set -Eeuo pipefail
source /usr/local/bin/pgaio-env.sh
fail() { echo "$*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || fail 'Run migration as root with the old container stopped.'
[[ "$PGDATA" =~ ^/[a-zA-Z0-9_./-]+$ && "$PGDATA" != / && "$PGDATA" != *..* ]] || fail 'Use a plain absolute PGDATA path.'
[ -s "$PGDATA/PG_VERSION" ] || fail 'No existing cluster found; migration never runs initdb.'
[ "$(cat "$PGDATA/PG_VERSION")" = 18 ] || fail 'Only PostgreSQL major 18 can be migrated in place.'
[ ! -e "$PGDATA/postmaster.pid" ] || fail 'Cluster has a postmaster.pid; stop it cleanly before migration.'
state="$(LC_ALL=C pg_controldata "$PGDATA" | sed -n 's/^Database cluster state: *//p')"
[ "$state" = 'shut down' ] || fail "Cluster is not cleanly shut down: $state"
if [ -f "$PGDATA/.pgaio-official-runtime" ]; then
    echo 'Volume is already migrated; no changes made.'
    exit 0
fi
[ "$#" = 1 ] && [ -d "$1" ] || fail 'Usage: migrate-volume /path/to/exported-bitnami-conf'
config_source="$1"
[ ! -e "$config_source/PG_VERSION" ] || fail 'Export the configuration directory, not the entire data directory.'
for file in postgresql.conf pg_hba.conf; do
    [ -f "$config_source/$file" ] || fail "Missing exported configuration: $file"
done
[ -z "$(find "$PGDATA/pg_tblspc" -type l -print -quit)" ] || fail 'External tablespaces require a separately reviewed migration.'
[ ! -L "$PGDATA/pg_wal" ] || fail 'External WAL directories require a separately reviewed migration.'
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
cp -aL "$config_source/." "$stage/"
if [ ! -f "$stage/pg_ident.conf" ]; then
    [ -f "$PGDATA/pg_ident.conf" ] || fail 'Missing ident configuration in export and PGDATA.'
    cp -L "$PGDATA/pg_ident.conf" "$stage/pg_ident.conf"
fi
# Translate known installation paths; reject unknown paths rather than silently
# discarding custom settings, certificates, libraries, or include files.
normalize() {
    sed -i \
        -e "s|/opt/bitnami/postgresql/conf|/etc/pgaio|g" \
        -e "s|/opt/bitnami/postgresql/logs|/var/log/postgresql|g" \
        -e "s|/opt/bitnami/postgresql/tmp|/tmp|g" \
        -e 's|/opt/bitnami/postgresql/lib|$libdir|g' \
        -e "s|/opt/bitnami/postgresql/bin|/usr/lib/postgresql/18/bin|g" \
        -e "s|/opt/bitnami/postgresql/share|/usr/share/postgresql/18|g" \
        -e "s|/bitnami/postgresql/data|$PGDATA|g" "$1"
    if sed '/^[[:space:]]*#/d' "$1" | grep -q '/opt/bitnami'; then
        fail "Unmapped Bitnami path in $1; review configuration before migration."
    fi
}
while IFS= read -r -d '' file; do normalize "$file"; done < <(find "$stage" -type f -name '*.conf' -print0)
if [ -f "$PGDATA/postgresql.auto.conf" ]; then
    cp "$PGDATA/postgresql.auto.conf" "$stage/postgresql.auto.conf"
    normalize "$stage/postgresql.auto.conf"
fi
# No cluster data is replaced. The rollback volume remains the recovery source.
rm -rf "$PGDATA/pgaio-config"
mkdir "$PGDATA/pgaio-config"
cp -a "$stage/." "$PGDATA/pgaio-config/"
if [ -f "$stage/postgresql.auto.conf" ]; then cp "$stage/postgresql.auto.conf" "$PGDATA/"; fi
chown -R postgres:postgres "$PGDATA"
chmod 700 "$PGDATA"
find /bitnami/postgresql -maxdepth 1 -type f -name '.pgaio*' -exec chown postgres:postgres {} +
chown postgres:postgres /bitnami/postgresql
mkdir -p /etc/pgaio
cp -a "$PGDATA/pgaio-config/." /etc/pgaio/
chown -R postgres:postgres /etc/pgaio
gosu postgres postgres -D "$PGDATA" -c config_file=/etc/pgaio/postgresql.conf -C data_directory >/dev/null
touch "$PGDATA/.pgaio-official-runtime"
chown postgres:postgres "$PGDATA/.pgaio-official-runtime"
echo 'Migrated PostgreSQL 18 configuration and ownership. No initdb or credential changes performed.'
echo 'Check collation versions and rebuild affected indexes before refreshing versions.'
