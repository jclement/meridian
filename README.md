# mapsrv

Self-hosted vector tiles, Valhalla routing, and elevation with API keys and an operator dashboard.

## Quick start

Install [mise](https://mise.jdx.dev/) and use the `heavy` command to cap local builds. Copy
`deploy/.env.sample` to `.env` and set a development admin password. Then run:

```sh
mise trust
mise run setup
mise run dev
```

The gateway listens at http://localhost:8080. The API guide is served at `/AGENTS.md`.
See [DESIGN.md](DESIGN.md) for architecture and builder requirements.

## Configuration

| Environment variable | Default | Purpose |
|---|---|---|
| `MAPSRV_ADMIN_PASSWORD` | Required for serve | Password for the `admin` account |
| `MAPSRV_PUBLIC_URL` | `http://localhost:8080` | Client-visible URL for generated links |
| `MAPSRV_LISTEN` | `:8080` | Gateway listener |
| `MAPSRV_DATA_DIR` | `/data` | Shared state directory. Local dev uses `./data`. |
| `MAPSRV_VALHALLA_URL` | `http://valhalla:8002` | Valhalla upstream |
| `MAPSRV_TRUST_CLOUDFLARE` | `false` | Trust Cloudflare client IP and country headers |
| `MAPSRV_SESSION_SECRET` | Generated | Admin cookie signing secret |
| `MAPSRV_WORKER_THREADS` | Available cores | Worker tool concurrency |
| `MAPSRV_WORKER_JAVA_XMX` | `16g` | Planetiler Java heap |
| `MAPSRV_LOG_LEVEL` | `info` | Structured log level |
| `TUNNEL_TOKEN` | Empty | Cloudflare tunnel token for Compose |

## Tasks

| Task | Purpose |
|---|---|
| `setup` | Fetch dependencies |
| `dev` | Build and start a local gateway |
| `fmt` | Format Go source |
| `lint` | Check formatting and vet |
| `test` | Run tests with the race detector |
| `check` | Lint, test, and build |
| `build` | Build `bin/mapsrv` |
| `snapshot` | Build a versioned binary in `dist` |
| `docker:build` | Build local Docker images |
| `test:e2e` | Exercise a tiny extract in Docker |
| `dev:reset` | Delete local data and build artifacts after confirmation |
| `release` | Tag and push a release after confirmation |

## License

MIT. See [LICENSE](LICENSE).
