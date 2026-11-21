#!/usr/bin/env python3
"""Verify unchanged Bitnami PG18 volumes and backups on the official runtime.

Only creates and removes randomly named Docker test resources. Requires the old
PGAIO image locally; never mounts current application code into the old image.
"""
import argparse
import datetime as dt
import json
from pathlib import Path
import secrets
import tempfile
import time

from backup_api import Suite


class MigrationSuite(Suite):
    def __init__(self, image, legacy_image, output, layout):
        super().__init__(image, output)
        self.legacy_image = legacy_image
        self.layout = layout
        self.mount = "/bitnami/postgresql" if layout == "parent" else "/bitnami/postgresql/data"
        self.state_volume = self.prefix + "-state"
        self.rollback = self.prefix + "-rollback"
        self.state_rollback = self.prefix + "-state-rollback"
        self.db_password = secrets.token_hex(16)
        self.role_password = secrets.token_hex(16)
        self.environment = {
            "POSTGRESQL_PASSWORD": self.db_password,
            "WALG_S3_PREFIX": "s3://api-test/wal-g",
            "AWS_ACCESS_KEY_ID": "minioadmin", "AWS_SECRET_ACCESS_KEY": "minioadmin",
            "AWS_ENDPOINT": "http://" + self.silo + ":9000", "AWS_S3_FORCE_PATH_STYLE": "true",
            "AWS_REGION": "us-east-1", "WALG_LIBSODIUM_KEY": secrets.token_hex(32),
        }

    def redact(self, value):
        for secret in [self.password, self.db_password, self.role_password,
                       self.environment["WALG_LIBSODIUM_KEY"], self.session]:
            if secret:
                value = value.replace(secret, "[REDACTED]")
        return value

    def save_logs(self, name):
        log = self.docker("logs", self.db, check=False)
        (self.output / name).write_text(self.redact(log.stdout + log.stderr))

    def pg(self, query, database="postgres", user="postgres", port="5432", password=None, check=True):
        return self.docker("exec", "-e", "PGPASSWORD=" + (password or self.db_password), self.db,
                           "psql", "-XAt", "-v", "ON_ERROR_STOP=1", "-h", "127.0.0.1", "-p", port,
                           "-U", user, "-d", database, "-c", query, check=check).stdout.strip()

    def run_db(self, legacy=False):
        args = ["run", "-d", "--platform", "linux/amd64", "--name", self.db,
                "--network", self.prefix, "-p", "127.0.0.1::8080", "-v", self.volume + ":" + self.mount]
        if self.layout == "direct":
            args += ["-v", self.state_volume + ":/bitnami/postgresql"]
        environment = dict(self.environment)
        if not legacy:
            # Official names win over deliberately incorrect aliases.
            environment.update(POSTGRES_USER="postgres", POSTGRES_PASSWORD=self.db_password,
                               POSTGRES_DB="postgres", POSTGRESQL_PASSWORD="incorrect-alias")
        for key, value in environment.items():
            args += ["-e", key + "=" + value]
        self.docker(*args, self.legacy_image if legacy else self.image)
        self.base = "http://" + self.docker("port", self.db, "8080/tcp").stdout.strip()
        deadline = time.monotonic() + 120
        while time.monotonic() < deadline:
            try:
                if legacy:
                    result = self.docker("exec", self.db, "cat", "/bitnami/postgresql/.pgaio_password", check=False)
                    if result.returncode:
                        time.sleep(1)
                        continue
                    self.password = result.stdout.strip()
                _, response = self.api("/api/auth/login", {"password": self.password}, False)
                self.session = response["data"]["sessionId"]
                logs = self.docker("logs", self.db)
                if "Extensions ready" in logs.stdout + logs.stderr:
                    return
            except (OSError, KeyError, AssertionError):
                pass
            time.sleep(1)
        self.save_logs("startup-failed.log")
        raise TimeoutError("Database/dashboard did not become ready")

    def setup(self):
        self.docker("image", "inspect", self.legacy_image)
        self.docker("network", "create", self.prefix)
        self.docker("run", "-d", "--name", self.silo, "--network", self.prefix,
                    "-e", "MINIO_ROOT_USER=minioadmin", "-e", "MINIO_ROOT_PASSWORD=minioadmin",
                    "pgsty/silo:latest", "server", "/data")
        for _ in range(60):
            result = self.docker("exec", self.silo, "mcli", "alias", "set", "test", "http://127.0.0.1:9000",
                                 "minioadmin", "minioadmin", check=False)
            if result.returncode == 0:
                break
            time.sleep(0.5)
        self.docker("exec", self.silo, "mcli", "mb", "test/api-test")
        self.docker("run", "--rm", "--platform", "linux/amd64", "--user", "0", "--entrypoint", "bash",
                    "-v", self.volume + ":" + self.mount, self.legacy_image, "-c",
                    "mkdir -p /bitnami/postgresql/data; chown -R 1001:0 /bitnami/postgresql")
        self.run_db(legacy=True)
        cfg = self.data("/api/settings")
        cfg["backup"].update(enabled=False, retainCount=3)
        cfg["alerts"]["cooldownMinutes"] = 27
        self.data("/api/settings", cfg)
        self.settings = self.data("/api/settings")
        self.pg("CREATE ROLE migration_reader LOGIN PASSWORD '" + self.role_password + "'")
        self.pg("CREATE ROLE migration_group; GRANT migration_group TO migration_reader")
        for db in ["postgres", "migration_unicode"]:
            if db != "postgres":
                self.pg("CREATE DATABASE " + db)
            self.pg("CREATE TABLE public.migration_probe(id bigserial PRIMARY KEY, value text NOT NULL); "
                    "CREATE INDEX migration_value_idx ON public.migration_probe(value); "
                    "INSERT INTO public.migration_probe(value) SELECT 'Tiếng Việt 日本語 دبي ' || i "
                    "FROM generate_series(1,1000) i; "
                    "GRANT USAGE ON SCHEMA public TO migration_group; "
                    "GRANT SELECT ON public.migration_probe TO migration_group", db)
        self.pg("ALTER SYSTEM SET work_mem='7MB'")
        self.pg("ALTER SYSTEM SET autovacuum=off")
        self.pg("SELECT pg_reload_conf()")
        # Save a custom include in the external configuration snapshot.
        self.docker("exec", self.db, "bash", "-c",
                    "echo \"random_page_cost = 1.7\" > /opt/bitnami/postgresql/conf/conf.d/migration.conf")
        self.pg("SELECT pg_reload_conf()")
        self.before = self.fingerprint()
        self.old_collations = self.collations()
        self.results["legacyVersion"] = self.pg("SELECT version()")
        self.results["legacyImageId"] = self.docker("image", "inspect", self.legacy_image, "--format", "{{.Id}}").stdout.strip()
        self.password_fingerprint = self.pg("SELECT md5(string_agg(rolname || ':' || coalesce(rolpassword,''), ',' ORDER BY rolname)) FROM pg_authid")

    def fingerprint(self):
        result = {"systemIdentifier": self.pg("SELECT system_identifier FROM pg_control_system()"),
                  "roles": self.pg("SELECT json_agg(x ORDER BY rolname) FROM (SELECT rolname,rolsuper,rolcanlogin,rolinherit FROM pg_roles WHERE rolname NOT LIKE 'pg_%') x")}
        for db in ["postgres", "migration_unicode"]:
            result[db] = {
                "data": self.pg("SELECT count(*) || ':' || md5(string_agg(id || ':' || value, ',' ORDER BY id)) FROM public.migration_probe", db),
                "sequence": self.pg("SELECT last_value FROM public.migration_probe_id_seq", db),
                "extensions": self.pg("SELECT json_agg(x ORDER BY extname) FROM (SELECT extname,extversion,extnamespace::regnamespace::text FROM pg_extension) x", db),
                "acl": self.pg("SELECT relacl FROM pg_class WHERE oid='public.migration_probe'::regclass", db),
                "indexes": self.pg("SELECT json_agg(indexdef ORDER BY indexname) FROM pg_indexes WHERE tablename='migration_probe'", db),
            }
        return result

    def collations(self):
        return json.loads(self.pg("SELECT json_agg(x) FROM (SELECT datname, datlocprovider, datcollate, datctype, "
                                  "datcollversion, pg_database_collation_actual_version(oid) AS actual "
                                  "FROM pg_database ORDER BY datname) x"))

    def backup(self, full=False):
        args = ["exec", "-e", "PGHOST=/tmp", "-e", "PGUSER=postgres", "-e", "PGDATABASE=postgres",
                "-e", "PGPASSWORD=" + self.db_password, "-e", "WALG_DELTA_MAX_STEPS=100", self.db,
                "wal-g", "backup-push", "/bitnami/postgresql/data"]
        if full:
            args += ["--full"]
        result = self.docker(*args)
        with (self.output / "backup.log").open("a") as stream:
            stream.write(self.redact(result.stdout + result.stderr))
        return self.data("/api/backups")["lastBackup"]

    def legacy_backups(self):
        self.snapshots = {}
        self.full = self.backup(True)
        self.snapshots[self.full] = self.fingerprint()
        self.pg("UPDATE migration_probe SET value='delta-one' WHERE id<=100")
        self.delta1 = self.backup()
        self.snapshots[self.delta1] = self.fingerprint()
        self.pg("UPDATE migration_probe SET value='delta-two' WHERE id BETWEEN 101 AND 200")
        self.delta2 = self.backup()
        self.snapshots[self.delta2] = self.fingerprint()
        self.pg("INSERT INTO migration_probe(value) VALUES ('before-pitr-target')")
        self.pitr_snapshot = self.fingerprint()
        timestamp = self.pg("SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC','YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')")
        self.target = dt.datetime.fromisoformat(timestamp.replace("Z", "+00:00")).isoformat()
        time.sleep(0.5)
        self.pg("INSERT INTO migration_probe(value) VALUES ('after-pitr-target')")
        self.archive()
        self.before = self.fingerprint()

    def migrate(self):
        self.docker("stop", "-t", "40", self.db)
        config = self.output / "legacy-conf"
        self.docker("cp", self.db + ":/opt/bitnami/postgresql/conf", str(config))
        self.save_logs("legacy.log")
        checked = self.docker("run", "--rm", "--platform", "linux/amd64", "--user", "0",
                              "--entrypoint", "pg_checksums", "-v", self.volume + ":" + self.mount,
                              self.legacy_image, "--check", "-D", "/bitnami/postgresql/data")
        (self.output / "legacy-page-checksums.log").write_text(checked.stdout + checked.stderr)
        # Reuse the original volume. A separate physical copy is rollback only.
        self.docker("run", "--rm", "--platform", "linux/amd64", "--user", "0", "--entrypoint", "bash",
                    "-v", self.volume + ":/source:ro", "-v", self.rollback + ":/rollback", self.image,
                    "-c", "cp -a /source/. /rollback/")
        if self.layout == "direct":
            self.docker("run", "--rm", "--platform", "linux/amd64", "--user", "0", "--entrypoint", "bash",
                        "-v", self.state_volume + ":/source:ro", "-v", self.state_rollback + ":/rollback",
                        self.image, "-c", "cp -a /source/. /rollback/")
        self.docker("rm", "-v", self.db)
        args = ["run", "--rm", "--platform", "linux/amd64", "-v", self.volume + ":" + self.mount,
                "-v", str(config) + ":/migration-config:ro"]
        if self.layout == "direct":
            args += ["-v", self.state_volume + ":/bitnami/postgresql"]
        rejected = self.docker(*args, self.image, check=False)
        assert rejected.returncode != 0 and "explicit migrate-volume" in rejected.stderr
        result = self.docker(*args, self.image, "migrate-volume", "/migration-config")
        (self.output / "migration.log").write_text(result.stdout + result.stderr)
        again = self.docker(*args, self.image, "migrate-volume", "/migration-config")
        assert "already migrated" in again.stdout
        checked = self.docker("run", "--rm", "--platform", "linux/amd64", "--user", "0",
                              "--entrypoint", "pg_checksums", "-v", self.volume + ":" + self.mount,
                              self.image, "--check", "-D", "/bitnami/postgresql/data")
        (self.output / "official-page-checksums.log").write_text(checked.stdout + checked.stderr)
        self.run_db()
        assert self.fingerprint() == self.before
        assert self.pg("SELECT md5(string_agg(rolname || ':' || coalesce(rolpassword,''), ',' ORDER BY rolname)) FROM pg_authid") == self.password_fingerprint
        self.check_runtime()
        self.check_collations()
        for recreate in [False, True]:
            if recreate:
                self.docker("stop", "-t", "40", self.db)
                self.docker("rm", "-v", self.db)
                self.run_db()
            else:
                self.docker("restart", "-t", "40", self.db)
                self.wait_api()
            assert self.fingerprint() == self.before
            self.check_runtime()
        self.results["runtimeVersion"] = self.pg("SELECT version()")
        self.results["runtimeImageId"] = self.docker("image", "inspect", self.image, "--format", "{{.Id}}").stdout.strip()
        self.results["sameVolumeMigration"] = "passed"
        self.results["baseline"] = self.before
        self.new_backup_cycle()
        self.results["newBackupAfterVolumeMigration"] = "passed"

    def wait_api(self):
        self.base = "http://" + self.docker("port", self.db, "8080/tcp").stdout.strip()
        for _ in range(120):
            try:
                _, result = self.api("/api/auth/login", {"password": self.password}, False)
                self.session = result["data"]["sessionId"]
                self.sql("SELECT 1")
                return
            except (OSError, KeyError, AssertionError):
                time.sleep(0.5)
        raise TimeoutError("API did not recover")

    def check_runtime(self):
        self.docker("exec", self.db, "bash", "-c",
                    'test "$(awk \'/^Uid:/{print $2}\' /proc/1/status)" = "$(id -u postgres)"')
        assert self.data("/api/settings") == self.settings
        for path in ["/api/dashboard/stats", "/api/server/overview", "/api/pgbouncer/stats", "/api/tuner/system"]:
            self.data(path)
        assert self.data("/api/logs"), "No PostgreSQL log lines"
        assert self.pg("SHOW work_mem") == "7MB"
        assert self.pg("SHOW random_page_cost") == "1.7"
        assert self.pg("SELECT current_user", port="6432") == "postgres"
        assert self.pg("SELECT length(extensions.idkit_cuid2_generate()) > 0") == "t"
        assert self.pg("SELECT repack.version()") == "pg_repack 1.5.3"
        assert int(self.pg("SELECT count(*) FROM extensions.pg_stat_statements")) > 0
        result = self.docker("exec", "-e", "PGPASSWORD=" + self.role_password, self.db,
                             "psql", "-XAt", "-h", "127.0.0.1", "-U", "migration_reader", "-d", "postgres",
                             "-c", "SELECT has_table_privilege(current_user,'public.migration_probe','SELECT')")
        assert result.stdout.strip() == "t"
        assert self.docker("exec", "-e", "PGPASSWORD=incorrect", self.db, "psql", "-h", "127.0.0.1",
                           "-U", "postgres", "-c", "SELECT 1", check=False).returncode != 0
        self.data("/api/tuner/apply", {"postgresSettings": [{"name": "work_mem", "value": "7MB"}]})
        old_pid = self.pg("SELECT pg_postmaster_start_time()")
        self.data("/api/config/restart", {})
        for _ in range(120):
            try:
                if self.pg("SELECT pg_postmaster_start_time()") != old_pid:
                    return
            except AssertionError:
                pass
            time.sleep(0.25)
        raise TimeoutError("API restart did not restart PostgreSQL")

    def check_collations(self):
        current = self.collations()
        old_versions = {db["datname"]: db["actual"] for db in self.old_collations}
        mismatches = [db for db in current
                      if (db["datcollversion"] is not None and db["datcollversion"] != db["actual"])
                      or old_versions.get(db["datname"]) != db["actual"]]
        for db in mismatches:
            # Rebuild before refreshing metadata, including template0.
            name = db["datname"]
            if name == "template0":
                self.pg('ALTER DATABASE template0 ALLOW_CONNECTIONS true')
            self.pg('REINDEX DATABASE "' + name + '"', name)
            if db["datcollversion"] is not None:
                self.pg('ALTER DATABASE "' + name + '" REFRESH COLLATION VERSION')
            if name == "template0":
                self.pg('ALTER DATABASE template0 ALLOW_CONNECTIONS false')
        self.results.setdefault("collationChecks", []).append({
            "before": current, "after": self.collations(),
            "rebuiltDatabases": [x["datname"] for x in mismatches],
            "unversionedDatabases": [x["datname"] for x in current if x["datcollversion"] is None],
        })

    def restore_legacy(self):
        for name, snapshot in self.snapshots.items():
            self.job("/api/backups/restore", {"backupName": name})
            assert self.fingerprint() == snapshot
            self.check_collations()
        self.job("/api/backups/restore", {"backupName": self.delta2, "targetTime": self.target})
        restored = self.fingerprint()
        self.results["pitrSequenceValues"] = {}
        for db in ["postgres", "migration_unicode"]:
            minimum = int(self.pitr_snapshot[db]["sequence"])
            sequence = int(restored[db]["sequence"])
            self.results["pitrSequenceValues"][db] = {"expectedMinimum": minimum, "restored": sequence}
            # PostgreSQL WAL may preallocate sequence values beyond a PITR target.
            assert sequence >= minimum, (db, sequence, minimum)
            assert int(self.pg("SELECT nextval('public.migration_probe_id_seq')", db)) > sequence
            restored[db]["sequence"] = self.pitr_snapshot[db]["sequence"]
        assert restored == self.pitr_snapshot, (restored, self.pitr_snapshot)
        self.check_collations()
        self.results["legacyFullIncrementalsPITR"] = "passed"
        self.archive()
        snapshot = self.new_backup_cycle()
        # Restore-generated config must also survive container recreation.
        self.docker("stop", "-t", "40", self.db)
        self.docker("rm", "-v", self.db)
        self.run_db()
        assert self.fingerprint() == snapshot
        self.results["newBackupAfterLegacyRestore"] = "passed"
        cfg = self.data("/api/settings")
        cfg["backup"]["retainCount"] = 1
        self.data("/api/settings", cfg)
        for _ in range(2):
            self.job("/api/backups/trigger", {"kind": "full"})
        backups = self.data("/api/backups")["backups"]
        assert len([b for b in backups if "_D_" not in b["backup_name"]]) == 1
        self.results["retention"] = "passed"

    def new_backup_cycle(self):
        self.archive()
        name = self.backup(True)
        snapshot = self.fingerprint()
        self.pg("INSERT INTO migration_probe(value) VALUES ('remove-after-restore')")
        self.job("/api/backups/restore", {"backupName": name})
        assert self.fingerprint() == snapshot
        return snapshot

    def cleanup(self):
        self.docker("stop", "-t", "40", self.db, check=False)
        self.save_logs("official.log")
        # Exported config may contain local credentials/certificate paths.
        import shutil
        shutil.rmtree(self.output / "legacy-conf", ignore_errors=True)
        for name in [self.db, self.silo]:
            self.docker("rm", "-fv", name, check=False)
        self.docker("network", "rm", self.prefix, check=False)
        for volume in [self.volume, self.state_volume, self.rollback, self.state_rollback]:
            self.docker("volume", "rm", volume, check=False)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True)
    parser.add_argument("--legacy-image", required=True)
    parser.add_argument("--output", type=Path, default=Path(tempfile.mkdtemp(prefix="pgaio-migration-results-")))
    args = parser.parse_args()
    print("Test artifacts:", args.output, flush=True)
    for layout in ["parent", "direct"]:
        output = args.output.resolve() / layout
        output.mkdir(parents=True, exist_ok=True)
        suite = MigrationSuite(args.image, args.legacy_image, output, layout)
        try:
            suite.setup()
            suite.legacy_backups()
            suite.migrate()
            suite.restore_legacy()
            suite.results["result"] = "passed"
            print("PASS:", layout, flush=True)
        except Exception as error:
            suite.results.update(result="failed", error=suite.redact(str(error)))
            raise
        finally:
            suite.cleanup()
            (output / "results.json").write_text(suite.redact(json.dumps(suite.results, indent=2)) + "\n")


if __name__ == "__main__":
    main()
