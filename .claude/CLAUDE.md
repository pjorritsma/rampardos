# Claude notes

Non-obvious rules for this codebase. Add entries only where the WHY isn't
visible in the code.

## Renderer: scale and stitching

- One worker pool per `(styleID, scale)` tuple. Scale is baked into the
  maplibre-native `ratio` at pool construction — not a per-request parameter.
  Pools are created lazily by `getOrCreatePool(styleID, scale)`.
- **Two-level concurrency:** `cfg.PoolSize` (RENDERER_POOL_SIZE) is a
  **global** semaphore capping concurrent renders across *all* pools, not a
  per-pool size. `cfg.StylePoolSize` (STYLE_POOL_SIZE, default=PoolSize) is
  the per-pool worker count. Without the global cap, N styles × M scales ×
  PoolSize workers could oversubscribe CPU; the semaphore keeps the ceiling
  at PoolSize regardless of how many pools exist.
- Local styles always render the static map as one native viewport, at
  any zoom (`generateBaseStaticMap`); they never tile-stitch.
- External styles can't use viewport render — they always tile-stitch,
  with fractional zoom approximated to the nearest integer.
  `logExternalViewportApprox` logs this so it's observable.
- Worker receives **logical** `width × height` and outputs
  `width*scale × height*scale` actual pixels. `encodeRGBA` must be called
  with the pixel dimensions or the output has the wrong extent.
- **Viewport zoom convention differs from MapLibre.** Callers send zoom
  in the 256-tile web-map convention (what poracle, Google, OSM, etc.
  use). MapLibre Native interprets zoom in the style source's tileSize
  convention — 512 for vector sources (the default). We subtract
  `log2(tileSize/256)` from the user's zoom before dispatching, so a
  512-tileSize style sees `zoom-1` internally. See `styleZoomOffset`.
  The adjustment is only applied on the viewport path; `TileToViewport`
  already produces a frame in MapLibre's native units (512 px at `z`,
  or 256 px at `z-1` for `?tileSize=256`) for the common 512-tileSize
  case, so tile rendering is already correct.
- **`/tile` output size.** Tiles are 512 logical px by default, which
  256-px clients (Leaflet, OpenLayers) squeeze into a 256 slot, halving
  label size. `?tileSize=256` renders a 256-px frame one MapLibre zoom
  lower: same extent, labels sized for 256. Local styles only — external
  styles are proxied and return 400. At `z=0` the `z-1` frame would be
  clamped to MapLibre's minimum zoom and show part of the world, so
  `Render` downsamples the 512 world tile instead.
- **Tile cache filenames.** 512 tiles keep `style-z-x-y-scale.format`
  so existing caches survive upgrades, and because `static_map.go`
  (redownload) and `image_utils_native.go` (stitch grid) parse that
  shape by splitting on `-`. Other sizes append `-<size>`
  (`tileCachePath`). Static maps only stitch 512 tiles, so the parsers
  never see a suffixed name — keep it that way or teach them the
  suffix.
- **Scale is capped at `models.MaxScale` (4)** in every handler that
  takes one (`/tile`, TileJSON, staticmap, each multistaticmap
  component, seeding), with `getOrCreatePool` as the backstop: each
  scale is its own pool rendering scale² the pixels, and `/tile` at 255
  asked for a ~68 GB frame. Multistaticmap components skip the
  staticmap handler's validation, so the multi handler checks
  `StaticMap.SizeError` itself, plus a total: at most
  `maxMultiComponents` maps and `maxMultiPixels` rendered pixels
  together (one maximal staticmap), since eight maximal components
  asked for ~8 GiB.
- **The image format is validated** (`FormatError`, next to
  `SizeError`) on staticmap, on the multistaticmap composite and on
  each of its components, as `/tile` has always validated it. It is
  not only an encoder choice: `Path()` and `BasePath()` interpolate it
  into a filesystem path, which `handlePregenerateResponseBytes` hands
  to `AtomicWriteFile` (MkdirAll + create + rename) for
  `?pregenerate=true` — on public, unauthenticated routes. Nothing
  downstream refuses a bad one first: `EncodeImage` falls back to PNG
  for an extension it doesn't know. An absent format still means the
  server default, not a rejection.
- `/tile` refuses z outside 0..22 and x/y outside 0..2^z-1: each
  out-of-pyramid request rendered and cached a junk file the tile cache
  page can't attribute to a style. The tile store's `parseTileURL`
  range-checks the same way, which also keeps `tileKey` (29-bit x/y)
  collision-free.
