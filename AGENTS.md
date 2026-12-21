# AGENTS.md — using meridian

> Keep this file accurate: it is served by every meridian instance at `GET /AGENTS.md` with
> `{{BASE_URL}}` replaced by the instance's public URL. An agent in another project should be
> able to integrate maps, routing and elevation from this page alone. When an endpoint changes,
> update this file in the same commit.

meridian is a self-hosted map backend: **vector tiles** (OpenMapTiles schema), **routing**
(Valhalla, plus an OSRM-compatible endpoint) and **elevation** (Copernicus 90 m) and **geocoding** (OpenStreetMap). Coverage is
limited to the regions the operator has loaded (initially North America); requests outside it
return 404 (tiles) or a Valhalla "no route" error.

Base URL: `{{BASE_URL}}`

## Authentication

Most endpoints need an API key (`mrd_…`). Pass it any of these ways:

- query string `?key=mrd_…` — use this for anything a browser/map library fetches
  (styles, TileJSON, tiles, fonts);
- header `Authorization: Bearer mrd_…`;
- header `X-API-Key: mrd_…`.

A key can be limited to some endpoint groups (`tiles`, `routing`, `elevation`, `geocode`) and to some
browser origins. Ask the operator for a key; never commit one — read it from the app's env
(suggested name: `MERIDIAN_API_KEY`). Errors are JSON:
`{"error":{"code":"…","message":"…"}}` — 401 missing/bad key, 403 not allowed, 429 slow down
(honour `Retry-After`), 503 data loading.

## Show a map (MapLibre GL JS)

```js
const map = new maplibregl.Map({
  container: "map",
  style: `{{BASE_URL}}/styles/light/style.json?key=${KEY}`,
  center: [-114.07, 51.05], zoom: 10,
});
```

Styles: `GET /styles` lists them as an object keyed by style name (e.g. `light`, `dark`, `outdoor`). The style JSON already
points its sources, glyphs and sprites back at meridian with your key — you only supply the style
URL. Mobile (MapLibre Native iOS/Android) takes the same style URL.

Building your own style: use the TileJSON source
`{{BASE_URL}}/tiles/basemap.json?key=KEY` (vector, OpenMapTiles layers: `water`,
`landcover`, `landuse`, `park`, `boundary`, `transportation`, `transportation_name`,
`building`, `place`, `poi`, `housenumber`, …), glyphs
`{{BASE_URL}}/fonts/{fontstack}/{range}.pbf?key=KEY`.

3D terrain / hillshade: raster-DEM source
`{{BASE_URL}}/tiles/terrain.json?key=KEY` (`encoding: "mapbox"`, `tileSize: 512` for the bundled builder output).

Raw tiles: `GET /tiles/basemap/{z}/{x}/{y}.mvt` (also `.pbf`, z0–14), and
`GET /tiles/terrain/{z}/{x}/{y}.png` or `.webp` (use the TileJSON template, z0–11).
Empty tiles intersecting coverage return 204. New builds return 404 for tiles outside the
coverage polygons and expose the polygons as `coverage` in TileJSON. The standard `bounds`
field encloses all pieces. Older archives without polygons use archive bounds. TileJSON
includes the live generation as `v` in every tile URL and preserves any query-string key.
Keep the full template so clients fetch fresh tiles after a publish. A direct tile request
serves the current generation regardless of `v`. Cloudflare copies cached by URL can
survive a key revocation until their cache lifetime expires. A configured global CORS allowlist or
a key-specific origin list makes responses private and uncacheable at the edge. Without a
global CORS allowlist, public API responses send `Access-Control-Allow-Origin: *` and
support credential-free CORS.

## Route (turn-by-turn)

Valhalla API, unchanged, under `/valhalla/`:

```sh
curl -s "{{BASE_URL}}/valhalla/route" -H "Authorization: Bearer $KEY" -d '{
  "locations": [{"lat": 51.0447, "lon": -114.0719}, {"lat": 51.1784, "lon": -115.5708}],
  "costing": "auto",
  "units": "kilometers"
}'
```

