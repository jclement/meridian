# mapsrv

Self-hosted OpenMapTiles vector tiles, Valhalla routing and Copernicus elevation, with API
keys and an operator console for usage, coverage and dataset refreshes.

## Quick start

Install [mise](https://mise.jdx.dev/) and have the `heavy` build launcher on your path.
Copy `deploy/.env.sample` to `.env`, set `MAPSRV_ADMIN_PASSWORD` to at least 16
characters and set `MAPSRV_TRUST_CLOUDFLARE=false` for the local listener.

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

1. Keep the stack files together. With the repository layout, run Compose from `deploy/`.
   For a standalone stack directory, place the source checkout in `./src` and set
   `MAPSRV_SRC_DIR=./src`. Keep the Compose file and `valhalla-entrypoint` beside `.env`.
2. Copy `.env.sample` to `.env` and restrict it to the operator. Set a password of at least
   16 characters and set `MAPSRV_PUBLIC_URL` to your HTTPS hostname. Set `TZ` for the
   monthly refresh schedule if the stack should use a timezone other than UTC.
3. Create a Cloudflare tunnel and assign its HTTPS hostname to `http://gateway:8080`.
   Set `TUNNEL_TOKEN` in `.env`. The tunnel starts once the gateway is healthy.
4. Build the local images and start the stack.

```sh
cd deploy
docker compose config --quiet
heavy docker compose --parallel 1 build gateway worker
docker compose up -d
```

**Trust Cloudflare headers only while the gateway publishes no host port.** The deploy stack
sets `MAPSRV_TRUST_CLOUDFLARE=true`. For loopback debugging, set it to `false`, set
`MAPSRV_PUBLIC_URL` to the loopback HTTP address, and start only `gateway worker valhalla`
with your port override.

Choose coverage in the **Coverage** page before building. The initial selection is North
America and is intended for a suitably sized server. Build **Elevation**, **Basemap**, then
**Routing** for the first refresh so Valhalla can embed route grades using the elevation data.
The Datasets page reports progress and streams logs. `/healthz` reports process health and
`/readyz` turns green once both archives and Valhalla are available.

If you enable caching at Cloudflare, include the full query string in the tile cache key,
bypass shared caching for requests using authorization headers, and respect the origin's
private and no-store directives. Changes made in the local admin UI invalidate the gateway
cache immediately. Already-cached URL-keyed tiles can remain available for their TTL.

### Operating the stack

The shared `./data` bind mount holds `mapsrv.db` and its WAL, downloaded inputs in
`sources/`, live and previous generations in `tiles/`, `elevation/`, and `valhalla/`,
and build scratch and logs in `builds/`. Keep this mount on one local filesystem so
generation renames stay atomic.

Use `docker compose ps` and `docker compose logs -f gateway worker valhalla tunnel` to
inspect the stack. A healthy gateway with no public response points to the tunnel or DNS.
If `/healthz` responds and `/readyz` returns 503, check the dataset status and Valhalla logs.

Back up `./data` with the gateway and worker stopped so the SQLite WAL and generation
pointers form a consistent snapshot. Keep a copy off the host and store the tunnel token
and admin password separately. Before deploying an update, keep the current image tags
and a backup, check out the intended revision in the source directory, rebuild the local
images and recreate the services. The gateway, worker and Valhalla opt out of Watchtower.
If you lose the admin password, set a new one in `.env` and recreate the gateway. This
invalidates the existing admin cookies.

Failed sign-ins are capped at five per IP and 30 globally per minute. Repeated failed
attempts from several IPs can temporarily block a legitimate admin login. The admin
account shares one session generation, so signing out in one browser signs out every
admin browser.

## Configuration

| Environment variable | Default | Purpose |
|---|---|---|
| `MAPSRV_ADMIN_PASSWORD` | Required for serve, 16+ characters | Password for the `admin` account |
| `MAPSRV_PUBLIC_URL` | `http://localhost:8080` | Client-visible URL for generated asset links and admin origin |
| `MAPSRV_LISTEN` | `:8080` | Gateway listen address |
| `MAPSRV_DATA_DIR` | `/data` | State directory in the process. Local dev uses `./data` |
| `MAPSRV_VALHALLA_URL` | `http://valhalla:8002` | Valhalla upstream |
| `MAPSRV_TRUST_CLOUDFLARE` | `true` in Compose, `false` in the binary | Trust Cloudflare client IP and country headers |
| `MAPSRV_SESSION_SECRET` | Generated in SQLite | Optional admin cookie signing secret |
| `MAPSRV_WORKER_THREADS` | `8` | Worker tool concurrency |
| `MAPSRV_WORKER_JAVA_XMX` | `16g` | Planetiler Java heap, with headroom under the worker limit |
| `MAPSRV_WORKER_MEMORY_LIMIT` | `22g` in Compose | Worker container memory cap |
| `MAPSRV_LOG_LEVEL` | `info` | Structured log level |
| `MAPSRV_HOST_DATA_DIR` | `./data` relative to `deploy/` | Compose bind-mount source |
| `MAPSRV_SRC_DIR` | `..` | Source checkout relative to the Compose file |
| `MAPSRV_VALHALLA_THREADS` | `8` | Valhalla service worker count in Compose |
| `MAPSRV_IMAGE_VERSION` | `dev` | Version embedded by Compose image builds |
| `TZ` | `UTC` in Compose | Timezone for cron schedules |
| `TUNNEL_TOKEN` | Empty | Cloudflare token for the `tunnel` service |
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