- **A style ID is one path element** (`models.ValidStyleID`). It is
  joined into paths as written: a local style's folder, and
  `Cache/Tile/<id>-…` for every style. Local IDs are held to
  `[A-Za-z0-9_-]` by `PrepareStyle`, and `/tile` and `/staticmap`
  check what they are given. Two ways around that were open. An
  external style could be added with any ID, so its tiles were written
  wherever the ID pointed; it is now refused when added and skipped
  when loaded. And multistaticmap components skip the staticmap
  handler's validation: `basic/.` passed the stat for `style.json`
  and failed only in `PrepareStyle`, as a render that ran (a 500,
  charged). The multi handler checks each component.
- Regression hotspot. `77e68a8` reverted a scale>1 viewport bypass;
  `3f345cd` added per-scale pools. Exercise scale=1 **and** scale=2
  whenever you touch viewport/tile math.
- **Executor-binding still invariants** (`goWorker.awaitStill`, the
  core-worker driver): a static-mode map renders only for a still.
  `RequestStillImage` submits its own frame demands (token
  `MLN_FRAME_DEMAND_TOKEN_STILL_IMAGE`) and resubmits after any that ends
  before the image renders (FFI #1110), so the host submits no demands
  and issues no `Barrier` — those existed only to drive and then end
  host demands. The await only waits: on the still's Future, on
  FrameWake (results are drained to record them and to fail fast on
  TargetNotReady or Failed, after which the still would never render),
  and on `mapErr`.
  Results queued at render start belong to an earlier still and are
  flushed, but counted: the completing frame's result can trail the
  Future past the final drain (~8% of renders in prod), so discarding
  them uncounted undercut the frame-result metric. The readback may
  follow as soon as the Future completes.
- **Map failures.** The runtime event handler (`handleEvents`) runs on
  the runtime's native thread: it may only record state and do
  non-blocking sends — no blocking, no `Await`, no runtime calls that
  wait. Events are dropped until a handler is set, so it is set before
  `CreateMap`.
  - A style is set once per worker, in `init` (a reload builds new
    pools, never restyles a map). Since FFI 0.202611 the style command
    completes only after the style document loads and parses, and fails
    on a parse error or missing file, so a bad style fails worker start
    and the pool build reports it at once; a failed rebuild on reload
    leaves the old pool serving. No style-failure event or state is
    needed. `TestBadStyleFailsFast` and
    `TestReloadWithBrokenStyleKeepsServing` guard it.
  - A render error ends no still. It goes to `mapErr`, which is flushed
    at render start: the map renders only for a still, so a leftover
    belongs to a render that already failed on it.
  - Glyph and sprite load failures fail the pending still with a bare
    native error, so the handler records the resource
    (`resourceFailed`) and the await names it in the render error. The
    event can trail the still's Future, so a failed still waits up to
    100 ms for it. The record is cleared when a still completes, never
    at render start: a failed sprite fails every later still with no
    new event, and must keep its name. Each still re-requests glyph
    ranges that failed earlier (FFI 0.202611), so a glyph failure no
    longer retires the worker, and glyphs that appear later render
    (`TestGlyphFailureRecoversWithoutRetirement`). Since 0.202612 a
    still that draws none of the missing glyphs races the retried
    request and may complete, where 0.202611 always failed it; either
    way a failure is named
    (`TestFailedGlyphsStayNamedOnLaterStills`). Failures are counted
    and warned once per resource per pool.
  `RenderFrameFinished` events do not exist in static mode (mbgl gates
  them to Continuous) — don't build logic on them. A session `Resize`
  completes once the map and driver apply the extent and the map
  publishes its snapshot. The worker starts it, runs the still, then
  checks its completion; `curW/curH` track the extent from the resize's
  *acceptance* (it applies even if that render fails), and any
  uncertainty zeroes them so the next render resizes. The scale is the
  map's, fixed per pool. The camera command's completion is checked the
  same way — an uncommitted camera would serve the previous view (a
  command's `Await` returns an error when it fails or is cancelled;
  there is no disposition to check). `DrainFrameResults` returns an
  empty slice when the queue is empty; a `Failed` result means the
  session failed, and fails the render with `GetFailure()`.
  There is no cancel for a pending still and the map refuses a second
  one, but an abandoned still keeps rendering itself: settling is a
  bounded wait for its Future, else the worker is poisoned. A still
  whose Future is already done (it failed) needs no settling: don't
  poison for that.
  Blocking `Future.Await` is safe under the core-worker driver; the
  caller-graphics-thread driver self-deadlocks on it — do not
  reintroduce that driver without restoring a host service loop.
- **One GPU device.** `NewGoPoolRenderer` creates one `GPUDeviceHandle`
  and every worker attaches its session to it with `Attach` (offscreen
  target). `gpuDeviceOptions` (native_linux.go) names OpenGL with the
  desktop GL client API: the library would otherwise pick Vulkan
  whenever a Vulkan driver is installed, and GLES within OpenGL, and
  under Mesa's software drivers both were slower (lavapipe's tail
  worst). The library opens Mesa's surfaceless EGL platform itself, so
  the image needs no `EGL_PLATFORM`. Only `Close` releases it, and only
  after in-flight builds (`builds`) finish: a cold build or a reload's
  rebuild attaches workers before its pool is in `r.pools`. Teardown
  releases session, map, runtime in that order, each awaited within the
  settle budget; once one fails or overruns, it and the rest are
  `Dispose`d. Tests that build a pool directly pass `newTestDevice(t)`,
  or each session makes its own device with the library defaults.
  `Resize` takes a `LogicalExtent`, whose scale factor is the pool's
  ratio.
