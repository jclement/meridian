# meridian — design

A self-hosted map backend for Jeff's other apps: vector tiles, turn-by-turn routing and
elevation and geocoding, behind API keys, with an admin UI that shows usage and runs data refreshes.
Deployed as a Docker Compose stack on one VM, exposed through a Cloudflare tunnel.
Initial coverage: North America.

This document is the spec for the first build. Where it says **must**, that is a decision
already made with Jeff; where it says **suggest**, the implementer may choose otherwise and
record why here.

## 1. Decisions (made with Jeff, 2026-12-14)

1. **Vector tiles only.** No server-side raster rendering. Clients use MapLibre GL (web) or a
   MapLibre/Mapbox mobile SDK. meridian therefore must also serve what a vector client needs:
   style JSON, glyphs (fonts) and sprites. Raster can be added later as a sidecar.
2. **Lightweight built-in geocoder.** SQLite FTS5 and R*Tree index OSM places, POIs,
   streets, hiking routes and limited administrative boundaries. Address indexing is opt-in. Photon remains the upgrade path.
3. **Routing: Valhalla.** Its native API is passed through; an OSRM-compatible route endpoint
   is provided via Valhalla's `format=osrm`.
4. **Elevation: Copernicus GLO-90 (90 m).** Used three ways: Valhalla's elevation data (route
   grades, `/height`), a raster-DEM terrain tileset for hillshade/3D, and a point/line
   elevation API.
5. **Go** for everything we write: one module, one binary with subcommands (`meridian serve`,
   `meridian worker`, `meridian admin …`). SQLite via `modernc.org/sqlite` (CGO off).
6. **Admin auth:** username `admin`, password from `MERIDIAN_ADMIN_PASSWORD`. No users table.
7. **Docker Compose**, behind a Cloudflare tunnel (cloudflared runs in the stack). No ports
   published to the internet by default.
8. **Standards-compatible APIs** wherever a standard exists (XYZ tiles, TileJSON 3.0,
   MapLibre style spec, Valhalla API, OSRM route v1, Open-Elevation lookup).
9. **`/AGENTS.md`** in the repo explains to an AI agent how to consume every API, and the
   running server serves the same file at `GET /AGENTS.md` (with the public base URL filled in).

## 2. Architecture

```
            Cloudflare (edge cache for tiles/fonts/styles)
                         │  tunnel
┌────────────────────────┼─────────────────────────────────────────────┐
│ compose                ▼                                             │
│  cloudflared ──► meridian serve (:8080)                                │
│                   ├─ /tiles, /styles, /fonts, /sprites  ◄─ PMTiles   │
│                   ├─ /route, /valhalla/*, /osrm/*  ──► valhalla:8002 │
│                   ├─ /elevation, /api/v1/lookup    ──► valhalla:8002 │
│                   ├─ /admin (embedded SPA) + /admin/api              │
│                   └─ SQLite /data/meridian.db (keys, stats, jobs)      │
│                                                                      │
│  meridian worker   ── polls jobs table, builds datasets into /data     │
│                     (planetiler, osmium, valhalla_build_*, gdal)     │
│                                                                      │
│  valhalla        ── valhalla_service on /data/valhalla/current,      │
│                     restarted by a tiny supervisor on routing or HGT generation flip│
└──────────────────────────────────────────────────────────────────────┘
                     shared volume: ./data  (bind mount)
```

- **`meridian serve`** (image `ghcr.io/jclement/meridian`, Alpine): all public HTTP,
  auth, rate limiting, stats, admin UI. Reads PMTiles directly with
  `github.com/protomaps/go-pmtiles` (no tile server process). Reverse-proxies routing and
  elevation to Valhalla.
- **`meridian worker`** (image `ghcr.io/jclement/meridian-worker`, based on the official
  Valhalla image plus a JRE + Planetiler jar, `osmium-tool`, GDAL, `pmtiles` CLI): long-lived,
  polls the `jobs` table, runs builds. It never serves traffic. Keeping heavy tools out of the
  serve image keeps the internet-facing container small.
- **valhalla** (official image, `ghcr.io/valhalla/valhalla`): serves from
  `/data/valhalla/current` (a symlink). A small entrypoint script watches
  `/data/valhalla/GENERATION` and restarts `valhalla_service` when it changes. Brief routing
  downtime on swap is acceptable in v1; the gateway returns 503 with `Retry-After` while
  Valhalla is unready.
- No Docker socket is mounted anywhere. Coordination is only through the shared SQLite file
  (WAL mode) and the `./data` filesystem.

## 3. Data layout

```
data/
  meridian.db                       SQLite (WAL)
  sources/                        downloaded inputs (cache, reusable between builds)
    osm/<extract>.osm.pbf
    dem/copernicus-90/<tile>.tif
  builds/<job-id>/                scratch and retained validated output
  tiles/
    basemap/<generation>.pmtiles
    basemap/current -> <generation>.pmtiles
  valhalla/
    <generation>/valhalla_tiles.tar (+ config)
    current -> <generation>
    GENERATION
  elevation/
    <generation>/terrain.pmtiles
    <generation>/hgt/…            gzip-compressed Skadi HGT, resampled from GLO-90
    current -> <generation>       one pointer activates both terrain and HGT
  geocode/
    <generation>/geocode.db       SQLite FTS5 and R*Tree index
    current -> <generation>
  assets/                         styles, glyph PBFs, sprites (seeded from the image)
```

A *generation* is an ISO timestamp + short id. **Atomic publish:** a build writes into
`builds/<job>/`, validates, moves the result to `<generation>`, flips the `current` symlink
(rename of a temp symlink), syncs the directory and records the generation in SQLite.
A catalog write error after the flip is retried from the live symlink. Each subsequent job
reconciles the symlinks with the catalog before making any publish or rollback decision. The serve process reopens the
PMTiles archives and the geocoder when it sees a new generation (poll the DB or the symlink target, every ~10 s).
Keep the previous generation until the next successful build (rollback = flip the symlink
back, exposed as an admin action), then delete older ones.

## 4. Datasets and the refresh workflow

**Coverage** is a set of Geofabrik extracts chosen in the admin UI (from
`https://download.geofabrik.de/index-v1.json`, shown as polygons on a map). Default:
`north-america`. If several are chosen they are merged with `osmium merge` into one PBF.

