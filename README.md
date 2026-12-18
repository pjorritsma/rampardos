# Rampardos

In-process vector tile renderer, static map generator, and caching
server. Originally a Go port of swifttileservercache; now ships its
own maplibre-native renderer (no external tileserver-gl required).

## Features

- Vector tile rendering from local mbtiles, in-process through
  maplibre-native's C API (no Node, no X server)
- Static map generation with markers, polygons, and circles
- Multi-static maps (grids of composed static maps)
- Template system with variable substitution
- Admin dashboard for managing datasets, styles, fonts, and templates
- ETag-based revalidation for static map responses
- Prometheus metrics + optional Pyroscope profiling
- External tile-source support (Google Satellite, custom XYZ URLs)

## Quick start (non-Docker host setup)

This is the recommended way to bootstrap a new install. Run on the
host machine in the directory you intend to keep the data — typically
the same directory as your `docker-compose.yml`:

```bash
curl -fsSL https://raw.githubusercontent.com/pjorritsma/rampardos/develop/setup/setup.sh | bash
```

What it does:

- Creates `TileServer/{Styles,Fonts,Datasets/List}/`
- Installs the bundled `klokantech-basic` style
- Downloads OpenMapTiles v2.0 fonts (~80 MB) and extracts them

The script is idempotent: re-running it leaves existing styles, fonts,
and datasets in place. Requires only `curl` and `unzip` on the host.

After it finishes:

1. Save the docker-compose snippet below as `docker-compose.yml`
2. Write a `.env` with `ADMIN_USERNAME` / `ADMIN_PASSWORD`
3. `docker compose up -d`
4. Open `http://localhost:9000/admin/datasets` and upload your mbtiles
   file (or paste a download URL — MapTiler's signed download links
   work). Activate the dataset from the same page.

The setup script deliberately does not handle the mbtiles step itself:
MapTiler URLs are short-lived and single-use, and the admin UI's
background downloader handles progress reporting + activation more
robustly than `curl` in a shell script.

### Overrides

```
TARGET_DIR=/some/path  RAMPARDOS_REF=develop  curl ... | bash
```

`TARGET_DIR` defaults to `$PWD`. `RAMPARDOS_REF` defaults to `develop`
and selects which branch/tag the bundled style ZIP is fetched from.

## Docker

The image is `ghcr.io/pjorritsma/rampardos`, built for amd64 and arm64
on every push to `develop`. It is public: `docker pull` needs no login.

| Tag | Meaning |
|---|---|
| `develop` | Follows every push to `develop`. |
| `<short commit sha>`, e.g. `05473d1` | One build, never changes. Use this in production. |

There is no `latest` tag.

```yaml
services:
  rampardos:
    image: ghcr.io/pjorritsma/rampardos:develop  # pin a commit tag in production
    container_name: rampardos
    restart: unless-stopped
    user: "${PUID:-0}:${PGID:-0}"
    volumes:
      - ./Cache:/app/Cache
      - ./Templates:/app/Templates
      - ./TileServer:/app/TileServer
      - ./Markers:/app/Markers
    environment:
      ADMIN_USERNAME: ${ADMIN_USERNAME:-}
      ADMIN_PASSWORD: ${ADMIN_PASSWORD:-}
      PREVIEW_LATITUDE: ${PREVIEW_LATITUDE:-51.5165753}
      PREVIEW_LONGITUDE: ${PREVIEW_LONGITUDE:--0.1543177}
      TILE_CACHE_MAX_AGE_MINUTES: ${TILE_CACHE_MAX_AGE_MINUTES:-10080}
      TILE_CACHE_DELAY_SECONDS: ${TILE_CACHE_DELAY_SECONDS:-3600}
      STATIC_CACHE_MAX_AGE_MINUTES: ${STATIC_CACHE_MAX_AGE_MINUTES:-10080}
      STATIC_CACHE_DELAY_SECONDS: ${STATIC_CACHE_DELAY_SECONDS:-3600}
      STATIC_MULTI_CACHE_MAX_AGE_MINUTES: ${STATIC_MULTI_CACHE_MAX_AGE_MINUTES:-60}
      STATIC_MULTI_CACHE_DELAY_SECONDS: ${STATIC_MULTI_CACHE_DELAY_SECONDS:-900}
      MARKER_CACHE_MAX_AGE_MINUTES: ${MARKER_CACHE_MAX_AGE_MINUTES:-1440}
      MARKER_CACHE_DELAY_SECONDS: ${MARKER_CACHE_DELAY_SECONDS:-3600}
      # Optional: Pyroscope profiling
      PYROSCOPE_SERVER_ADDRESS: ${PYROSCOPE_SERVER_ADDRESS:-}
      PYROSCOPE_APPLICATION_NAME: ${PYROSCOPE_APPLICATION_NAME:-rampardos}
      PYROSCOPE_API_KEY: ${PYROSCOPE_API_KEY:-}
    ports:
      - ${PORT:-9000}:9000
```

