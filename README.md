# meridian

Self-hosted OpenMapTiles vector tiles, Valhalla routing, Copernicus elevation and OSM
geocoding, with API keys and an operator console for usage, coverage and dataset refreshes.

## Public status

Open the instance root for live service health, published coverage, refresh progress and
aggregate gateway traffic. The page also includes copyable client examples. The keyless
`/api/v1/status` endpoint serves the same data from a snapshot refreshed every 30 seconds.
Operators sign in at `/admin/` for detailed usage and job logs. [Status API](AGENTS.md#status)

## Docker Compose quick start

Use the stack files in [deploy](deploy). Copy `.env.sample` to `.env` and restrict access to
that file. Set `MERIDIAN_ADMIN_PASSWORD` to at least 16 characters and
`MERIDIAN_PUBLIC_URL` to your HTTPS hostname. In Cloudflare, point the tunnel's public
hostname at `http://gateway:8080` and put the connector token in
`MERIDIAN_TUNNEL_TOKEN`.

```sh
cd deploy
docker compose config --quiet
docker compose pull
docker compose up -d
```

The gateway and worker images come from GHCR. Compose uses `edge` by default, published
on pushes to `main`. Set `MERIDIAN_IMAGE_TAG` to a release version such as `0.1.0` to pin
both images. The first publication owner must make both GHCR packages public to enable
anonymous pulls. [GHCR package visibility](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry)

**Trust Cloudflare headers only while the gateway publishes no host port.** The deploy stack
sets `MERIDIAN_TRUST_CLOUDFLARE=true`. For loopback debugging, set it to `false`, set
`MERIDIAN_PUBLIC_URL` to the loopback HTTP address, and start only `gateway worker valhalla`
with your port override.

Choose coverage in the **Coverage** page before building. The initial selection is North
America and is intended for a suitably sized server. Build **Elevation**, **Basemap**, then
**Routing** for the first refresh so Valhalla can embed route grades using the elevation data. Build **Geocode** whenever
you need place search or reverse geocoding. It reuses the cached OSM extract.
Datasets and the Overview status cards show the current job step, elapsed time, and progress.
The ETA estimates when the current phase will finish and appears once there is enough
measured progress. Open the job log on Datasets for live tool output. `/healthz` reports
process health and `/readyz` turns green once both archives and Valhalla are available.

If you enable caching at Cloudflare, include the full query string in the tile cache key,
bypass shared caching for requests using authorization headers, and respect the origin's
private and no-store directives. Changes made in the local admin UI invalidate the gateway
cache immediately. Already-cached URL-keyed tiles can remain available for their TTL.

Use **API keys** in the admin console to disable a credential temporarily or delete it
permanently. Deleting from the console takes effect immediately at the gateway. From a
shell with access to the installation's data directory, run `meridian admin delete-key KEY_ID`.
Shell deletion takes effect at the gateway within about 10 seconds as cached entries expire.
Historical traffic stays in the Overview totals and appears under **Deleted key**.

## Sizing

For North America, plan for 8–16 vCPUs, 32 GiB RAM, and a 500 GB NVMe volume. Dataset storage
is estimated at 83–125 GB with geocoding and 255–310 GB during a refresh. Budget about
81 GB of free space for geocode build scratch with a 20 GB source extract.
These are planning estimates. The [design](DESIGN.md#measured-monaco-smoke-build)
records measured results for
Monaco, Delaware and Alberta. The default worker limit is 22 GiB and the
Planetiler heap is 16 GiB.

Elevation logs report the worker counts used for HGT conversion, terrain patches and
overview merges. The default allows up to eight workers per phase. Smaller memory caps
can reduce raster concurrency, and higher raster concurrency uses more temporary disk.

## Geocoding

Build `geocode` from Datasets or with `meridian admin build geocode`. The worker publishes
a read-only SQLite index for the chosen OSM coverage. The Datasets page offers **Search
places** once a generation is published. With a key scoped to `geocode`, clients can call
`GET /geocode/v1/search?q=Banff` and `GET /geocode/v1/reverse?lat=51.176&lon=-115.57`.
Responses use Photon-shaped GeoJSON. The default index covers named places and POIs,
named streets, and named hiking routes. Set `MERIDIAN_GEOCODE_ADDRESSES=1` in the
Compose `.env`, recreate the worker, and rebuild geocode to include house numbers and
streets. Geocoding is optional for gateway readiness.
See the [client API guide](AGENTS.md#geocoding) for limits and examples.

## Map and elevation attribution

Show **© OpenStreetMap contributors** on maps, and **© OpenMapTiles** when using the bundled
styles. Attribute elevation and terrain as **Copernicus DEM © DLR / Airbus, provided under
COPERNICUS by the European Union and ESA**. Keep the MapLibre attribution control enabled.
The [API guide](AGENTS.md) gives client integration examples, and [asset notices](assets/LICENSES.md)
cover redistribution.

## Local development

Install [mise](https://mise.jdx.dev/) and put the `heavy` build launcher on your path.
Copy `deploy/.env.sample` to the repository root as `.env`, set a development admin
password, and set `MERIDIAN_TRUST_CLOUDFLARE=false`.

```sh
mise trust
mise run setup
mise run dev
```

Sign in at `http://localhost:8080/admin/` as `admin`. To build the Compose images locally,
run `mise run docker:build`. Use `deploy/docker-compose.build.yml` as an override when
starting the stack with those images. If you keep the source under the stack directory
in `./src`, set `MERIDIAN_SRC_DIR=./src`.

## Operating the stack

The shared `./data` bind mount holds `meridian.db` and its WAL, downloaded inputs in
`sources/`, live and previous generations in `tiles/`, `elevation/`, `valhalla/`, and `geocode/`,
and build scratch and logs in `builds/`. Keep this mount on one local filesystem so
generation renames stay atomic.

Queue dataset refreshes and inspect the queue using the local CLI. Run these commands
from the Compose directory. The worker processes one job at a time.

```sh
docker compose exec worker meridian admin build elevation
docker compose exec worker meridian admin jobs --limit 10
docker compose exec worker meridian admin cancel JOB_ID
docker compose exec worker meridian admin datasets
```

`admin build` prints the queued job ID. `admin cancel` cancels a queued job or requests
that the worker stop a running job before publication. The default refresh order is `elevation`, `basemap`,
`routing`, then `geocode`. The optional
`--action rollback` queues a switch to the previous generation. `jobs` and `datasets`
also accept `--json`. The text reports show dates and ETAs in UTC.

To use a faster OSM extract mirror, set `MERIDIAN_OSM_MIRRORS` in the Compose `.env` and
recreate the gateway and worker to apply it.

```dotenv
MERIDIAN_OSM_MIRRORS=north-america=https://download.openstreetmap.fr/extracts/north-america-latest.osm.pbf
```

Use comma-separated `<geofabrik-region-id>=<https URL>` entries to configure more regions.
The Geofabrik index still supplies coverage and polygons. Unlisted regions fetch their
PBFs from Geofabrik. Each URL has its own download cache. Mirror source dates come from
the mirror's `Last-Modified` header. The job log records the full mirror URL, and the
published dataset detail shows its source hosts.

If publication fails after validation, fix the reported error and run
`docker compose exec worker meridian admin retry-publish JOB_ID`, or open the failed job
in the console and select **Retry publish**. This queues the same job ID for publication
of the retained output. Retained work expires after seven days or when a newer generation
of that dataset publishes. Job logs are available in the console.

Use `docker compose ps` and `docker compose logs -f gateway worker valhalla tunnel` to
inspect the stack. A healthy gateway with no public response points to the tunnel or DNS.
If `/healthz` responds and `/readyz` returns 503, check the dataset status and Valhalla logs.

Back up `./data` with the gateway and worker stopped so the SQLite WAL and generation
pointers form a consistent snapshot. Keep a copy off the host and store the tunnel token
and admin password separately. Before deploying an update, record the current image tag and take a backup. Set the new
`MERIDIAN_IMAGE_TAG`, pull both images, and recreate the services. The gateway, worker and Valhalla opt out of Watchtower.
If you lose the admin password, set a new one in `.env` and recreate the gateway. This
invalidates the existing admin cookies. When upgrading a pre-release installation from
before the rename, stop the stack and back up the data directory before renaming the old
SQLite database to `meridian.db` along with any matching WAL and SHM files. Update the
environment names and issue fresh `mrd_` keys for clients.

Failed sign-ins are capped at five per IP and 30 globally per minute. Repeated failed
attempts from several IPs can temporarily block a legitimate admin login. The admin
account shares one session generation, so signing out in one browser signs out every
admin browser.

## Configuration

| Environment variable | Default | Purpose |
|---|---|---|
| `MERIDIAN_ADMIN_PASSWORD` | Required for serve, 16+ characters | Password for the `admin` account |
| `MERIDIAN_PUBLIC_URL` | `http://localhost:8080` | Client-visible URL for generated asset links and admin origin |
| `MERIDIAN_LISTEN` | `:8080` | Gateway listen address |
| `MERIDIAN_DATA_DIR` | `/data` | State directory in the process. Local dev uses `./data` |
| `MERIDIAN_VALHALLA_URL` | `http://valhalla:8002` | Valhalla upstream |
| `MERIDIAN_TRUST_CLOUDFLARE` | `true` in Compose, `false` in the binary | Trust Cloudflare client IP and country headers |
| `MERIDIAN_SESSION_SECRET` | Generated in SQLite | Optional admin cookie signing secret |
| `MERIDIAN_WORKER_THREADS` | `8` | Worker tool concurrency |
| `MERIDIAN_WORKER_JAVA_XMX` | `16g` | Planetiler Java heap, with headroom under the worker limit |
| `MERIDIAN_WORKER_MEMORY_LIMIT` | `22g` in Compose | Worker container memory cap |
| `MERIDIAN_OSM_MIRRORS` | Empty | Comma-separated Geofabrik region IDs and HTTPS PBF mirror URLs |
| `MERIDIAN_GEOCODE_ADDRESSES` | `0` | Set to `1` to include addresses on the next geocode build |
| `MERIDIAN_LOG_LEVEL` | `info` | Structured log level |
| `MERIDIAN_HOST_DATA_DIR` | `./data` relative to `deploy/` | Compose bind-mount source |
| `MERIDIAN_SRC_DIR` | `..` | Source checkout relative to the Compose file |
| `MERIDIAN_VALHALLA_THREADS` | `8` | Valhalla service worker count in Compose |
| `MERIDIAN_IMAGE_TAG` | `edge` | GHCR tag for both images |
| `MERIDIAN_TZ` | `UTC` in Compose | Timezone for cron schedules |
| `MERIDIAN_TUNNEL_TOKEN` | Empty | Cloudflare token for the `tunnel` service |
| `MERIDIAN_BUILD_VERSION`, `MERIDIAN_BUILD_COMMIT`, `MERIDIAN_BUILD_DATE` | Derived from Git and the clock for local binary builds | Optional build metadata overrides |
| `MERIDIAN_ADMIN_DEV_UPSTREAM` | `http://localhost:8080` | Gateway origin for Vite's development proxy |
| `MERIDIAN_BROWSER_TEST_DATA` | Temporary directory | Override the Chromium smoke test's disposable DB path |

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
| `build` | Build `bin/meridian` |
| `snapshot` | Produce unpublished GoReleaser archives in `dist` and local images when Docker is available |
| `docker:build` | Build local gateway and worker Docker images |
| `test:e2e` | Build Monaco through the Docker worker and fetch one result per API group |
| `dev:reset` | Remove local dev data and build artifacts after confirmation |
| `release` | Interactive version tag and push |

## License

MIT. See [LICENSE](LICENSE) and [asset licenses](assets/LICENSES.md).