**Datasets** (each a row in `datasets`, each independently refreshable):

| Dataset | Inputs | Build | Output |
|---|---|---|---|
| `basemap` | coverage PBF | Planetiler, OpenMapTiles schema, z0–14 | `tiles/basemap/*.pmtiles` |
| `routing` | coverage PBF + elevation HGT | `valhalla_build_config`, `valhalla_build_admins`, `valhalla_build_timezones`, `valhalla_build_tiles`, `valhalla_build_extract` | `valhalla/<gen>/` |
| `elevation` | Copernicus GLO-90 tiles intersecting coverage polygons | GDAL → (a) 3601×3601 gzip-compressed Skadi HGT for Valhalla, (b) Mapbox Terrain-RGB raster-DEM tiles z0–11 (512 px suggested) → PMTiles | `elevation/<gen>/{hgt/,terrain.pmtiles}` |
| `geocode` | coverage PBF | Osmium filter/export → SQLite FTS5 and R*Tree | `geocode/<gen>/geocode.db` |

Dependency: `routing` uses the current `elevation` output if present (grades and `/height`);
building elevation first is the default order for a full refresh.

**Freshness:** each dataset has a schedule (cron expression, default monthly, 1st at 03:00
local), a "build now" button, and shows: current generation, OSM data timestamp (from the PBF
header `osmosis_replication_timestamp` or the download's `Last-Modified`), build duration, size on
disk, and age. OSM downloads are conditional (ETag / `If-Modified-Since`) and cached by URL.
If the source hasn't changed and the dataset is current, a scheduled build is skipped and logged.
Geofabrik, mirror and Copernicus source requests retry timeouts, broken connections, HTTP 408/429,
and server errors up to five attempts. Delays grow exponentially with jitter and honor
`Retry-After` within a five-minute wait budget. A job logs each retry, and cancellation
interrupts requests and waits. Interrupted transfers discard their incomplete temporary file.

`MERIDIAN_OSM_MIRRORS` maps Geofabrik region IDs to HTTPS PBF URLs for size checks and
downloads. The gateway and worker validate entry syntax at startup and resolve selected IDs
using the usual Geofabrik index and coverage polygons. Mirrors give their source timestamp
through `Last-Modified`. The job logs the configured mirror URL. The build fingerprint
includes any mirror URLs so a source switch can publish updated provenance even when
the extract contents match. Generation metadata records the unique source hostnames
for the admin dataset detail.

**Jobs** table: queued → running → succeeded / failed / cancelled, with numbered steps
(`download`, `merge`, `build`, `validate`, `publish`), a log file under
`data/builds/<job>/job.log` streamed to the admin UI (SSE), and cancel support. One job runs
at a time (builds are RAM-hungry). A job that is `running` when the worker starts is marked
failed on startup. Elevation skips the OSM merge step. A rollback has only the publish step.

The local operator CLI uses the shared SQLite queue and catalog. `admin build DATASET`
uses the same transition as the console, `admin jobs` reads progress and ETA,
`admin cancel JOB_ID` requests cancellation before publication, and
`admin datasets` lists current and previous generations. A retained job is requeued
under its original ID by `admin retry-publish JOB_ID`. The console passes the same
operation to the existing session- and origin-protected dataset build POST.

The worker stores each step's start time and the latest count, optional total, unit, label and
sample time in the jobs row. It batches snapshots to one SQLite write per two seconds and
flushes the latest sample before resetting progress at a step transition or finishing the job.
OSM downloads report bytes per extract using the GET response's content length when available.
Elevation counts cached DEM cells at the start, then tracks downloads, HGT conversion, terrain
patches and merged overviews. The subprocess log remains intact. Planetiler's first OSM pass
has no total. Its second pass weights nodes, ways and relations at 25%, 60% and 15%, respectively,
and labels the active element type. It redistributes the weight of any empty element type
proportionately. Sort reports completed chunks. Archive progress uses encoded features, then
shows indeterminate tile writing and PMTiles finalization. Valhalla labels six stages and shows tile-building counts or percentages
when its log provides them. OSM merge, validation and publication have no numeric total.

The admin API estimates the finish of the current measured phase from an exponentially
weighted moving average of consecutive samples. The rate resets when the phase changes.
A forecast needs a known total, a positive rate, at least 30 seconds in the phase and at least
2% completed. Datasets and Overview refresh through their existing polling queries, and log
streaming continues over SSE.

**Validation before publish** (must): basemap — the PMTiles header bounds intersect the
coverage and a known tile decodes; routing — start a temporary `valhalla_service` on a spare
port (or use `valhalla_run_route`) and route between two points inside coverage;
elevation — sample a known point and get a plausible value. Failure leaves `current`
untouched.

**Publish recovery:** the worker records the immutable generation and its build metadata
immediately after validation. A filesystem checkpoint can recover the plan after a restart
if SQLite could not record it. Publication retries resume durable moves and activate the
same generation through the regular atomic pointer flip and catalog reconciliation.
The worker retains validated work and excludes any partially moved artifact from normal
pruning. It disables retry before deleting the retained output after seven days or after
a newer generation of that dataset publishes. The retention sweep runs on startup,
periodically while the worker is idle, and after successful publication. It protects
current and previous generations. Unvalidated failures still discard build scratch.

**Disk guard:** compare free space with the build's new allocations before downloading.
Routing budgets for approximately two new graph copies and the PBF and merge scratch. The
larger of observed graph sizes and a PBF-based estimate sets the graph budget. Elevation
reserves download space only for uncached DEM inputs. It also budgets output for all
selected cells and scratch for the active raster workers and staged overview contributions.
The total routing budget includes current
and previous graphs, which already occupy disk.

**Elevation concurrency:** HGT jobs come from the Copernicus land tile catalog, with a
private scratch directory per cell and GDAL auxiliary metadata disabled for HGT output.
The worker converts HGT cells, renders terrain patches and merges independent overview
tiles in bounded pools. `MERIDIAN_WORKER_THREADS` is the maximum for each pool. The memory
budget reserves 512 MiB per HGT worker, 1.5 GiB per terrain worker, and 1 GiB for the
worker process and other overhead. Each GDAL process gets a 128 MiB block cache. The
terrain pool runs one tiler process per patch. Copernicus cells have different
longitude spacing by latitude. The worker builds shared VRTs for aligned native
grids to keep each source cell's original samples. Each patch warps Float32
metres with cubic spline interpolation to the EPSG:3857 grid for 512-pixel
z11 tiles (38.21851414258813 m per pixel). The output bounds snap outward to whole
tiles within the patch. The cutline follows the coverage boundary so the interpolation
kernel has source samples across patch edges. Warp coordinates use the exact
transform on each side of those edges. Where the kernel crosses a change in native
longitude spacing, the worker evaluates each participating row on its own grid
before combining the rows. Skadi HGT uses the same native sources and join handling
with bilinear interpolation. Point and profile responses retain their existing
format and units, with heights derived from the corrected HGT samples.
Terrain heights are rounded to half a metre before Terrain-RGB encoding, and
the z11 tiler reads the encoded raster at its native resolution and tile alignment.
The tiler still builds z0–10 overviews with nearest-neighbor RGB sampling.
The disk preflight reserves 6 GiB per active terrain patch. The worker discards
the metres raster after encoding to keep peak scratch use down.
SQLite stages overview contributions in
scratch so they can be composited in the original patch order before filling transparent
pixels with the encoding for sea level.

The geocode builder filters OSM by supported place, POI, highway, administrative and
hiking tags while retaining referenced geometry. Osmium combines those tag rules with
OR. The importer checks names and compound tag requirements before creating rows.
`MERIDIAN_GEOCODE_ADDRESSES=1` enables address filtering and indexing for the next
published generation. The default build skips the address filter. Osmium streams
GeoJSON sequences through a sparse disk-backed node-location index. The worker assigns OSM categories, ranks features by type, population
and linked Wikidata or Wikipedia, and keeps in-polygon representative points for areas.
It looks up simplified level 2, 4, 6 and 8 admin and settlement geometries using R*Tree
and point-in-polygon. City context comes first from a containing settlement polygon,
then from a municipal boundary, then from the nearest city, town or village within
40 km. Municipal levels depend on the country and, in Canada, the province. Alberta
cities are level 6 and their districts are level 8. A subdivision's ISO 3166-2 tag
supplies the country when the national boundary is missing from an extract.
[OSM Canada admin levels](https://wiki.openstreetmap.org/wiki/Canada_admin_level),
[OSM subdivision codes](https://wiki.openstreetmap.org/wiki/Key%3AISO3166-2).

Context assignment keeps feature ID order and one SQLite writer. It caches
quarter-degree cell membership and nearby settlements separately from the
changing administrative tags. Two least-recently-used caches have estimated
budgets of 256 MiB for cell data and 768 MiB for prepared shapes. Cells retain
shape IDs and containment results, so a cell cannot keep an evicted geometry
alive. The shape weights include headroom for spatial indexes allocated by
the geometry library. Shapes over 512 KiB of WKB use prepared point checks
directly. This avoids full polygon topology calculations along complex boundaries.

Named motorway through tertiary roads, residential and unclassified roads,
living streets and pedestrian streets collapse by normalized name and nearest settlement,
merging their extents. Named hiking relations produce one POI per relation, with a
representative point on a member way and an extent covering its available member ways. Where no settlement is nearby, the containing admin area or a small grid cell
keeps separate roads from being grouped across distant areas. Build progress shows source
bytes during filtering and exporting, then rows during context assignment and indexing.
The worker compacts and syncs the database, checks SQLite integrity, and checks that a
searchable feature intersects the extract footprint before publication.

## 5. Public HTTP API

All paths are under the public base URL (`MERIDIAN_PUBLIC_URL`, e.g. `https://maps.example.com`).
Every endpoint group has an access policy (§6). CORS is enabled for allowed origins.

### Public status

`GET /` serves the embedded public React entry. It polls the same-keyless JSON endpoint
`GET /api/v1/status` every 30 seconds. The gateway serializes an allowlisted snapshot into
memory at startup and at most every 30 seconds afterward. The request handler reads that
snapshot and uses the shared public IP token bucket with its cached rate. Responses carry
`Cache-Control: public, max-age=30`. A refresh failure retains the previous snapshot and
its original `generated_at`. Health and readiness probes have their own handlers.

| Object | Fields |
|---|---|
| Root | `version`, `base_url`, `state`, `generated_at`, `uptime_seconds`, `data_bytes`, `services`, `coverage`, `usage` |
| Service | `name`, `state`, `public`, nullable `next_refresh`, nullable `generation`, nullable `build` |
| Generation | `id`, nullable `built_at`, nullable `source_at` |
| Build | `phase`, nullable `percent`, nullable `eta` |
| Coverage | `service`, `regions`, `area_km2`, `outline`, `graticule`, `coastline` |
| Usage | `requests_today`, `requests_7d`, `requests_30d`, `tiles_served`, `routes_computed`, `elevation_samples`, `geocode_results`, `hourly` (`hour` and `requests`) |

Dates and chart buckets are Unix seconds. Services are `tiles`, `routing`, `elevation` and `geocode`
with `up`, `loading`, or `no_data` state. The overall state is `operational` when all required services
and any published geocoder are up, `degraded` when a published service is unavailable, and `loading` otherwise. Valhalla
health informs routing and the elevation lookup API. Tile health comes from the loaded
archives. Geocode health reflects its loaded SQLite generation. `source_at` is the extract timestamp for OSM and the DEM catalog's newest input
timestamp for elevation. Build forecasts use the job's current phase and a public phase label.

The map projects the published basemap footprint and embedded Natural Earth coastline into
Albers equal-area coordinates in a `0 0 720 410` SVG view box. It falls back to the terrain and then routing footprint. New builds
store source region names with their generation. Older generations can recover names from the
locally cached catalog when the configured polygons match the published footprint. Current
selections can diverge from published coverage while a refresh is pending.

Usage reads aggregate hourly rollups after they flush. Today starts at UTC midnight. The
7- and 30-day windows include the current hour. The sparkline has 168 buckets and includes
empty hours. Service units are successful tile bodies, route responses, measured elevation samples and returned geocode
features in the last 30 days. Counts start with the status migration and cover gateway traffic,
with edge-served responses outside the gateway's view. The public snapshot contains no traffic
dimensions, credentials, job logs, build errors, or local filesystem paths.

### Tiles (group `tiles`)
- `GET /tiles/{tileset}.json` — TileJSON 3.0.0. `tiles` URLs include the live generation
  as `v` for cache invalidation and carry the caller's `key` through. Bundled styles
  resolve their tile URLs through TileJSON. The tile handler always serves the current
  generation and uses `v` only as part of the caller's URL.
- `GET /tiles/{tileset}/{z}/{x}/{y}.{ext}` — `basemap` → `.mvt` (also accept `.pbf`),
  gzip-encoded as stored, `Content-Type: application/vnd.mapbox-vector-tile`;
  `terrain` → `.webp` or `.png` as built. 204 for an empty tile intersecting coverage, 404 outside. New builds attach a generation-specific
  coverage polygon. Older archives without one use the archive bounds.
- `Cache-Control: public, max-age=86400, stale-while-revalidate=604800`; `ETag` derived
  from the generation + tile id.

### Styles, fonts, sprites (group `tiles`)
- `GET /styles` — list. `GET /styles/{name}/style.json` — MapLibre style with `sources`,
  `glyphs` and `sprite` rewritten to this server's URLs (and the caller's key).
- Ship at least: a light, a dark and an "outdoor" style (hillshade from `terrain`) that are
  compatible with the OpenMapTiles schema **and whose licences allow redistribution**
  (e.g. OSM Bright/Positron/Dark Matter family from OpenMapTiles — check each licence and
  record it in `assets/LICENSES.md`; do not use MapTiler-only styles).
- `GET /fonts/{fontstack}/{range}.pbf` — glyph PBFs (Noto Sans family suggested, from
  openmaptiles/fonts). Comma-separated fontstacks fall back in order, up to eight families and 512 bytes.
- `GET /sprites/{name}{@2x}.{json,png}`.

### Routing (group `routing`)
- `POST|GET /valhalla/{action}` — pass-through to Valhalla for `route`, `optimized_route`,
  `sources_to_targets`, `isochrone`, `trace_route`, `trace_attributes`, `locate`, `height`,
  `status`. Requests pass through after auth parameters are stripped and `status` is made
  non-verbose. Matrices are capped at 400 source/target pairs in the gateway and generated
  Valhalla config, with any lower limits from Valhalla preserved.
  Deny anything else.
- `GET /osrm/route/v1/{profile}/{coords}` — OSRM-compatible: translate profile
  (`driving`/`car`→`auto`, `cycling`/`bike`→`bicycle`, `walking`/`foot`→`pedestrian`),
  coordinates, `steps`, `alternatives`, `overview`, `geometries` to a Valhalla request with
  `format=osrm`, return Valhalla's OSRM-shaped JSON. Enough for OSRM clients and
  MapLibre Navigation / Ferrostar-style SDKs.
- Guard rails: configurable max locations, max route distance, max isochrone contours/time
  (Valhalla's own `service_limits` in its config, set from meridian config).

### Elevation (group `elevation`)
- `GET /elevation/v1/point?lat=&lon=` → `{ "lat", "lon", "elevation_m" }`.
- `POST /elevation/v1/profile` — body `{ "points": [[lon,lat],…] }` or
  `{ "polyline6": "…" }`, optional `resample_m`; returns elevations and cumulative distance
  (backed by Valhalla `/height` with `range: true`).
- `GET|POST /api/v1/lookup` — Open-Elevation-compatible (`?locations=lat,lon|lat,lon`, or
  JSON body `{ "locations": [{ "latitude", "longitude" }] }`).
- The terrain tileset (`/tiles/terrain/…`) is the bulk alternative for clients that want to
  sample locally.

### Meta (always public)
- `GET /healthz` (process up), `GET /readyz` (datasets loaded + Valhalla reachable),
  `GET /AGENTS.md`, `GET /` — a small public landing page with a MapLibre map of the
  coverage using our own tiles (shows only if `tiles` is public, else a short text page).

### Errors
JSON `{ "error": { "code": "…", "message": "…" } }` with proper status codes
(401 missing/invalid key, 403 key not allowed for group/origin, 429 with `Retry-After`,
503 dataset not loaded / Valhalla restarting). Valhalla's own error bodies pass through on
`/valhalla/*`.

### Geocoding (group `geocode`)

`GET /geocode/v1/search` ranks a bounded set of FTS5 matches by BM25, exact name,
importance and optional proximity. Query and indexed text use lowercase, diacritic
folding and common North American abbreviations. An exact-name lookup and a
leading-name prefix lookup for places and administrative areas supplement the FTS
candidate scan. Complete terms can match contextual label words and the prefix can
match primary or alternate names. SQL applies layer and spatial filters before the
candidate limits. Coordinates add proximity candidates within a 10 km search box and
bias the final ranking. Single-character search uses that local R*Tree window.
A `bbox` is a hard filter and cannot cross the antimeridian
(180°). Clients can split those boxes into two requests.
`GET /geocode/v1/reverse` finds nearby representative points by great-circle distance
and can return an administrative or settlement fallback. It searches expanding
radii and reads up to 512 eligible features per box at each step. In dense areas this
can limit which nearby features are considered. Both endpoints return Photon-shaped
FeatureCollections. See [AGENTS.md](AGENTS.md#geocoding) for options and limits.

The gateway checks the `current` generation at most every ten seconds and opens it read-only
with two SQLite connections and 4 MiB of page cache per connection. Requests hold a
reference to their generation through the query, so new requests can use a published
index while in-flight requests finish on the old one. The `geocode` group
counts returned features. Geocoding has its own status card and is optional for readiness.

## 6. Access control

- **Endpoint groups:** `tiles`, `routing`, `elevation` and `geocode`. Each has a
  policy: `public` (no key needed; a key, if given, is still counted against) or `key`.
  Defaults: all `key`. Set in the admin UI; stored in SQLite.
- **API keys:** format `mrd_` + 32 random base62 chars. Only a SHA-256 hash and an 8-char
  prefix are stored; the full key is shown once at creation. Fields: name, note, groups
  allowed, allowed origins (exact or `*.example.com`; empty = any; checked against `Origin`
  then `Referer`), rate limit (requests/minute, default 600 for tiles-heavy use), enabled,
  created, last used, expires (optional).
- Key accepted from `?key=`, `Authorization: Bearer`, or `X-API-Key`. The query form is what
  makes style/tile URLs work in browsers.
- **Rate limiting:** in-memory token bucket per key, and per client IP for public access
  (configurable, default 1200/min). Client IP from `CF-Connecting-IP` only when
  `MERIDIAN_TRUST_CLOUDFLARE=true`, else the socket address.
- **Cache caveat (document it):** Cloudflare caches tile responses by full URL including the
  key, so revoking a key does not purge copies already at the edge until `max-age` expires.

## 7. Usage stats and the heatmap

Never write a row per tile request. The serve process aggregates in memory and flushes every
60 s (and on shutdown) into rollup tables:

- `usage_hourly(hour, key_id NULL=public, grp, status_class, country, requests, bytes)` —
  country from `CF-IPCountry` (when trusted), else `XX`.
  Deleting a key retains an anonymous row with the original ID so stored and pending usage
  keep their association. The dashboard labels that traffic as **Deleted key**.
- `tile_heat(day, z8_x, z8_y, requests)` — every tile request attributed to its z8 ancestor
  (higher z clamped; z<8 spread to its z8 children is unnecessary — attribute to the
  tile's centre). This is "what's being downloaded, where".
- `route_heat(day, z8_x, z8_y, requests)` — origin point of routing requests.
- `origin_country_daily(day, country, requests)` — "who is downloading from where".
- Retention: hourly rows 90 days, heat rows 365 days (configurable), pruned daily.

**Admin dashboard** shows: requests over time by group (stacked), by key (top N), status mix,
bytes served, a world map (our own vector tiles, dark style) with toggleable heatmap layers
(tile heat, route heat; time window selector: 24 h / 7 d / 30 d / all), a choropleth or ranked
list of requester countries, and the coverage polygons + dataset status cards (generation,
data age, size, next scheduled refresh).

## 8. Admin UI

- At `/admin`, a React + Vite + Tailwind v4 SPA embedded with `//go:embed` (house style: dense,
  good-looking; see Jeff's `web-apps` conventions). JSON API under `/admin/api/*`.
- Login form → `admin` + `MERIDIAN_ADMIN_PASSWORD` (constant-time compare), signed session
  cookie (`HttpOnly`, `Secure` when the public URL is https, `SameSite=Strict`), 7-day
  expiry, signing key from `MERIDIAN_SESSION_SECRET` (generated and persisted in the DB if
  unset). The password must contain at least 16 characters. Failed-login throttling applies
  per IP and across all clients. Signing out advances a persisted session generation and
  invalidates all existing admin cookies.
- Pages: **Dashboard** (§7), **Datasets** (status, schedule editor, build now, rollback, job
  history with live log), **Coverage** (Geofabrik region picker on a map; shows estimated
  download size and estimated disk/RAM for the selection), **API keys** (create/edit/disable/delete,
  per-key usage sparkline), **Access** (per-group public/key policy, rate limits, CORS),
  **System** (disk free per data dir, memory, Valhalla status, versions, config summary).
- `meridian admin create-key --name … --groups tiles,routing` and
  `meridian admin delete-key <id>` CLI for scripting.

## 9. Configuration (environment)

| Var | Default | Notes |
|---|---|---|
| `MERIDIAN_ADMIN_PASSWORD` | — (required) | admin login |
| `MERIDIAN_PUBLIC_URL` | `http://localhost:8080` | used in TileJSON, styles, AGENTS.md |
| `MERIDIAN_LISTEN` | `:8080` | |
| `MERIDIAN_DATA_DIR` | `/data` | |
| `MERIDIAN_VALHALLA_URL` | `http://valhalla:8002` | |
| `MERIDIAN_TRUST_CLOUDFLARE` | `true` in Compose, `false` otherwise | trust Cloudflare headers on the private Compose network |
| `MERIDIAN_SESSION_SECRET` | generated | |
| `MERIDIAN_WORKER_THREADS` | `8` | passed to builders |
| `MERIDIAN_WORKER_MEMORY_LIMIT` | `22g` in Compose | worker memory cap |
| `MERIDIAN_VALHALLA_THREADS` | `8` | serving threads in Compose |
| `MERIDIAN_SRC_DIR` | `..` | local build context, relative to the Compose file |
| `MERIDIAN_WORKER_JAVA_XMX` | `16g` | Planetiler heap |
| `MERIDIAN_LOG_LEVEL` | `info` | `slog` JSON logs |
| `MERIDIAN_TUNNEL_TOKEN` | — | cloudflared (Compose only) |
| `MERIDIAN_TZ` | `UTC` | Compose timezone for refresh schedules |
| `MERIDIAN_IMAGE_TAG` | `edge` | GHCR tag for both application images |

Everything else (schedules, coverage, policies, limits) lives in SQLite and is edited in the
admin UI.

## 10. Sizing (estimates — validate on the first real build and update this table)

For **North America** with the decisions above (vector tiles, SQLite geocoder, 90 m DEM):

| Item | Disk | Build RAM | Build time (16 vCPU) |
|---|---|---|---|
| OSM extract (PBF) | ~20 GB | — | download |
| Basemap PMTiles z0–14 | ~20–30 GB | ~16 GB heap | ~1 h |
| Valhalla graph | ~25–35 GB | 16–32 GB | 3–6 h |
| Elevation (HGT + terrain PMTiles z0–11) | ~20–40 GB | 4–8 GB | 1–2 h |
| Geocoder (one live generation) | ~2.5 GB from Alberta | Alberta peak 2.17 GiB Osmium, 328 MiB worker | Full build unmeasured |
| **Live total** | **~83–125 GB** | | |
| During a refresh (old + new + scratch) | **~255–310 GB peak**, plus the geocode reserve below | | |
| Geocode build scratch reserve (20 GB PBF) | ~81 GB free | | |

**Recommended VM:** 8–16 vCPU, **32 GB RAM**, **500 GB NVMe**. Serving alone needs ~4–8 GB
RAM (PMTiles and the Valhalla tar are memory-mapped; more RAM = more page cache = faster).
The geocoder adds up to 8 MiB of SQLite page cache plus modest query state and
reclaimable OS file cache when serving. The geocode disk preflight requires free
space of four times the source PBF size plus 512 MiB. That reserve covers build
files such as the filtered PBF, the location index at up to 16 bytes per referenced
node, and SQLite compaction. Adding Photon later: +~60–100 GB disk, +8 GB RAM. 30 m DEM
instead: +~200 GB.

### Measured Monaco smoke build

On 2026-12-14 the Docker worker built Geofabrik's Monaco extract with two worker threads
and a 2 GiB Planetiler heap. The catalog recorded the following artifact sizes and elapsed
build durations, including source retrieval and validation. These measurements cover Monaco.

| Dataset | Artifact bytes (measured) | Build seconds (measured) |
|---|---:|---:|
| Elevation | 4,589,764 | 4 |
| Basemap | 434,313 | 8 |
| Routing | 8,189,275 | 21 |

The original 2026-12-17 geocode build, before address opt-in and the narrower filters, indexed **1,643 rows** from a 708,688-byte Monaco
PBF. The database occupied **704,512 bytes** (704,947 bytes for the generation
including the coverage file). The catalog recorded **7, 14 and 44 seconds** in
three runs, including source retrieval and validation. In the final run, Osmium
filtering took 40.9 seconds and export and SQLite work took another 0.7 seconds.
Peak RSS on that run was **49,745,920 bytes** for the worker and **1,809,440,768
bytes** for its largest child. Geocode ran first in a fresh worker,
so the RSS figures cover this job and startup. They are individual process peaks.
The smoke test searched for Monaco, matched the Casino de Monte-Carlo by prefix
and reverse-geocoded a point in Monte Carlo.

### Slim geocoder measurements

These measurements precede the search and context changes measured below.
The Docker worker ran on two vCPUs with an 8 GiB container limit and cached
Geofabrik input. Alberta was the 2026-12-16 extract. Address indexing was off.
Hiking routes are included in the POI counts.

| Region | PBF bytes | Database bytes | Admin | Place | POI | Street | Address | Hiking routes |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| Delaware | 22,331,470 | 11,173,888 | 62 | 1,631 | 8,977 | 21,745 | 0 | 19 |
| Alberta | 353,108,967 | 41,717,760 | 462 | 3,093 | 58,437 | 55,654 | 0 | 133 |

| Phase or peak | Delaware | Alberta |
|---|---:|---:|
| Filter source PBF | 4.5 s | 33.5 s |
| Collect and assemble hiking ways | 8.3 s | 8.7 s |
| Export and import GeoJSON | 27.3 s | 34.9 s |
| Assign context and consolidate streets | 4.1 s | 28.1 s |
| Build FTS and point indexes | 0.6 s | 2.9 s |
| Compact and sync SQLite | 0.7 s | 2.0 s |
| Validate | 1.5 s | 0.7 s |
| Catalog build wall time | 48 s | 112 s |
| Worker peak RSS | 104.1 MiB | 321.9 MiB |
| Largest Osmium child peak RSS | 2.15 GiB | 2.16 GiB |

Each worker ran geocode as its first job so the RSS high-water marks reflect
startup and that job. The original Delaware index was 41,754,624 bytes with
95,819 rows and took 33 seconds on a cached-input run. The slim Delaware index
used 73% less disk. Its measured build took longer.

To compare FTS layouts, three gateways served the same Alberta rows. Requests
were interleaved in randomized order across the gateways, with 300 requests per
mode and layout after warmup. Search used 3–12 character prefixes sampled from
place and POI names. Proximity queries used their coordinates. Reverse queries
sampled nearby points. Every measured response returned HTTP 200.

| Extra FTS prefix indexes | SQLite bytes | Search p50 / p95 | Proximity search p50 / p95 | Reverse p95 |
|---|---:|---:|---:|---:|
| None | 41,717,760 | 1.36 / 7.38 ms | 4.56 / 11.99 ms | 1.63 ms |
| 3 | 44,249,088 | 1.30 / 7.74 ms | 4.60 / 11.07 ms | 1.61 ms |
| 2 and 3 | 46,809,088 | 1.25 / 7.19 ms | 4.66 / 12.20 ms | 1.50 ms |

The final worker builds were also tested over 300 requests per mode:

| Region | Search p50 / p95 | Proximity search p50 / p95 | Reverse p95 |
|---|---:|---:|---:|
| Delaware | 4.04 / 14.92 ms | 11.67 / 32.33 ms | 7.42 ms |
| Alberta | 1.11 / 5.54 ms | 4.05 / 9.77 ms | 1.10 ms |

The shipped schema uses FTS5 prefix queries against the main term index. The
extra indexes used 2.5–5.1 MB, with less than a millisecond of measured p95
benefit in any query mode.
Feature rows occupied 26.8 MB of the 41.7 MB Alberta database, the point R*Tree
6.2 MB, FTS 4.4 MB and the exact-name index 3.2 MB.

Scaling linearly from Alberta's 353 MB input to a 20 GB North America input puts
one generation at about **2.4 GB** and cached-input build time at **105 minutes**
at the same two-CPU throughput. Export and import of GeoJSON took 31% of the
Alberta build, PBF filtering took 30%, and context assignment and street
consolidation took 25%. North America build time at 14 threads, peak build RAM
and search latency remain unmeasured.

### Geocoder search and context measurements

A rebuild on two vCPUs with the same cached Alberta extract (353,108,967 bytes)
and addresses off published a **43,683,840-byte** index in **91 seconds**.
The database contains 117,623 features. The place/admin prefix index accounts for
90,112 bytes. Peak RSS was 328 MiB for the worker and 2.17 GiB for its largest
Osmium child. Linear extrapolation to a 20 GB North America extract gives about
2.5 GB per generation. Full build time depends on extract topology and feature
count as well as source size.

Three HTTP runs on the shared workstation each sent 300 requests per mode after
warmup. All measured requests returned HTTP 200. The table shows the median of
the three run p95s and their observed range.

| Alberta mode | Median p95 | Run p95 range |
|---|---:|---:|
| Search | 22.94 ms | 9.25–29.06 ms |
| Proximity search | 27.29 ms | 15.77–34.47 ms |
| Reverse | 13.95 ms | 4.33–22.36 ms |

The first result for `q=calg` was the Calgary place. Edmonton's place and
administrative results both read `Edmonton, Alberta, Canada`. The 5 km downtown
Calgary reverse probe had a median run p95 of 8.42 ms over 50 requests per run.

### Geocoder context scaling

The baseline CPU profile on 100,826 spatially scattered rows spent about 92%
of the application samples inside the row loop's cell lookup, chiefly on
prepared polygon predicates and rebuilding their spatial indexes.

Context-only runs on the same input databases used a local ARM Mac with
`GOMAXPROCS=14`. The million-row fixture scattered feature IDs across 33,640
quarter-degree cells. It included two synthetic country-sized polygons with
20,001 vertices each, 24 province-sized polygons with 3,001 vertices each, and
400 municipalities. The offline Alberta test used the cached PBF without
hiking relations or addresses.

| Context input | Rows | Before rows/s | After rows/s | Peak RSS before / after |
|---|---:|---:|---:|---:|
| Scattered IDs with synthetic boundaries | 1,000,826 | 10,015 | 115,845 | 332 / 308 MiB |
| Alberta | 303,729 | 47,019 | 133,906 | 219 / 223 MiB |

Comparing the fields in ID order gave identical city, county, state, country,
country code, label, settlement, and kind on both inputs. The rebuilt Alberta
index returned Calgary first for `q=calg` and labelled Edmonton's place and
admin results `Edmonton, Alberta, Canada`.

A boundary stress test used 75,826 rows and about 1.6 million vertices in the
country and province polygons. The baseline ran for 4 minutes 16 seconds without
reaching the 16,384-row reporting checkpoint. Sampling showed a full topology
calculation during cell coverage. With large shapes using prepared point tests,
context completed in 4.73 seconds (16,044 rows/s) at 933 MiB peak RSS.

The new million-row run took 8.64 seconds. At the measured rates, 22.4 million
rows project to 3 minutes 14 seconds on the million-row fixture and about
23 minutes at the boundary stress rate. Both projections cover context only.
The context loop and SQLite writer are serial with 14 threads available, so
the projections use local throughput directly. The production extract may
have different geometry complexity and cache hit rates. Total production
build time and peak worker RSS still need a production measurement.

### Measured Banff terrain patch

Both renderers used the same 96 Copernicus DEM cells covering the z5 patch
`5/5/10` on one local GDAL 3.11.3 tiler. Render time covers warp, encoding and
XYZ tile creation. Packed WebP bytes include the usual opacity fill and the
single patch's overviews.

| Measure | Before | After |
|---|---:|---:|
| Patch render | 15 min 37 s | 20 min 48 s |
| Packed tiles | 5,469 | 5,466 |
| Packed WebP bytes | 310,326,360 | 857,777,238 |
| Mean packed bytes per tile | 56,743 | 156,930 |

| XYZ tile | Identical adjacent rows, before → after | Identical adjacent columns, before → after |
|---|---:|---:|
| 11/366/683, 11/367/683, 11/365/682 | 74.17% → 0% | 66.73% → 0% |
| 10/183/341, 10/183/342 | 48.34% → 0% | 33.27% → 0% |
| 10/182/341 | 48.34% → 0% | 33.46% → 0% |

Each sampled z11 tile matched its encoded raster window pixel for pixel. The
GDAL fixture also matched a continuous warp across two patches and held the
smooth-terrain height probes within 1 m. The repeated-pixel steps disappeared
in the sampled z10 overviews too. Faint vertical bands on the Banff hillshade
also appeared in the unencoded warp from the shared VRT. A direct warp of the
original COG lacked those bands. At that location the VRT maps the COG's 800
source columns to about 873 columns before the terrain warp.

### Native-grid Banff follow-up

The cached patch contains 72 cells with 800 longitude samples and 24 cells
with 1,200. The old average-resolution VRT resized the Banff COG from 800 to
about 873 columns. Reading the VRT window revealed 72 identical adjacent
columns. The aligned VRT has 800 columns and matches the source pixels exactly.
With independent warps, the median height step across the 50°N native-grid join
was 27.04 m in tile `11/358/694`. Sampling across the join reduced it to
6.31 m, consistent with nearby rows in the same tile.

On a Bow Valley crop near 51.173°N, 115.48°W, half-metre and one-metre
quantization both reduced the WebP payload. For pixels with slope below 5%,
the hillshade RMS error from the unquantized render was 0.27, 0.63 and
1.07 grayscale levels for 0.1, 0.5 and 1 m steps respectively. The half-metre
crop showed no visible terracing and used 3,528 bytes, down from 5,150.
On `11/366/683` the trial used 147,638 bytes, down from 194,346 for 0.1 m.

Six local Skadi HGT cells averaged 13.15 MB before and 13.35 MB after.
Among samples with data, 70.3% of heights changed and the 95th percentile of
absolute changes was 13 m. The interior of `N51W116` matches a direct warp
from its native COG. The two tested HGT cells that meet at 50°N agree on the
shared row. Half-metre quantization applies to terrain tiles. HGT continues to
store integer metres for Valhalla's point and profile lookups.

| Same local Banff patch | Original renderer | Web Mercator warp (`c966867`) | Native grids, 0.5 m |
|---|---:|---:|---:|
| Raster render | 15 min 37 s | 20 min 48 s | 18 min 56 s |
| Packed tiles | 5,469 | 5,466 | 5,466 |
| Packed WebP bytes | 310,326,360 | 857,777,238 | 626,598,374 |
| Mean packed bytes per tile | 56,743 | 156,930 | 114,636 |

The new render time sums the measured 157 s warp, 5.8 s batched join, and
973 s encoding and tiling. The batched join produced identical pixels to the
row-by-row join used for the full patch run. The six original z10 and z11
comparison tiles again had 0% identical adjacent rows and columns. The native-grid
vertical bands disappeared from their hillshades. The additional seam tile
`11/358/694` had 0% repeated rows and 1.76% repeated columns.

Using the patch's roughly 77 square degrees to weight the mean HGT file
sizes against its packed terrain bytes gives a projected 42.5 GB per generation
from a 34 GB original generation, or about 85 GB for two refreshed generations.
This extrapolates the Banff mix of HGT and terrain bytes. Coverage and
compression across the full production extent can change that ratio.

## 11. Project layout (suggested)

```
cmd/meridian/            main: serve | worker | admin subcommands (cobra)
internal/config/       env parsing
internal/db/           SQLite open, migrations (embedded SQL), queries
internal/auth/         API keys, policies, rate limiter, admin session
internal/tiles/        PMTiles readers, generation reload, TileJSON
internal/styles/       style/font/sprite serving and URL rewriting
internal/routing/      Valhalla proxy, OSRM translation
internal/elevation/    point/profile/lookup handlers
internal/geocode/      OSM geocoder build, search and reverse lookup
internal/stats/        in-memory aggregator, flusher, rollup queries
internal/jobs/         job queue, scheduler (cron), worker loop
internal/build/        basemap / routing / elevation / geocode builders, validation, publish
internal/geofabrik/    index fetch, conditional download
internal/server/       router, middleware, error envelope
web/admin/             React SPA (Vite) → built into internal/server/static
assets/                styles, fonts, sprites, LICENSES.md
deploy/                docker-compose.yml, valhalla entrypoint, .env.sample
docker/                Dockerfile (serve), Dockerfile.worker
```

## 12. Testing

- Unit tests for: key hashing/validation, policy decisions, origin matching, rate limiter,
  OSRM→Valhalla translation (golden JSON), stats aggregation + z8 attribution, style URL
  rewriting, TileJSON generation, job state machine, symlink publish/rollback.
- An integration test (`mise run test:e2e`, not part of `check`) that builds a tiny extract
  (e.g. Geofabrik `europe/monaco` or a small US state) through the real worker image, starts
  the stack, and hits one endpoint of each group.
- A small committed fixture PMTiles (a few tiles) so tile handlers are tested without a build.

## 13. Known limitations / later

- Valhalla restarts on routing-data swap (seconds of 503s). Later: blue/green two processes.
- No server-rendered raster tiles.
- Single VM, single worker, one job at a time.
- Edge-cached tiles survive key revocation until expiry (§6).
- No OSM minutely diffs; freshness is rebuild-based (Geofabrik extracts update daily).

## 14. Implementation decisions

- SQLite uses WAL, an immediate startup migration transaction and one writer connection per process.
  The gateway opens a separate read-only pool for authorization, sessions and usage queries.
  Key last-use timestamps are coalesced and flushed at most once per minute. A key-specific
  origin list requires a matching browser Origin or Referer. The Access page's CORS list is a
  separate global browser restriction. An empty list allows any browser origin with no
  credentialed CORS and emits `Access-Control-Allow-Origin: *` even for requests
  without an Origin header. Global CORS origin lists and origin-scoped keys disable edge
  caching. Policies are cached for five seconds and key results (including misses) for ten
  seconds. A per-IP bucket gates key cache misses before SQLite. Positive cache hits perform
  an indexed read by key ID to detect revocations from either the admin API or the CLI.
  One shared policy refresh runs independently of the bucket and leaves the cache lock free
  during the query. Admin edits invalidate the local cache immediately.
- Admin cookies are signed with the persisted secret and current password hash so a password
  change invalidates prior sessions. Admin mutation requests with an Origin require the
  configured public origin. CLI key creation prints plaintext once to stdout.
- Maps use original OpenMapTiles styles with embedded Noto glyphs and sprites. Operators can
  overlay individual asset paths from `data/assets`. The gateway retains open PMTiles files
  across requests, reloads on a ten-second version check, and uses generation-specific ETags.
  Cookie-authenticated admin map URLs are same-origin and use private caching.
- The OSRM adapter defaults to OSRM's polyline5 and simplified overview. It edits only
  overview geometry when needed and leaves legs and steps in Valhalla's OSRM format. Profiles
  return `samples` in input or resampled order. Missing samples are null in profiles and
  zero in the Open-Elevation adapter, matching that API's convention.
- Rollup time buckets use UTC. Heat counts have a two-day hourly companion to support the
  dashboard's 24-hour window. Daily heat and origin-country rows default to 365 days, and
  hourly usage defaults to 90. Each flush commits both together and retries failed batches.
- Valhalla requires 3601 samples per HGT side. Jeff approved interpolating GLO-90 to that
  grid and compressing HGT with gzip. Terrain and HGT share one elevation generation
  pointer so a publish or rollback exposes matching outputs. Terrain uses 512 px
  lossless WebP with cubic spline interpolation in metres before Terrain-RGB
  encoding, followed by nearest-neighbor overviews.
- A local filesystem worker lock prevents concurrent builders and makes crash recovery
  safe. Validated artifacts are registered before the current symlink flips. Startup
  reconciles the catalog against the symlink if a previous worker stopped mid-publish.
  Scratch is removed on exit and the job log stays available for replay.
- Routing limits apply when the next routing generation is built. The effective limit
  for any costing mode remains bounded by Valhalla's own defaults. Estimates in the
  coverage picker are derived from source sizes and selection extent.
- The embedded React console uses session-authenticated same-origin map endpoints, so private
  datasets can be previewed without provisioning an API key. The public map is shown only
  when the tiles group is public. Coverage remains selectable by keyboard alongside MapLibre.
- The Cloudflare tunnel starts after the gateway health check. The deployment publishes no
  gateway port and trusts Cloudflare headers. Local integration tests publish a temporary
  loopback port and explicitly disable that trust. Compose pulls gateway and worker
  images from GHCR by default, with an override for local builds. Both services and
  Valhalla opt out of Watchtower. The worker is limited to
  22 GiB by default. Planetiler requires headroom under that cap for native allocations.
- Key exports contain metadata only. Imports support CSV and JSON preview, then create a
  complete batch of fresh credentials in a single SQLite transaction.
- Coverage polygons are split at the antimeridian before DEM selection. Terrain is cut into
  XYZ-aligned pieces with an internal mask. Overviews combine those pieces without
  averaging Terrain-RGB channels. Published WebP tiles are opaque, with masked samples
  encoded as 0 m after merging. TileJSON provides the enclosing `bounds`,
  a center inside coverage and a `coverage` GeoJSON geometry for exact disjoint extents.
- Main-branch CI builds both `edge` images from source for Linux amd64 and arm64. Version
  tags build Linux and macOS archives, sign the checksum manifest with keyless cosign and
  publish versioned Linux images. The release targets reuse the GoReleaser binary in the
  same runtime stages as local and edge images.