- **Link model.** native_linux.go imports the release's linux-gnu preset
  modules, which link maplibre-native-c statically (each only on its
  own GOARCH). The binary then needs only libc, libm and libgcc_s; the
  library dlopens `libEGL.so.1` at runtime. The binding and both
  presets must be the same version (a mismatch panics at startup); the
  Dockerfile's build stage asserts it. No `mln_pkgconfig` tag: that
  links a pkg-config library instead of the preset.

## Tile provider (shared renderer resource provider)

- One process-wide `TileStore` (SQLite pool + byte-bounded LRU of
  decompressed tiles) serves every worker via the binding's resource
  provider; `RENDERER_TILE_PROVIDER=off` is the kill switch back to the
  native mbtiles source, and any store-open failure degrades the same
  way. `RENDERER_TILE_CACHE_MB` bounds the LRU (default 64).
- With the provider active, each worker runtime's mbgl ambient cache
  is set to 0 (`RENDERER_AMBIENT_CACHE_MB` overrides). mbgl otherwise
  keeps a per-worker copy of every tile and, before using it, asks the
  provider to revalidate — which the provider answers by resending the
  tile, so half the provider calls were duplicate deliveries. Off was
  ~25% faster per render and ~20–130 MB lighter on the real-data smoke,
  with identical PNGs. Raise it only for a local style with remote
  (non-provider) sources, which would otherwise refetch every render.
- The custom `rampardos://tile/` scheme is what routes tiles to the
  provider: mbgl only consults providers for network-path URLs, so
  styleprep inlines a TileJSON with that scheme instead of an
  `mbtiles://` url. The provider registers a route for that scheme
  only, so other network requests pass through to native loading
  without a callback, and file:// glyphs/sprites never reach it.
  Answering (`Complete`/`PassThrough`) ends the request handle whatever
  it returns; a refused answer fails the request.
- The provider must return DECOMPRESSED tile bytes (mbgl's network path
  assumes HTTP already undid Content-Encoding) and must flip XYZ→TMS
  rows for the mbtiles query. maxzoom in the inline TileJSON is what
  makes overzoom work.
- Dataset activate/combine retargets the mbtiles symlink; ReloadStyles
  reopens the store, drops the tile LRU, and rebuilds the inline
  TileJSON before re-preparing styles.
- A server started without a dataset (fresh install) has no store, so
  ReloadStyles opens one once the dataset is there; otherwise it stayed
  on the native path until a restart. `store` and `ambientCacheBytes`
  can therefore change after construction: read them under `mu`. They
  change only together with `gen`, so `loadPool` takes them at its gen
  check (`TestReloadOpensTileProviderAfterStartWithoutDataset`).

## Cache intent: nocache, TTL, owned

- `nocache=true` bypasses the composite LRU **read** (forces a fresh
  render) but still writes the result back and still dedupes concurrent
  siblings via singleflight. It does not touch the tile or marker
  caches — those have their own freshness rules.
- `nocache=true` + `pregenerate=true` with no explicit `ttl` defaults
  `ttl=30` so the returned URL lives long enough for the consumer to
  fetch the file. `nocache` itself doesn't affect the disk lifetime.
- The expiry queue is **extend-only**: a shorter TTL never shortens an
  existing entry. This is the only reason concurrent TTL / owned
  requests don't delete each other's files.
- `OwnedThreshold` requires a `CacheCleaner` for the target folder. With
  no cleaner, `Unown` is never called and the owned set grows for the
  process lifetime.

## Base vs final path (image-first, in-memory)