- `costing`: `auto`, `bicycle`, `pedestrian`, `truck`, `motor_scooter`, `bus`, …
- Response: `trip.legs[].maneuvers[]` (instructions, `verbal_*` strings for voice) and
  `trip.legs[].shape` (**polyline, precision 6**).
- Other actions: `optimized_route`, `sources_to_targets` (matrix), `isochrone`,
  `trace_route` / `trace_attributes` (map-matching GPS traces), `locate`, `height`, `status`. Matrices allow up to 400 source/target pairs and may have
  lower costing-specific limits. The public status response is non-verbose.
  Docs: <https://valhalla.github.io/valhalla/api/>.

OSRM-compatible (for OSRM clients and navigation SDKs that speak OSRM):

```
GET {{BASE_URL}}/osrm/route/v1/{driving|cycling|walking}/{lon,lat;lon,lat}?steps=true&overview=full&geometries=polyline6&key=KEY
```

## Elevation

```
GET  {{BASE_URL}}/elevation/v1/point?lat=51.05&lon=-114.07&key=KEY
     → {"lat":51.05,"lon":-114.07,"elevation_m":1048}
POST {{BASE_URL}}/elevation/v1/profile   {"points":[[lon,lat],…]} | {"polyline6":"…"}, optional "resample_m"
     → {"samples":[{"lat":51.05,"lon":-114.07,"distance_m":0,"elevation_m":1048},…]}
GET  {{BASE_URL}}/api/v1/lookup?locations=51.05,-114.07|51.18,-115.57   (Open-Elevation compatible)
POST {{BASE_URL}}/api/v1/lookup       {"locations":[{"latitude":51.05,"longitude":-114.07}]}
```

Point requests without a sample return 404 with error code `no_elevation`. Profile samples
without an elevation have `elevation_m: null`.

Data is 90 m resolution: fine for profiles, grades and hillshade, not for survey-grade work.

## Geocoding

Use an API key with the `geocode` group. The response follows Photon's GeoJSON feature
format. The result geometry is a representative `Point` in longitude, latitude order.
Attribute results to **© OpenStreetMap contributors**.

```
GET {{BASE_URL}}/geocode/v1/search?q=Banff&layer=place&limit=5&key=KEY
GET {{BASE_URL}}/geocode/v1/reverse?lat=51.176&lon=-115.57&radius_m=250&key=KEY
```

- Search uses a name prefix for the last word. Supply `lat` and `lon` together for
  proximity ranking and prefixes shorter than three characters. Without coordinates,
  a shorter last word in a multi-word query must match a complete word. Search accepts
  up to 160 UTF-8 bytes and 12 words. The default limit is 10 and the maximum is 50.
- Supply `bbox=minLon,minLat,maxLon,maxLat` to filter search. A box cannot cross the
  antimeridian (180°). Split that area into two requests. The endpoint accepts `lang`
  and uses names from the index.
- Reverse requires `lat` and `lon`. The default radius is 250 m and the maximum is
  5,000 m. The default limit is 1 and the maximum is 20. Nearby search examines a capped
  set of points per radius step. An empty search can fall back to containing
  administrative areas or a nearby settlement.
- The `address` layer is accepted on every installation and returns an empty collection
  on builds that omit addresses. Operators can set `MERIDIAN_GEOCODE_ADDRESSES=1` on
  the worker and publish a new geocode generation to enable it.
- Both endpoints accept repeated or comma-separated `layer` values from `place`, `poi`,
  `street`, `address` and `admin`. Fallbacks respect the layer filter. Invalid parameters
  return 400. A missing geocode generation returns 503 with code `no_data`.