```env
$ cat .env
PREVIEW_LATITUDE=50.50
PREVIEW_LONGITUDE=17.17
ADMIN_USERNAME=admin
ADMIN_PASSWORD=changeme
PUID=1000
PGID=1000
```

Convert legacy Leaf templates to Jet via the admin UI helper at
`/admin/convert`. The bundled volume layout works out of the box on a
Swifttileserver Cache/Data tree.

## Configuration

Most operators only need to set admin credentials and the preview
centre. Full reference: `rampardos/internal/config/config.go`.

| Variable | Description | Default |
| --- | --- | --- |
| `PORT` | HTTP server port | `9000` |
| `HOSTNAME` | HTTP bind hostname | `0.0.0.0` |
| `REQUEST_TIMEOUT` | Per-request deadline (Go duration: `10s`, `2m`, …) | `10s` |
| `ADMIN_USERNAME` | Admin dashboard username (empty disables dashboard) | — |
| `ADMIN_PASSWORD` | Admin dashboard password. Startup warns when it is shorter than 12 characters or equal to the username | — |
| `ADMIN_SESSION_TTL` | How long an admin login lasts (Go duration) | `12h` |
| `PREVIEW_LATITUDE` | Admin /styles preview centre | `52.5200` |
| `PREVIEW_LONGITUDE` | Admin /styles preview centre | `13.4050` |
| `DEFAULT_IMAGE_FORMAT` | `png`, `jpeg`, or `webp` | `png` |
| `OVERRIDE_CLIENT_FORMAT` | Ignore client `format` param, force `DEFAULT_IMAGE_FORMAT` | `false` |
| `PNG_COMPRESSION_LEVEL` | `fast`, `default`, `best`, `none` | `fast` |
| `PNG_FILTER` | PNG row filter: `up`, `paeth`, or `adaptive` (see *PNG output* below) | `up` |
| `IMAGE_QUALITY` | JPEG/WebP quality 1–100 | `90` |
| `TILE_CACHE_MAX_AGE_MINUTES` | TTL for external tile disk cache | `10080` (7 days) |
| `STATIC_CACHE_MAX_AGE_MINUTES` | TTL for static map cache | `10080` |
| `STATIC_MULTI_CACHE_MAX_AGE_MINUTES` | TTL for multi-static-map cache | `60` |
| `MARKER_CACHE_MAX_AGE_MINUTES` | TTL for marker image cache | `1440` (1 day) |
| `MARKER_IMAGE_CACHE_SIZE` | Resized marker images cached in RAM | `2000` |
| `TILE_IMAGE_CACHE_MB` | RAM budget (decoded pixels) for tile images used to stitch external-style maps | `128` |
| `TILE_IMAGE_CACHE_SIZE` | Secondary cap on the number of those images | `500` |
| `COMPOSITE_IMAGE_CACHE_MB` | RAM budget (decoded pixels) for base, staticmap and multistaticmap images | `128` |
| `COMPOSITE_IMAGE_CACHE_SIZE` | Secondary cap on the number of those images | `1000` |
| `TILE_URL_<name>` | External XYZ tile URL template (e.g. `TILE_URL_MY_TILES=https://...`) | — |
| `RENDERER_POOL_SIZE` | Global cap on concurrent renders across all styles and scales (0 = GOMAXPROCS) | `0` |
| `STYLE_POOL_SIZE` | Max renderer workers per (style, scale) pool; each worker holds its own map, ~100 MB native (0 = `RENDERER_POOL_SIZE`) | `0` |
| `STYLE_POOL_MIN` | Workers each pool keeps when idle | `1` |
| `STYLE_POOL_IDLE_SECONDS` | Quiet interval after which a pool retires one worker above `STYLE_POOL_MIN` | `600` |
| `RENDERER_TIMEOUT_SECONDS` | Deadline for a single render | `15` |
| `RENDERER_TILE_PROVIDER` | `off` makes the renderer read the mbtiles natively instead of through the shared tile store (slower; for troubleshooting) | — |
| `RENDERER_TILE_CACHE_MB` | RAM budget for decompressed vector tiles shared by all renderer workers | `64` |
| `RENDERER_AMBIENT_CACHE_MB` | Per-worker maplibre resource cache. Leave unset unless a local style pulls remote (non-mbtiles) sources | `0` while the tile store is active |
| `EXPERIMENTAL_G_SAT` | Register a built-in Google Satellite external style | `true` |
| `RENDER_RATE_PER_MINUTE` | Render work one client may cause per minute on `/staticmap` and `/multistaticmap`; `0` disables the limit. Only renders that actually ran are charged — 304s and cache hits are free. A client is an IPv4 address or an IPv6 /64 | `60` |
| `RENDER_RATE_BURST` | How much of that budget one client may spend at once. Also the most requests it may have in flight together: each holds one unit until it is known whether it rendered | `20` |
| `TILE_RATE_PER_MINUTE` | The same limit for `/tile`, with its own budget; `0` disables it. Only tiles that were rendered or downloaded for the request are charged — tiles already in the cache are free | `600` |
| `TILE_RATE_BURST` | How much of the tile budget one client may spend at once, and the most tile requests it may have in flight together | `200` |
| `RENDER_RATE_EXEMPT` | Client networks the render and tile limits never apply to: comma-separated CIDRs or addresses, or `off` for none. Add your poracle host here if it reaches this server from a public address | loopback and private ranges |
| `RENDER_MAX_BODY_MB` | Largest request body `/staticmap` and `/multistaticmap` accept, in MiB; a larger one gets a 413. The body must also arrive within `REQUEST_TIMEOUT` (408). `0` removes the size limit | `8` |
| `TRUSTED_PROXIES` | Networks whose `X-Forwarded-For` is believed when working out a client's address: comma-separated CIDRs or addresses, or `off` when the server is exposed directly. See [Client addresses](#client-addresses) | loopback and private ranges |
| `CORS_ALLOWED_ORIGINS` | CORS on `/tile`, TileJSON and `/styles`: `*`, a comma-separated list of origins, or `off` | `*` |
| `PUBLIC_URL` | Base URL TileJSON puts in its tile URLs (e.g. `https://maps.example.com`); unset uses the request's host and `X-Forwarded-Proto` / `X-Forwarded-Host` | — |
| `ASSET_ALLOWED_HOSTS` | Comma-separated hostnames whose marker fetches may reach private, loopback or link-local addresses. Empty (the default) fetches markers only from public addresses. Not needed for an external style's tile server: the host in its URL is always reachable, internal or not | — |
| `METRICS_TOKEN` | Bearer token a scraper must send to read `/metrics`. **Unset closes the endpoint** (404), so an existing install must set this to keep Prometheus scraping. Guesses are not rate-limited, so make it long and random (`openssl rand -hex 32`); startup warns below 24 characters | — |
| `PPROF_ENABLED` | Mount `/admin/debug/pprof` for live profiling. Behind the admin login, so it needs `ADMIN_USERNAME` / `ADMIN_PASSWORD`: `go tool pprof http://user:pass@host/admin/debug/pprof/heap`. It used to be `/debug/pprof`, open to anyone; that path is gone | `false` |

