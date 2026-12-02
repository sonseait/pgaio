# Build and push the container image

Use Docker with Compose and a Buildx builder that supports `linux/amd64` and `linux/arm64`, either natively or through emulation. Run these commands from the repository root.

Copy the example configuration:

```bash
cp build/.env.example build/.env
```

Set these variables in `build/.env`:

- `REGISTRY`: registry hostname, optionally including a port, without a URL scheme or trailing slash.
- `PROJECT`: registry project or namespace, without leading or trailing slashes.
- `IMAGE_TAG`: image version tag.

The resulting image reference is `${REGISTRY}/${PROJECT}/pgaio:${IMAGE_TAG}`. The example uses fictitious registry and project values. `build/.env` is ignored by Git and excluded from the Docker build context. CI can supply these variables directly through its environment.

Authenticate to the destination registry with `docker login` using its hostname and your existing credentials or credential helper. Keep credentials out of Compose files and image build arguments.

Validate, build, and publish both platforms under one tag:

```bash
docker compose --env-file build/.env -f build/compose.yaml config --quiet
docker compose --env-file build/.env -f build/compose.yaml build --push
docker buildx imagetools inspect "$(docker compose --env-file build/.env -f build/compose.yaml config --images)"
```

The inspection should list both platforms. In CI, omit `--env-file build/.env` when providing `REGISTRY`, `PROJECT`, and `IMAGE_TAG` through the environment.

Use the root `docker-compose.yml` for a native development build. To exercise the extensions and backup/recovery on either platform, follow the integration test commands in the [README](../README.md).

The `bin/` archives are selected by target architecture. The ARM64 WAL-G archive is the upstream `wal-g-pg-24.04-aarch64.tar.gz` from [v3.0.8](https://github.com/wal-g/wal-g/releases/tag/v3.0.8). The ARM64 extension archives contain only the runtime files repacked from the Pigsty Bookworm `postgresql-18-pg-idkit` package (`0.4.0-4PGSTY~bookworm`) and the PGDG Bookworm `postgresql-18-repack` package (`1.5.3-3.pgdg12+1`).