- The hot path's primary currency is `image.Image`, not bytes.
  `ensureBase` returns `image.Image`; `generateStaticMap` and the
  public `GenerateStaticMap` return `image.Image`; the multi
  composer consumes `[]image.Image` from component calls. Encoding
  happens once per HTTP response at the boundary via
  `http.ServeContent(…, bytes.NewReader(encoded))`. No disk
  round-trip on the critical path for local-style requests.
- `CompositeImageCache` (`services.GlobalCompositeImageCache`) is
  the cross-request burst-sharing mechanism. Keyed by path. Holds
  base renders, final staticmaps and multistaticmap composites as
  `image.Image`. **Bounded by decoded-pixel bytes**
  (`COMPOSITE_IMAGE_CACHE_MB`, default 128), not entry count: a
  scale=2 multi composite is tens of times a scale=1 staticmap, and
  the old count bound (200) reached ~1 GB of heap in prod (#34).
  Reuse is burst-only: a large install saw 0.2% final-staticmap hits
  over 12 h, base ~6%. A bigger budget buys almost nothing and costs
  twice its size in heap under GOGC=100.
  `COMPOSITE_IMAGE_CACHE_SIZE` (default 1000) is only a secondary
  cap. An image bigger than the whole budget is not cached.
- Count a lookup once: the fast-path `Get` records hit/miss; the
  double-checked lookup inside singleflight must use `Recheck`.
  `rampardos_composite_cache_lookups_total{kind}` and
  `..._kind_bytes{kind}` split base / final / multi, to show which
  kind earns its memory.
- The pregenerated fetch-back (`/staticmap/pregenerated/{id}`) is
  served from the disk file and never consults this cache.
- Shared bases (N users, same viewport, different drawables) and
  shared components (multi requests reusing panel viewports) both
  hit this cache without triggering any PNG round-trip. The
  encode-on-serve cost is the only encode in the non-pregenerate
  hot path.
- `baseSfg` dedupes concurrent base renders; the outer `sfg`
  dedupes final-path generation. Followers share the leader's
  image pointer via the sfg return value.
- `staticMap.BasePath()` is the LRU key for base images;
  `staticMap.Path()` for final staticmaps. Both stable across
  process lifetime.
- **Disk writes happen only for `?pregenerate=true`.** Neither
  local-viewport nor external-style tile stitching persists the
  stitched base anymore — both produce an `image.Image` that goes
  into the LRU. Individual tile files (`Cache/Tile/*.png`) are
  still disk-backed for cross-restart tile-download reuse; it's
  the stitched basePath that's gone.
- **Enqueue invariant:** `services.GlobalExpiryQueue.Add` (via
  `enqueueWithBase`) is only called from
  `handlePregenerateResponseBytes`, right next to the
  `AtomicWriteFile`. Every disk file has exactly one matching
  expiry registration. Handler code above does not call
  `enqueueWithBase` — adding one for a file that was never written
  was a latent footgun in the pre-bytes-first pipeline.
- **No disk fallback for long-tail reuse.** Requests without a TTL
  no longer benefit from a 7-day disk cache on duplicate responses.
  Reuse is LRU-bounded (~minutes at 200 slots). Accepted because
  poracle's burst-share window fits inside the LRU; long-window
  regeneration cost is ~50 ms single / ~150 ms multi.

## Singleflight cancellation

- `sfg.Do` callbacks use `context.WithoutCancel(ctx)` for the shared
  generation. A leader's client disconnect must not abort the render
  for followers that are still subscribed. Any new `sfg.Do` site must
  follow this pattern.
- `WithoutCancel` also drops the deadline, so anything blocking inside
  must bound itself. Tile and marker downloads pass
  `services.AssetDownloadTimeout` to `DownloadFile` (the download
  client bounds only response headers): an upstream stalling mid-body
  held the tile's key, every waiter and any seed job forever.
- For the same reason `acquireGlobal` bounds the wait for a global
  render slot by the render timeout, as `dispatch` bounds the wait for
  a worker: with every slot busy, detached renders queued forever
  instead of failing with a deadline error (504).

## ReloadStyles

- Reload **rebuilds** every active pool; it never calls `SetStyleUrl`
  on a running map. A map keeps the tiles it has loaded across a style
  change, so after a dataset switch a reloaded-in-place worker went on
  rendering the old dataset (provider on or off).
  `TestReloadStylesFollowsDatasetSwitch` guards it.
- `loadPool` runs outside the write lock so in-flight renders keep
  going. The swap replaces only the keys it rebuilt, never
  `r.pools` wholesale: a pool a concurrent `getOrCreatePool` added
  stays, and a pool whose rebuild failed keeps serving — unless its
  `style.json` is gone, in which case the pool is dropped
  (`TestReloadDropsRemovedStyle`).
- `TileStore.Reopen` returns the new dataset's TileJSON and swaps only
  once it is built, so the store and the pools never describe different
  datasets. A dataset without `maxzoom` metadata takes the deepest zoom
  in its tiles table.
- `getOrCreatePool` builds outside `mu` too (singleflight per key):
  holding the write lock for a pool's startup stalled every warm pool.
  A pool whose build overlapped a reload (`r.gen` moved) is discarded
  and rebuilt, since it may hold the previous dataset's TileJSON; it is
  never installed, even when the retries run out. The render slot is
  taken only after the pool resolves, so a cold build holds no slot.
- Old pools are closed after the swap, while requests may still be
  dispatching to them. So `cmds` is never closed: `close` closes
  `done`, which stops the workers and makes `dispatch` return
  `errPoolClosed` for a render no worker took, and
  `renderViewportImage` retries it on the replacement pool.
- A reload that runs out of time has already moved the store and `gen`
  to the new dataset, so it swaps in the pools it built and **drops**
  the ones it didn't reach (only if still the pool it started with);
  `getOrCreatePool` rebuilds them from the current config. Returning
  with the old pools installed left them rendering the old dataset's
  tiles (`TestReloadOutOfTimeDropsUnbuiltPools`).
- `style.prepared.json` must be written via `fileutil.AtomicWriteFile`
  (tempfile + rename). Workers spawned by one `loadPool` read this
  file; plain `os.WriteFile`'s truncate window exposes a zero-length
  file to them.
- Every pool of a style (each scale) shares that file, and a worker
  reads it whenever it starts, including ones grown later. So
  `loadPool` writes it under `prepMu` only while its config's `gen` is
  current: a stale build overwrote the new dataset's TileJSON.
- `TileStore.Close` is terminal: `Close` does not take `reloadMu`, so a
  reload can `Reopen` after it, and must not revive the store.

## Admin auth

- `/admin` is wrapped in `http.CrossOriginProtection`, and that is the
  only CSRF defence: there are no tokens. Keep every state-changing
  admin route a POST/PUT/DELETE (a GET is never checked), and keep new
  admin routes inside that `Route`. That rules out WebSockets for
  actions: one opens with a GET. Dataset download and delete were
  WebSockets; they are a POST and a DELETE now, with progress from
  polling `/datasets/downloads`.
- Basic auth stays accepted for scripts, but a failed or missing login
  never sends `WWW-Authenticate`: the browser would then show its own
  dialog and cache those credentials, which is what made the old
  dashboard CSRF-able and impossible to log out of.
- `/metrics` takes a bearer token (`METRICS_TOKEN`), because the
  metrics' labels carry style IDs, dataset names and the upstream hosts
  this server fetches from, and this server's only port is the public
  one. **Empty closes it rather than opening it** — the deliberate
  break: an install that upgrades without setting the var loses its
  scraping until it does. A refusal is a 404, not a 401, so a guarded
  endpoint and one that was never mounted look the same; and like the
  admin login it never sends `WWW-Authenticate`. A refusal is counted
  as `metrics_auth`, not `admin_auth`, which is the signal for a
  password-guessing run. Nothing limits guesses at the token — its
  length is the defence, and startup warns when it is short.
- Sessions are in memory (`sessionStore`), so logout really revokes and
  a restart signs everyone out. Form and Basic logins share one
  failure limit per client, keyed (`loginKey`) on the address
  `ClientIP` resolved: the address for IPv4, the /64 for IPv6, as
  `renderKey` does. Per address, one IPv6 client had 2^64 counters
  and met only the global limit, which shuts password logins for
  everyone: it could keep them shut for as long as it liked.
- **Client address** (`custommw.ClientIP`, not chi's `RealIP`). chi
  believed `True-Client-IP`, `X-Real-IP` and the *first*
  `X-Forwarded-For` entry from any peer, so one header gave each
  request a fresh address — a fresh render budget and login count.
  Now a header counts only from a peer in `TRUSTED_PROXIES` (default:
  loopback and private ranges), and `X-Forwarded-For` is walked from
  the right to the first entry that is not a trusted proxy. Only that
  header is read: the single-valued ones carry no chain, so a proxy
  that doesn't set them forwards the client's own value and nothing
  could tell. Don't add them back as a fallback.
- `loginLimiter.attempt` counts an attempt as a failure *before* the
  password check and `succeeded` takes it back: checking first and
  counting after let parallel guesses all pass. Where a forged
  X-Forwarded-For is still believed (a trusted-proxy list wider than
  the real proxies, a proxy that passes the header through) a forger
  gets a fresh IP per guess; the global limit
  (`maxGlobalLoginFailures` per window) bounds that, at the cost that
  a flood blocks password logins for everyone until the window ends
  (sessions keep working).
- The session cookie's `Secure` flag (`isHTTPS`) follows
  `X-Forwarded-Proto` or the `Origin` of the login POST. The Origin is
  there because a proxy sends the first only when configured to, and
  it can be believed for this: `CrossOriginProtection` passes only a
  same-origin POST, and the flag goes on the requester's own cookie.
  No HSTS is sent: this server does not terminate TLS, and the header
  covers every port of the host, including a plain-HTTP one the
  operator may still use directly.
- `/admin/metrics` serves the Prometheus handler behind the login:
  the dashboard's link to `/metrics` could never work, a browser
  cannot send the bearer token.
- **pprof is an admin route** (`mountPprof`, `/admin/debug/pprof`,
  only with `PPROF_ENABLED`). At `/debug/pprof` it answered anyone,
  and `?seconds=` held a profile open with the request deadline
  detached. It could not simply be wrapped in the login where it was:
  the session cookie is scoped to `/admin`. `pprof.Index` cuts the
  literal `/debug/pprof/` off the path to find a profile's name, so
  it gets the path with `/admin` stripped; without that every profile
  URL shows the index (`TestPprofServesProfilesUnderAdmin`).
- **Response headers.** `NoSniff` is on every route: the server stores
  and serves bytes other people chose. `AdminHeaders` is on `/admin`:
  no framing (SameSite=Lax keeps the cookie out of a frame on another
  site, not on a sibling subdomain, and a click inside the framed
  dashboard is same-origin, so `CrossOriginProtection` passes it) and
  `Cache-Control: no-store` as a default. A handler that sets its own
  `Cache-Control` replaces it; the font preview does, or every font
  is refetched on each visit. The CSP names no script sources: the
  pages use inline scripts and handlers.

## Tile admin (map, tile cache, seeding)

- The tile cache page attributes `Cache/Tile` files to a style by
  matching **installed style IDs** (longest first) plus a well-formed
  `z-x-y-scale[-size].format` suffix: IDs may contain `-`, so splitting
  the name is ambiguous. Files no installed style owns are "unknown";
  purging those is refused when no styles are known, or a failed style
  lookup would empty the whole cache. The purge uses the ID list
  `StartPurge` checked, never a second lookup, which could fail after
  the check passed. A purge also drops the style's
  entries from `GlobalTileImageCache`, or stitching keeps serving them.
- Seeding goes through `TileHandler.SeedTile` (`GenerateTile` without
  the served-traffic stats and tile-generate metrics), so seeded tiles
  land under the same name `/tile` serves, but a big seed doesn't
  inflate the dashboard's tile counts or hit ratios. A tile already
  cached is still touched, so the cache cleaner keeps it. Zooms in a seed request are
  `/tile` zooms; the map converts from its 256-px zoom (512 tiles are
  one zoom lower, Leaflet `zoomOffset: -1`).
- External styles download from a third party: a seed for one is capped
  at `MaxExternalSeedTiles` and runs with concurrency 1. A careless
  whole-country seed of Google Satellite earned 404s within seconds.
- `clipToCoverage` limits a seed to tiles overlapping an active
  dataset's bounds; it never caps zoom, since clients do request tiles
  past the dataset's maxzoom (the renderer overzooms). The map's count
  comes from `/seed/estimate`, which shares `planSeed` with the start,
  so the number shown is the job that runs. Unknown coverage (a dataset
  without bounds) seeds the whole area. After a selective combine every
  pre-existing dataset counts as active (the selection isn't recorded):
  over-counting only clips less.

## Request bodies (render routes, debug logging)

- `/staticmap` and `/multistaticmap` decode a JSON body from anyone,
  and a JSON decoder holds the whole value in memory. `MaxBody` caps
  the body (`RENDER_MAX_BODY_MB`, default 8) and the time it may take
  to arrive (`REQUEST_TIMEOUT`). The server has no `ReadTimeout` and
  must not get one: a dataset upload on the admin side runs for as long
  as it takes. The request deadline does not cover this, being on the
  context, which a blocked body read never looks at.
- `MaxBody` **reads the body itself** and hands on a buffer. One
  place then answers 413 or 408, where each handler would report its
  failed decode as invalid JSON, and the read deadline covers the body
  only: it is lifted once the body is in, so a render may take longer
  (`TestMaxBodyDeadlineDoesNotBoundTheHandler`). On a refusal the
  deadline stays and the connection is closed, so the server's own
  drain of the rest of the body cannot wait on the client.
- Order on the render group: limiter, `MaxBody`, `DebugRequestBody`.
  The limiter first, so the bodies one client has in flight are
  bounded by its burst before any is read.
- `DebugRequestBody` is mounted on the render routes only and refuses
  `/admin` wherever it is mounted. On the whole router it printed the
  login form, username and password, to stdout while debug was on,
  and, running ahead of the login, buffered and logged 32 MB bodies
  for anyone on any path.

## Render rate limit

- `/staticmap` and `/multistaticmap` are public and unauthenticated, so
  a per-IP token bucket (`RenderLimiter`, `RENDER_RATE_PER_MINUTE` /
  `RENDER_RATE_BURST`, 0 disables) caps how much render work one client
  may cause. It is **not** there to keep the server up: the renderer's
  global semaphore already bounds concurrent renders, and an overload
  queues and then 504s at `REQUEST_TIMEOUT`. What the semaphore does
  not decide is *whose* work fills that queue.
- It charges **after** the handler, and only when the render really ran
  (`custommw.ChargeRender`, keyed off the `cached` flag the generate
  path already returns). A 304, a composite-cache hit and a rejected
  parameter are free. That is the whole point: poracle's burst is many
  requests sharing a viewport, which the caches absorb, while a caller
  sweeping parameters misses every cache and pays per request. Charging
  up front made those two indistinguishable.
- The charge is keyed on `rendered` (this request ran the generation),
  **not** on `!cached`. A singleflight follower gets the leader's
  result, `cached=false` included — the stats rightly count a fresh
  image — so charging on it billed N concurrent requests for one
  viewport N times for one render. `rendered` is set inside the
  `sfg.Do` callback, which runs in the leader's call only
  (`TestSharedRenderIsRenderedByOneCaller`).
- `RENDER_RATE_EXEMPT` (default: loopback and private ranges) is never
  limited or charged. The install's own consumer is one address whose
  requests nearly all miss the caches (0.2% final hits on a large
  install), so at the default rate it was the first client refused.
  The default is safe only because `ClientIP` no longer lets a public
  caller claim a private address.
- Admission **claims** a token (`reserve`) and the handler's return
  settles it: a render spends it, a free request hands it back. A
  check against spent tokens alone let one client start any number of
  renders on a single token, since none had been charged when the
  rest were admitted; the debt was booked after the queue was full.
  The cost: a client can have at most as many requests in flight as it
  has tokens, free ones included, so concurrent duplicates beyond that
  get a 429 instead of joining the shared render. `pruneLocked` must
  skip buckets with requests in flight, or their claims are lost.
- `/tile` has **its own limiter** (`TILE_RATE_PER_MINUTE` /
  `TILE_RATE_BURST`, default 600 / 200) on the tile route only, inside
  the CORS group so a browser can read the 429. It shares the exempt
  networks, not the budget: a map client asks for a screenful of tiles
  at once, which the staticmap burst of 20 would refuse outright.
  Without it a sweep over tile coordinates filled the very queue the
  staticmap limit shares out. It charges on `ran` from `generateTile`
  (set when the singleflight callback reached a render or a download),
  so cached tiles and followers are free. Seeding and staticmap
  stitching call the handler directly and are never charged here.
- All three routes charge through `chargeRender`: a generation that
  ran is charged **even when it failed** (a timed-out render held a
  worker), except for `renderer.ErrUnknownStyle`, which the renderer
  learns from one stat before any pool exists — a rejected parameter,
  and those are free.
- A bucket must hold a whole token: `NewRenderLimiter` raises a burst
  under 1 to 1. Admission needs one token, so a smaller bucket
  refused everyone for good.
- Budgets are keyed by `renderKey`: the address for IPv4, the /64 for
  IPv6. An IPv6 client is handed a whole /64, so a bucket per address
  was 2^64 budgets with nothing forged. The login limiter still keys
  per address; its global limit is what bounds that.
- Tracked IPs are capped (`maxTrackedRenderIPs`) because a client can
  still hold many addresses (an IPv6 prefix, or forged headers where
  the proxy list is too wide). The cap is counted separately from the
  login limiter's: a flood of addresses on these public routes must not
  evict the entries holding back a password-guessing run. When the map
  is full of live entries a fresh address is served from a scratch
  bucket rather than evicting a tracked one.

## Asset fetches (markers, external tiles)

- Marker URLs arrive on `/staticmap`, which is public and
  unauthenticated, so the requester picks what this server connects to.
  `AssetHostPolicy` refuses private, loopback, link-local (cloud
  metadata), CGNAT, unique-local and unspecified addresses, and any
  scheme but http(s).
- What is refused is the `blockedNetworks` table in `ssrf.go`: every
  range the IANA special-purpose registries mark as not globally
  reachable. It replaced a chain of `net.IP` helpers, which covered
  loopback, private, link-local and multicast and left the rest open
  (`0/8`, `198.18/15`, `240/4`, 6to4, Teredo, IPv4-compatible). Add a
  range as a line there, with a line in `TestBlockedIPClassification`.
  The NAT64 well-known prefix is the one range judged by the IPv4
  address it carries rather than refused whole.
- The check runs in the dialer's `Control` hook, **not** on the URL.
  The client follows redirects, so a public-looking URL can still land
  on 169.254.169.254, and a name resolved up front can resolve
  differently when it is dialled (DNS rebinding). Dial time is the only
  point where the address is final — `CheckURL` is just a cheap first
  pass for scheme and host.
- `ASSET_ALLOWED_HOSTS` exempts named hosts, for an operator serving
  markers from inside their network. The exemption is **by name only**:
  an IP literal is never exempt, because exempting an address frees
  every host that resolves to it — including a redirect target that
  merely shares it. A test covers that bypass; it caught a real one.
- `ErrBlockedAddress` never names the address. The caller chose the
  URL, so a distinguishable error would make this endpoint a port
  scanner.
- External style tiles go through `DownloadConfiguredFile`, markers
  through `DownloadFile`. A tile URL is the admin's (only the tile
  numbers come from the request), and an internal tile server is an
  ordinary thing to point a style at; behind the marker policy it
  broke on upgrade, and one configured by IP literal could not be
  allowlisted at all. The configured fetch lets through **only the
  host of its own URL**, for that fetch — a redirect elsewhere is
  judged like a marker URL, so a third-party tile server still cannot
  send this server to 169.254.169.254.
- That path has **its own client and transport**, and must keep them.
  A transport reuses connections by host and port without dialling, so
  on a shared one a marker URL naming the internal tile server would
  ride a connection the configured fetch opened, past the dial-time
  check. `TestConfiguredDownloadReachesAnInternalHost` covers it.
  Never hand `DownloadConfiguredFile` a URL or host from a request.
- A marker is bounded twice, because its URL is the requester's:
  `AssetMaxBytes` (16 MiB) on the download, checked against the
  announced length and again while reading, since a chunked body
  announces none; and `maxMarkerPixels` on the decode
  (`loadMarkerImage`), since a decoder allocates for the dimensions
  the header claims — 33 bytes announcing 60000×60000 asked for
  ~13 GiB. The timeout alone bounded neither. Tiles share the byte
  bound and not the pixel one: their URLs are the admin's.
- **A local marker name stays inside `Markers/`** (`Marker.PathError`,
  checked as `MarkerError` by the staticmap handler and per
  multistaticmap component, and again when drawing). A name that is not
  an http(s) URL is read as `Markers/<name>`; with `../` it drew any
  image the server could read (cached maps, tiles, sprites) onto a
  public map. The check is lexical (`filepath.IsLocal`), so subfolders
  and an operator's own symlinks inside `Markers/` keep working.
- A marker that fails (download, fallback, decode, missing local file)
  is left off and the map is still served. `WarnMarkerFailure` logs
  it, throttled per marker (`markerWarnInterval`): Poracle repeats the
  same URL and a failed download is not cached, so a dead marker host
  logged on every render. The tracked set is capped, because the URLs
  are the requester's, and every logged value is shortened (a fetch
  error quotes its URL). A URL marker missing at draw time is not
  warned again: its download already was.
- The dataset download manager has its own client and is admin-only, so
  it is deliberately not behind this policy: an operator may well pull
  an mbtiles from a host inside their network.

## Template versions

- A save keeps the content it replaces as `<name>.json.<unix>`, where
  the number is when that save ran: the time the copy was *replaced*,
  not when it was written. The editor's history derives a copy's save
  time from the next-older copy's number (the save that wrote it), and
  the live file's from its mtime. Keep one copy per content-changing
  save, named that way, or the history labels go wrong. An unchanged
  save keeps no copy; two saves in one second take the next free
  number rather than overwrite.
- A rename moves the copies and the test data along, and a new or
  renamed template may not replace an existing one (409): the editor
  used to overwrite silently. The newest `maxTemplateVersions` (100)
  are kept.

## Public API: TileJSON and CORS

- TileJSON is `/tile/{file}` with a `.json` suffix check, not
  `/tile/{style}.json`: style IDs may contain dots, and chi ends a
  `{param}` at the first one.
- CORS wraps only the public read routes (tiles, TileJSON, `/styles`),
  never with credentials. Keep it off `/admin`, where
  `CrossOriginProtection` is the CSRF defence.
