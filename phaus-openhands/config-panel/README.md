# OpenHands Config Panel (`openhands-config`)

Companion Go service (zero external dependencies) embedded in `phaus-openhands` that provides:

- `/config` — Offline web UI for configuring OpenHands Agent Canvas
- `/config/api/*` — Validated config storage, secret management, LLM connection probe, read-only `/projects` browser, container status, log tailing, and restart
- `/config/widget/stats` — Unauthenticated internal `four-stats` JSON endpoint polled by umbrelOS for the home screen widget (no secrets, graceful fallback when the Docker socket proxy is unreachable)
- `/*` — Streaming HTTP/SSE/WebSocket reverse proxy to OpenHands Agent Canvas (`:8000`)

Both OpenHands (`/canvas`) and this config panel (`/config`) sit behind Umbrel's authenticated `app_proxy` (`PROXY_AUTH_ADD: "true"`).

## Build & Publish

Umbrel App Store packages cannot use Compose `build:` — every image must be pulled from a public registry.

### Via GitHub Actions

Push changes under `phaus-openhands/config-panel/` to `master` (or trigger `.github/workflows/openhands-config.yml` manually). After the run completes:

1. Ensure the GHCR package `openhands-config` visibility is set to **Public**.
2. Copy the published multi-arch digest from the workflow summary.
3. Pin all three images in [`../docker-compose.yml`](../docker-compose.yml):
   - `ghcr.io/phaus/openhands-config:<version>@sha256:<digest>`
   - `ghcr.io/openhands/agent-canvas:1.60.0@sha256:<digest>`
   - `tecnativa/docker-socket-proxy:lts@sha256:<digest>`

### Local Build & Test

```sh
cd phaus-openhands/config-panel
go vet ./...
go test -race ./...
docker buildx build --platform linux/amd64,linux/arm64 \
  -t ghcr.io/phaus/openhands-config:0.1.0 --push .
```

Inspect real multi-arch digests before pinning:

```sh
docker buildx imagetools inspect ghcr.io/phaus/openhands-config:0.1.0
docker buildx imagetools inspect ghcr.io/openhands/agent-canvas:1.60.0
docker buildx imagetools inspect tecnativa/docker-socket-proxy:lts
```

## Runtime & Security Notes

- **Applying env changes on restart:** Docker restarts keep creation-time env vars. To make config edits take effect on restart without granting container recreation privileges, `config` writes `/config/openhands.env` (`0640`, group `SHARED_GID=1000`) and the `openhands` service uses a POSIX `sh` loader entrypoint (no `eval`, protected key deny-list) that exports those variables before `exec`ing `/opt/agent-canvas/entrypoint.sh`.
- **Docker socket proxy:** `docker-proxy` runs on an `internal: true` network with `/var/run/docker.sock:ro` and only `CONTAINERS=1`, `INFO=1`, `PING=1`, `POST=1`, `ALLOW_RESTARTS=1` (note: current `tecnativa/docker-socket-proxy` builds require `POST=1` alongside `ALLOW_RESTARTS=1` for restart calls). The config panel restricts every Docker API call to `TARGET_CONTAINER`.
- **Docker conversation runtime (`OH_CONVERSATION_RUNTIME=docker`):** Disabled by default (`local`). To let OpenHands spawn per-conversation sandbox containers, uncomment the `/var/run/docker.sock:/var/run/docker.sock` mount on the `openhands` service in `docker-compose.yml` (or provide a remote `DOCKER_HOST`).
- **Secrets:** `state.json` is written atomically with mode `0600` (and keeps a single `state.json.bak` rollback copy). Plaintext secrets are never returned from `GET /config/api/config`.
- **TLS verification:** The `scratch` image copies CA certificates from Alpine so `POST /config/api/test-llm` verifies HTTPS provider endpoints.
- **Healthcheck:** Built into the binary via `/openhands-config -healthcheck` so no shell or `curl` is needed inside the final image.

## Environment Variables

| Variable | Default | Purpose |
|---|---|---|
| `LISTEN_ADDR` | `:8080` | HTTP listener address |
| `OPENHANDS_UPSTREAM` | `http://phaus-openhands_openhands_1:8000` | Upstream Agent Canvas URL |
| `DOCKER_PROXY_URL` | `http://phaus-openhands_docker-proxy_1:2375` | Scoped Docker socket proxy URL |
| `TARGET_CONTAINER` | `phaus-openhands_openhands_1` | Only container allowed for status/logs/restart |
| `CONFIG_DIR` | `/config` | Shared directory for `state.json`, `openhands.env`, `features.json`, `config.toml` |
| `PROJECTS_DIR` | `/projects` | Read-only projects directory browsed by `/config/api/workspace` |
| `SHARED_GID` | `1000` | Group ID assigned to `openhands.env` and `config.toml` (mode `0640`) |
| `TRUST_PROXY_HEADERS` | `false` | Accept `X-Forwarded-Host` during CSRF Origin checks behind Umbrel `app_proxy` |