The image also sets `MALLOC_ARENA_MAX=64` and `GOMEMLIMIT=1GiB`. Fewer
malloc arenas slow rendering, because every renderer thread allocates
through them. Raise `GOMEMLIMIT` if you raise the image cache budgets well
above their defaults.

Each cache class also accepts a matching `*_DELAY_SECONDS` (cleaner
sweep interval) and `*_DROP_AFTER_MINUTES` (force-evict regardless of
mtime) variable; see the config source for the full set.

### PNG output

A poracle static map took about 11 ms to encode against a 33 ms render,
and two-thirds of the encode was stdlib choosing a filter for each row.
`PNG_FILTER` uses one filter for every row instead. Measured on real outputs at the
default `PNG_COMPRESSION_LEVEL=fast` (arm64):

| Image | `adaptive` | `up` (default) | `paeth` |
| --- | --- | --- | --- |
| Static map, 500×250 at scale 2 | 10.4 ms, 184 KB | 4.0 ms, 181 KB | 6.7 ms, 183 KB |
| Poracle multi-map with satellite | 18.8 ms, 502 KB | 8.0 ms, 516 KB | 12.0 ms, 501 KB |
| Satellite static map | 6.2 ms, 248 KB | 2.3 ms, 235 KB | 3.6 ms, 244 KB |
| Vector tile, 512 at scale 2 | 19.6 ms, 282 KB | 7.4 ms, 303 KB | 12.3 ms, 283 KB |