```json
{
  "type": "FeatureCollection",
  "features": [{
    "type": "Feature",
    "geometry": {"type": "Point", "coordinates": [-115.57, 51.176]},
    "properties": {
      "osm_type": "N", "osm_id": 12345, "osm_key": "place", "osm_value": "town",
      "type": "town", "name": "Banff", "state": "Alberta", "country": "Canada",
      "countrycode": "CA", "extent": [-115.57, 51.176, -115.57, 51.176],
      "label": "Banff, Alberta, Canada", "layer": "place"
    }
  }]
}
```

Coordinates and identifiers in this example are illustrative. `extent` follows Photon order
`[minLon,maxLat,maxLon,minLat]`. Reverse and proximity search add `distance_m` in meters.
Properties such as `housenumber`, `street`, `postcode`, `city` and `county` appear when known.

## Status

Open `{{BASE_URL}}/` or read `GET {{BASE_URL}}/api/v1/status` for the public snapshot.
It needs no API key, shares the public IP rate limit, and is cacheable for 30 seconds.

- `state` is `operational`, `loading`, or `degraded`. `version`, `base_url`,
  `generated_at`, `uptime_seconds` and `data_bytes` describe the gateway and live data.
- `services` contains `tiles`, `routing`, `elevation` and `geocode` cards keyed by `name`. Each has
  `state` (`up`, `loading`, or `no_data`), `public`, `next_refresh`, a nullable
  `generation` (`id`, `built_at`, `source_at`) and a nullable `build` (`phase`, `percent`, `eta`).
- `coverage` supplies the published footprint's `service`, `regions`, `area_km2` and SVG
  `outline`, `graticule` and contextual `coastline` in a `0 0 720 410` view box.
- `usage` contains `requests_today`, `requests_7d`, `requests_30d`, `tiles_served`,
  `routes_computed`, `elevation_samples`, `geocode_results` and `hourly` buckets (`hour`, `requests`).

Timestamps are Unix seconds. A null date or percentage means it is unavailable. Usage
counts gateway traffic. Today starts at midnight UTC, and the service-unit totals cover
the last 30 days.

## Attribution (required)

Any map shown to users must display: **© OpenStreetMap contributors** (and **© OpenMapTiles**
for the provided styles). Elevation: **Copernicus DEM © DLR / Airbus, provided under COPERNICUS
by the European Union and ESA**. The provided styles include this in their `attribution`;
keep MapLibre's attribution control on.

## Being a good client

- Cache tiles in the client (MapLibre does) and don't prefetch whole regions.
- Batch elevation lookups (one `profile`/`lookup` call, not one call per point).
- Use `sources_to_targets` for matrices instead of N×M `route` calls.
- Health: `GET /readyz` (no key) — 200 when data is loaded and routing is up.

---

## Working on meridian itself

Operator sessions can read progress from `GET /admin/api/jobs` or the optional `running_job`
on each entry in `GET /admin/api/datasets`. A null `progress_total` means the work is
indeterminate. `step_started`, `progress_updated` and the optional current-phase `eta` are
Unix seconds. Job logs stream at `GET /admin/api/jobs/{id}/log`.
Published generations in `GET /admin/api/datasets` can include `source_hosts`, the hostnames
of the inputs used by that build.
Operators can permanently revoke a key with `DELETE /admin/api/keys/{id}` or the local
`meridian admin delete-key <id>` command. The HTTP route uses the admin session and
same-origin checks, revokes access immediately at the gateway, and returns 204 on success
or 404 for an unknown ID. Shell deletion takes effect at the gateway within about 10 seconds
as cached entries expire. Historical usage is retained.
A failed job with `retryable: true` can be queued for publication using the existing
`POST /admin/api/datasets/{name}/build` with JSON `{"retry_publish":123}`. The same admin
session and origin checks apply. A successful request returns the original job ID.

Read `DESIGN.md` first (architecture, decisions, data layout). Use `mise tasks` to discover
commands and `mise run check` before calling work done. Go, one module, `modernc.org/sqlite`
(CGO off); the admin SPA lives in `web/admin` and is embedded into the binary.
