# mapsrv

Self-hosted OpenMapTiles vector tiles, Valhalla routing and Copernicus elevation, with API
keys and an operator console for usage, coverage and dataset refreshes.

## Quick start

Install [mise](https://mise.jdx.dev/) and have the `heavy` build launcher on your path.
Copy `deploy/.env.sample` to `.env` and set `MAPSRV_ADMIN_PASSWORD` for your local gateway.

```sh
mise trust
mise run setup
mise run dev
```

Sign in at `http://localhost:8080/admin/` as `admin`. Use the API keys page to create a key,
or provision one in the same database from a terminal:

```sh
MAPSRV_DATA_DIR=./data mise exec -- ./bin/mapsrv admin create-key --name local --groups tiles,routing,elevation
```

The gateway starts with an empty data directory. Build datasets through the Docker worker.
See [AGENTS.md](AGENTS.md) for client examples and [DESIGN.md](DESIGN.md) for architecture.

## Deploy with Docker Compose

Copy `deploy/.env.sample` to `deploy/.env`. Set a strong `MAPSRV_ADMIN_PASSWORD` and set
`MAPSRV_PUBLIC_URL` to the HTTPS hostname you will use. Set `TZ` if monthly refreshes should
follow a timezone other than UTC. The data directory should be on the same local filesystem
for the gateway and worker. See the sizing estimates in [DESIGN.md](DESIGN.md).

```sh
cd deploy
heavy docker compose --parallel 1 build gateway worker
docker compose up -d gateway worker valhalla
```

Compose starts with no host ports. For Cloudflare ingress, configure the tunnel's HTTPS
hostname to point to `http://gateway:8080`, set `TUNNEL_TOKEN` and
`MAPSRV_TRUST_CLOUDFLARE=true`, then run `docker compose --profile tunnel up -d`. For a
local-only deployment, use a Compose override publishing the gateway on loopback and set
`MAPSRV_PUBLIC_URL` to that HTTP address.

Choose coverage in the **Coverage** page before building. The initial selection is North
America and is intended for a suitably sized server. Build **Elevation**, **Basemap**, then
**Routing** for the first refresh so Valhalla can embed route grades using the elevation data.
The Datasets page reports progress and streams logs. `/healthz` reports process health and
`/readyz` turns green once both archives and Valhalla are available.

If you enable caching at Cloudflare, include the full query string in the tile cache key and
bypass shared caching for requests using authorization headers. Key revocation takes effect at
the gateway immediately. Already-cached URL-keyed tiles can remain available for their TTL.

## Configuration

| Environment variable | Default | Purpose |
|---|---|---|
| `MAPSRV_ADMIN_PASSWORD` | Required for serve | Password for the `admin` account |
| `MAPSRV_PUBLIC_URL` | `http://localhost:8080` | Client-visible URL for generated asset links and admin origin |
| `MAPSRV_LISTEN` | `:8080` | Gateway listen address |
| `MAPSRV_DATA_DIR` | `/data` | State directory in the process. Local dev uses `./data` |
| `MAPSRV_VALHALLA_URL` | `http://valhalla:8002` | Valhalla upstream |
| `MAPSRV_TRUST_CLOUDFLARE` | `false` | Trust Cloudflare client IP and country headers |
| `MAPSRV_SESSION_SECRET` | Generated in SQLite | Optional admin cookie signing secret |
| `MAPSRV_WORKER_THREADS` | Available cores | Worker tool concurrency |
| `MAPSRV_WORKER_JAVA_XMX` | `16g` | Planetiler Java heap |
| `MAPSRV_LOG_LEVEL` | `info` | Structured log level |
| `MAPSRV_HOST_DATA_DIR` | `./data` relative to `deploy/` | Compose bind-mount source |
| `MAPSRV_VALHALLA_THREADS` | `2` | Valhalla service worker count in Compose |
| `MAPSRV_IMAGE_VERSION` | `dev` | Version embedded by Compose image builds |
| `TZ` | `UTC` in Compose | Timezone for cron schedules |
| `TUNNEL_TOKEN` | Empty | Cloudflare tunnel token when using the `tunnel` profile |
| `VERSION`, `COMMIT`, `BUILD_DATE` | Derived from Git and the clock | Optional binary build metadata overrides |
| `MAPSRV_ADMIN_DEV_UPSTREAM` | `http://localhost:8080` | Gateway origin for Vite's development proxy |
| `MAPSRV_BROWSER_TEST_DATA` | Temporary directory | Override the Chromium smoke test's disposable DB path |

Policies, schedules, coverage, service limits and retention settings live in SQLite and are
editable from the console. Routing service limits apply with the next routing build.

## Tasks

| Task | Purpose |
|---|---|
| `setup` | Fetch Go modules and install the locked npm dependencies |
| `dev` | Build the embedded app and start a local gateway |
| `fmt` | Format Go source |
| `lint` | Check Go formatting and vet |
| `test` | Run Go tests with the race detector |
| `web:build` | Bundle the React interface |
| `web:check` | Run the TypeScript typecheck and Vitest tests |
| `web:e2e` | Exercise the embedded console in Chromium |
| `check` | Lint, test, typecheck and build |
| `build` | Build `bin/mapsrv` |
| `snapshot` | Build a versioned binary in `dist` |
| `docker:build` | Build local gateway and worker Docker images |
| `test:e2e` | Build Monaco through the Docker worker and fetch one result per API group |
| `dev:reset` | Remove local dev data and build artifacts after confirmation |
| `release` | Interactive version tag and push |

## License

MIT. See [LICENSE](LICENSE) and [asset licenses](assets/LICENSES.md).
