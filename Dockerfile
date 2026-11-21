# syntax=docker/dockerfile:1.19
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
WORKDIR /build
COPY backend/ .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o pgaio .

# Debian matches the official PostgreSQL runtime and its shared libraries.
FROM debian:bookworm-slim AS pgbouncer-builder
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
RUN --mount=type=cache,id=pgaio-build-apt,target=/var/cache/apt,sharing=locked \
    --mount=type=cache,id=pgaio-build-apt-lists,target=/var/lib/apt/lists,sharing=locked \
    rm -f /etc/apt/apt.conf.d/docker-clean && \
    sed -i 's|http://deb.debian.org|https://deb.debian.org|g' /etc/apt/sources.list.d/debian.sources && \
    apt-get update && apt-get install -y --no-install-recommends \
    build-essential pkg-config libevent-dev libssl-dev curl ca-certificates && \
    curl -fsSL https://www.pgbouncer.org/downloads/files/1.24.0/pgbouncer-1.24.0.tar.gz | tar xz && \
    cd pgbouncer-1.24.0 && ./configure --prefix=/usr/local && \
    make -j$(nproc) && make install && strip /usr/local/bin/pgbouncer

FROM postgres:18.7-bookworm@sha256:194e55feb2597b1465dbee81cc9fd8d204566cd2eb42c8d22fd6c931a38781b1 AS runtime
ARG TARGETARCH
RUN test "$TARGETARCH" = amd64 && apt-get update && \
    apt-get install -y --no-install-recommends libevent-2.1-7 curl && \
    rm -rf /var/lib/apt/lists/*
ENV PGDATA=/bitnami/postgresql/data \
    PGAIO_RUNTIME_CONFIG=/etc/pgaio
LABEL org.opencontainers.image.version="18.7.0"

RUN --mount=type=bind,source=bin/wal-g-pg-24.04-amd64-v3.0.8.tar.gz,target=/tmp/walg.tar.gz \
    tar -xzf /tmp/walg.tar.gz -C /usr/local/bin && \
    mv /usr/local/bin/wal-g-pg-24.04-amd64 /usr/local/bin/wal-g
RUN --mount=type=bind,source=bin/pg_idkit-0.4.0-pg18-gnu.tar.gz,target=/tmp/idkit.tar.gz \
    --mount=type=bind,source=bin/pg_repack-1.5.3-pg18-gnu.tar.gz,target=/tmp/repack.tar.gz \
    mkdir /tmp/extensions && cd /tmp/extensions && \
    tar -xf /tmp/idkit.tar.gz && tar -xf /tmp/repack.tar.gz && \
    cp pg_idkit-0.4.0/lib/postgresql/pg_idkit.so "$(pg_config --pkglibdir)/" && \
    cp pg_idkit-0.4.0/share/postgresql/extension/pg_idkit* "$(pg_config --sharedir)/extension/" && \
    cp lib/pg_repack.so "$(pg_config --pkglibdir)/" && \
    cp extension/pg_repack* "$(pg_config --sharedir)/extension/" && \
    cp bin/pg_repack /usr/local/bin/ && rm -rf /tmp/extensions
# The official PostgreSQL image omits CA roots needed by WAL-G and HTTPS clients.
COPY --from=pgbouncer-builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=pgbouncer-builder /usr/local/bin/pgbouncer /usr/local/bin/pgbouncer
COPY --from=builder /build/pgaio /usr/local/bin/pgaio
# Fail the build for missing libraries or an incompatible prebuilt executable.
RUN for file in /usr/local/bin/wal-g /usr/local/bin/pg_repack /usr/local/bin/pgbouncer \
      "$(pg_config --pkglibdir)/pg_idkit.so" "$(pg_config --pkglibdir)/pg_repack.so"; do \
      output="$(ldd "$file" 2>&1)"; echo "$output"; \
      ! echo "$output" | grep -E 'not found|version .* not found'; \
    done && wal-g --version && pg_repack --version && pgbouncer --version

RUN mkdir -p /etc/pgaio /etc/pgbouncer /var/log/pgbouncer /var/run/pgbouncer /bitnami/postgresql && \
    chown -R postgres:postgres /etc/pgaio /etc/pgbouncer /var/log/pgbouncer /var/run/pgbouncer /bitnami/postgresql
COPY --chown=postgres:postgres pgbouncer/pgbouncer.ini /etc/pgbouncer/pgbouncer.ini
COPY postgresql/env.sh /usr/local/bin/pgaio-env.sh
COPY postgresql/migrate-volume.sh /usr/local/bin/pgaio-migrate-volume
COPY postgresql/docker-entrypoint-pg.sh /docker-entrypoint-pg.sh
COPY docker-entrypoint.sh /docker-entrypoint.sh
RUN chmod +x /docker-entrypoint.sh /docker-entrypoint-pg.sh /usr/local/bin/pgaio-migrate-volume
VOLUME ["/bitnami/postgresql"]
EXPOSE 5432 6432 8080
ENTRYPOINT ["/docker-entrypoint.sh"]
CMD []