`up` suits poracle's mostly static-map traffic: 2.5–3× faster, with
files about the same size, though multi-maps are about 3% and vector
tiles about 8% larger. `paeth` keeps every size within 1% of `adaptive`
at about 1.6× faster. Don't skip filtering altogether: unfiltered rows
compress well on vector maps but make satellite imagery 35–50% larger.

## Building from source

For development. Production users should pull the docker image.

The renderer is Linux-only: it links
[maplibre-native-ffi](https://github.com/maplibre/maplibre-native-ffi)'s
C library statically, from the release's preset Go module, so a Linux
build with cgo needs nothing else:

```bash
make build-go-renderer
```

On other platforms `go build ./cmd/server` compiles but cannot
render; build and test in Docker instead
(`docker build --target rampardos-test .`, or
`scripts/rtest.sh <tag> -tags renderer_integration ./internal/services/renderer/`
for the renderer integration tests).

Runtime dependencies (bundled inside the docker image):

- Mesa's EGL and llvmpipe software renderer (no GPU or display needed)
- `tippecanoe`'s `tile-join` for combining mbtiles
- `build-glyphs` (from `fontnik`) — only needed if uploading fonts via
  the admin UI

## API endpoints

### Public

| Method | Path | |
| --- | --- | --- |
| GET | `/styles` | List available styles |
| GET | `/tile/{style}/{z}/{x}/{y}/{scale}/{format}` | Get a tile |
| GET | `/tile/{style}.json` | TileJSON for a style (`?scale=`, `?format=`, `?tileSize=256`) |
| GET / POST | `/staticmap` | Generate a static map (query params or JSON body) |
| GET / POST | `/staticmap/{template}` | Render a static map from a saved template |
| GET | `/staticmap/pregenerated/{id}` | Serve a previously-pregenerated static map |
| GET / POST | `/multistaticmap` | Generate a multi-static map |
| GET / POST | `/multistaticmap/{template}` | Render a multi-static-map from a template |
| GET | `/multistaticmap/pregenerated/{id}` | Serve a pregenerated multi-static map |
| GET | `/metrics` | Prometheus metrics (requires `METRICS_TOKEN` as a bearer token; 404 without it) |

Tiles are 512×512 logical pixels by default (`{scale}` multiplies
that). Clients that expect 256-px tiles — Leaflet, OpenLayers, etc. —
either set `tileSize: 512, zoomOffset: -1`, or request
`?tileSize=256` to get a 256×256 tile (512×512 at `scale=2`) with
labels sized for a 256-px slot. `tileSize=256` is local styles only.

Clients that read TileJSON (MapLibre GL, OpenLayers, QGIS) can point at
`/tile/{style}.json` instead of building the URL: it carries the tile
URL, `tileSize`, and for local styles the active datasets' bounds and
attribution. Behind a reverse proxy that rewrites the host, set
`PUBLIC_URL`.

### Admin dashboard

Gated by `ADMIN_USERNAME` / `ADMIN_PASSWORD`. UI under `/admin/...`,
JSON API under `/admin/api/...`. Full route table:
`rampardos/cmd/server/main.go`.

Browsers sign in at `/admin/login` and get a session cookie that lasts
`ADMIN_SESSION_TTL`; *Log out* in the settings menu ends it. Sessions
are kept in memory, so a restart signs everyone out. Scripts can keep
sending HTTP Basic credentials (`curl -u user:pass …`) with each
request. Five failed logins from one client (an IPv4 address or an
IPv6 /64) within 15 minutes lock that client out for the rest of the
window. Cross-site `POST`/`PUT`/`DELETE` requests to `/admin` are
refused (CSRF protection), and the dashboard cannot be shown in a
frame.

Serve the dashboard over HTTPS: the password and the session cookie
travel with every request. The server speaks plain HTTP itself, so TLS
is the reverse proxy's, and so is `Strict-Transport-Security`: set it
there. The session cookie is marked `Secure` when the proxy sends
`X-Forwarded-Proto: https`, or when the browser's login request shows
it is on HTTPS. The login limit uses the client address worked out as
described under [Client addresses](#client-addresses).

The settings menu links to `/admin/metrics`: the same Prometheus
metrics as `/metrics`, behind the login where `/metrics` wants a bearer
token.

Debug logging (settings menu) prints the request bodies of
`/staticmap` and `/multistaticmap` to the log. Requests to `/admin`
are never printed.

### Client addresses

The login failure limit and the render rate limit are both per client:
an IPv4 address or an IPv6 /64. A request's address is the connecting
peer, unless that peer is in `TRUSTED_PROXIES`: then it is taken from
`X-Forwarded-For`, read from the right, skipping entries that are
themselves trusted proxies. `X-Real-IP` and `True-Client-IP` are not
read.

- **Behind a reverse proxy** on the same host or container network, the
  default works, provided the proxy appends the client to
  `X-Forwarded-For` (nginx: `proxy_set_header X-Forwarded-For
  $proxy_add_x_forwarded_for;` — Caddy and Traefik do it unasked). A
  proxy that sets only `X-Real-IP` makes every client look like the
  proxy.
- **Behind a CDN** in front of that proxy, add the CDN's ranges, or
  every client is the CDN's edge address.
- **Exposed directly**, set `TRUSTED_PROXIES=off`. This matters where
  the port is published through Docker Desktop or rootless Docker:
  there every client connects from the bridge gateway, a private
  address, and would otherwise be believed — and exempt from the
  render limit.

Clients in `RENDER_RATE_EXEMPT` (by default the same loopback and
private ranges) are never render-limited: that is where the install's
own consumer normally sits, and nearly all of its requests are real
renders.

- `/admin/stats` — cache and request stats
- `/admin/datasets` — upload, activate, combine, reload mbtiles
- `/admin/styles` — install local style ZIPs, register external XYZ URLs
- `/admin/fonts` — upload TTF/OTF fonts (processed via `build-glyphs`)
- `/admin/templates` — manage saved request templates
- `/admin/convert` — Leaf-to-Jet template syntax converter

## Static map parameters

| Parameter | Type | Description |
| --- | --- | --- |
| `style` | string | Style ID (must match an installed local style or registered external) |
| `latitude` | float | Centre latitude |
| `longitude` | float | Centre longitude |
| `zoom` | float | Zoom level 1–22 (fractional allowed for local styles) |
| `width` | int | Width in pixels, max 4096 |
| `height` | int | Height in pixels, max 4096 |
| `scale` | int | Scale factor 1–4 |
| `format` | string | `png`, `jpeg`, or `webp` |
| `markers` | JSON | Array of markers |
| `polygons` | JSON | Array of polygons |
| `circles` | JSON | Array of circles |

## License

MIT — see `LICENSE`.
