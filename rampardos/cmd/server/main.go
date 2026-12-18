package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/lenisko/rampardos/internal/config"
	"github.com/lenisko/rampardos/internal/handlers"
	"github.com/lenisko/rampardos/internal/handlers/views"
	custommw "github.com/lenisko/rampardos/internal/middleware"
	"github.com/lenisko/rampardos/internal/models"
	"github.com/lenisko/rampardos/internal/services"
	"github.com/lenisko/rampardos/internal/services/renderer"
	"github.com/lenisko/rampardos/internal/static"
)

func main() {
	// Load configuration first
	cfg := config.Load()

	// Initialize runtime settings (includes logging setup)
	debugMode := os.Getenv("DEBUG") == "true"
	services.InitGlobalRuntimeSettings(debugMode)

	slog.Info("Configuration loaded", "timeout", cfg.RequestTimeout, "debug", debugMode)

	// Initialize Pyroscope profiling if configured (profiler retained for graceful Stop on shutdown)
	pyroscopeProfiler := services.InitPyroscope(cfg)

	// Parse external styles from environment
	var externalStyles []models.Style
	for _, env := range os.Environ() {
		if strings.HasPrefix(env, "TILE_URL_") {
			parts := strings.SplitN(env, "=", 2)
			if len(parts) != 2 {
				continue
			}
			key := strings.TrimPrefix(parts[0], "TILE_URL_")
			key = strings.ReplaceAll(key, " ", "")
			key = strings.ToLower(key)

			external := true
			externalStyles = append(externalStyles, models.Style{
				ID:       strings.ReplaceAll(key, "_", "-"),
				Name:     cases.Title(language.English).String(strings.ReplaceAll(key, "_", " ")),
				External: &external,
				URL:      parts[1],
			})
		}
	}

	// Add Google Satellite style if enabled
	if cfg.ExperimentalGSat {
		external := true
		externalStyles = append(externalStyles, models.Style{
			ID:       "google-satellite",
			Name:     "Google Satellite",
			External: &external,
			URL:      "https://mt1.google.com/vt/lyrs=s&x={x}&y={y}&z={z}",
		})
		slog.Info("Experimental Google Satellite style enabled")
	}

	// Initialize metrics
	services.InitMetrics()

	// Initialize HTTP service. Marker fetches refuse non-public
	// addresses: marker URLs arrive on a public, unauthenticated
	// endpoint. External style tiles may reach the host an admin
	// configured, wherever it is, but nothing it redirects to.
	services.InitHTTPService(cfg)
	if hosts := services.AssetAllowedHosts(); len(hosts) > 0 {
		slog.Warn("Asset fetches may reach non-public addresses for these hosts",
			"hosts", hosts, "var", "ASSET_ALLOWED_HOSTS")
	}

	// Initialize services
	fileToucher := services.NewFileToucher()
	fileToucher.Start()

	statsController := services.NewStatsController(fileToucher)
	fontsController := services.NewFontsController("TileServer/Fonts")
	stylesController := services.NewStylesController(externalStyles, "TileServer/Styles", fontsController)

	// Initialize the renderer (lazily creates in-process worker pools).
	rendererCfg := renderer.Config{
		PoolSize:         cfg.RendererPoolSize,
		StylePoolSize:    cfg.RendererStylePoolSize,
		StylePoolMin:     cfg.RendererStylePoolMin,
		StylePoolIdleTTL: cfg.RendererStylePoolIdle,
		RenderTimeout:    cfg.RendererRenderTimeout,
		StartupTimeout:   cfg.RendererStartupTimeout,
		StylesDir:        absPath("TileServer/Styles"),
		FontsDir:         absPath("TileServer/Fonts"),
		MbtilesFile:      absPath("TileServer/Datasets/Combined.mbtiles"),
		// DiscoverStyles re-scans the disk each time it's called, so
		// new style directories added after startup are picked up on
		// ReloadStyles (admin "Reload Styles" button or dataset change).
		DiscoverStyles: func() ([]string, error) {
			return stylesController.GetLocalStyleIDs()
		},
	}
	localStyleIDs, _ := rendererCfg.DiscoverStyles()

	// The in-process Go renderer is the only backend. It requires a
	// Linux build with CGO (it links maplibre-native-c statically); elsewhere the
	// stub returns a clear error rather than silently degrading.
	renderEngine, err := renderer.NewGoPoolRenderer(rendererCfg)
	if err != nil {
		slog.Error("Failed to initialise renderer", "error", err)
		os.Exit(1)
	}
	// renderEngine.Close() is called explicitly during shutdown (after the
	// SIGHUP goroutine drains) to avoid a race between the goroutine and Close.

	// Canary render: ensures the pool is live before we bind HTTP port.
	// A fresh install has a style (setup.sh adds one) but no dataset
	// yet, and the dataset is chosen in the admin UI: failing the
	// canary then would keep that UI from ever coming up. os.Stat
	// follows the symlink, so a link to a deleted dataset counts as
	// missing too.
	_, datasetErr := os.Stat(rendererCfg.MbtilesFile)
	switch {
	case len(localStyleIDs) > 0 && datasetErr != nil:
		slog.Warn("No active dataset: skipping the renderer canary. Local styles fail to render until a dataset is activated in /admin/datasets",
			"mbtiles", rendererCfg.MbtilesFile, "error", datasetErr)
	case len(localStyleIDs) > 0:
		canaryCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := renderEngine.Render(canaryCtx, renderer.Request{
			StyleID: localStyleIDs[0],
			Z:       0, X: 0, Y: 0,
			Scale:  1,
			Format: models.ImageFormatPNG,
		}); err != nil {
			slog.Error("Startup canary render failed", "error", err)
			os.Exit(1)
		}
		slog.Info("Renderer canary passed", "style", localStyleIDs[0])
	}

	// Dataset reload callback: rebuild pools and drop the tile cache.
	// Bumping the content-version epoch invalidates every cached
	// client response — same URL may produce different bytes against
	// the new dataset.
	reloadTileserver := func() error {
		reloadCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := renderEngine.ReloadStyles(reloadCtx); err != nil {
			return fmt.Errorf("renderer reload: %w", err)
		}
		handlers.BumpContentVersion()
		return nil
	}
	datasetsController := services.NewDatasetsController("TileServer/Datasets", reloadTileserver)
	templatesController := services.NewTemplatesController("Templates")

	// Initialize Jet template renderer (loads templates into memory)
	if err := services.InitGlobalJetRenderer("Templates"); err != nil {
		slog.Error("Failed to initialize Jet renderer", "error", err)
		os.Exit(1)
	}

	// Initialize cache index for fast cache lookups
	services.InitGlobalCacheIndex()
	if cfg.MarkerImageCacheSize > 0 {
		services.GlobalCacheIndex.SetMarkerImageCacheSize(cfg.MarkerImageCacheSize)
	}

	// Skip the PNG decode on every base-map stitch — pprof showed
	// image.Decode at 54% of CPU before this cache existed. Bounded by
	// bytes; the entry count is a secondary cap.
	services.InitGlobalTileImageCache(cfg.TileImageCacheSize, int64(cfg.TileImageCacheMB)<<20)

	// Cross-request burst-sharing cache for base renders, final
	// staticmap outputs and multistaticmap composites. Replaces the
	// short-TTL disk cache for the non-pregenerate hot path. Bounded
	// by bytes; the entry count is a secondary cap.
	services.InitGlobalCompositeImageCache(cfg.CompositeImageCacheSize, int64(cfg.CompositeImageCacheMB)<<20)

	// Initialize image settings
	services.InitImageSettings(cfg)

	// Initialize expiry queue for TTL-based file cleanup
	services.InitExpiryQueue(30 * time.Second)

	// Initialize cache cleaners
	initCacheCleaners(cfg)

	// Initialize handlers
	tileHandler := handlers.NewTileHandler(renderEngine, statsController, stylesController)
	staticMapHandler := handlers.NewStaticMapHandler(renderEngine, tileHandler, statsController, stylesController)
	multiStaticMapHandler := handlers.NewMultiStaticMapHandler(staticMapHandler, statsController)
	stylesHandler := handlers.NewStylesHandler(stylesController)
	fontsHandler := handlers.NewFontsHandler(fontsController)
	datasetsHandler := handlers.NewDatasetsHandler(datasetsController, renderEngine)
	templatesHandler := handlers.NewTemplatesHandler(templatesController, staticMapHandler, multiStaticMapHandler)
	tilesAdminHandler := handlers.NewTilesAdminHandler(datasetsController, stylesController, tileHandler)
	tileJSONHandler := handlers.NewTileJSONHandler(stylesController, datasetsController.ActiveDatasetInfos, cfg.PublicURL)

	// Initialize template renderer (uses embedded templates)
	templateRenderer, err := views.NewTemplateRenderer()
	if err != nil {
		slog.Error("Failed to load templates", "error", err)
		os.Exit(1)
	}

	// Initialize services
	openFreeMapService := services.NewOpenFreeMapService()

	// Initialize view handlers
	statsView := views.NewStatsView(statsController, templateRenderer)
	datasetsView := views.NewDatasetsView(datasetsController, openFreeMapService, datasetsHandler.GetDownloadManager(), templateRenderer)
	fontsView := views.NewFontsView(fontsController, templateRenderer)
	stylesView := views.NewStylesView(stylesController, templateRenderer, cfg.PreviewLatitude, cfg.PreviewLongitude, handlers.ContentVersion)
	templatesView := views.NewTemplatesView(templatesController, templateRenderer)
	convertView := views.NewConvertView(templateRenderer)
	mapView := views.NewMapView(stylesController, templateRenderer, cfg.PreviewLatitude, cfg.PreviewLongitude)

	// Initialize settings handler
	settingsHandler := handlers.NewSettingsHandler()

	// Initialize convert handler
	convertHandler := handlers.NewConvertHandler()

	// Create router
	r := chi.NewRouter()

	// Middleware
	//
	// The client address keys the render limiter and the login failure
	// limit, so it comes from X-Forwarded-For only when a trusted proxy
	// sent it (see custommw.ClientIP). A bad list stops the server: a
	// typo here would silently change whose headers are believed.
	trustedProxies, err := custommw.ParseNetworks(cfg.TrustedProxies, custommw.InternalNetworks)
	if err != nil {
		slog.Error("Invalid TRUSTED_PROXIES", "error", err)
		os.Exit(1)
	}
	if len(trustedProxies) == 0 {
		slog.Info("No trusted proxies: X-Forwarded-For is ignored", "var", "TRUSTED_PROXIES")
	} else {
		slog.Info("X-Forwarded-For is believed from these networks only",
			"networks", trustedProxies, "var", "TRUSTED_PROXIES")
	}
	r.Use(custommw.ClientIP(trustedProxies))
	r.Use(custommw.RequestLogger())
	r.Use(middleware.Recoverer)
	r.Use(custommw.Timeout(cfg.RequestTimeout))
	r.Use(custommw.NoSniff)

	// The render and tile routes are public and unauthenticated. The
	// renderer's global semaphore already caps concurrent renders, so an
	// overload queues rather than crashes — but it does not decide whose
	// work fills that queue, and a caller sweeping parameters misses
	// every cache and can hold it alone. The limiters charge per client,
	// and only for work that actually ran (see ChargeRender), so 304s,
	// cached tiles and shared viewports stay free. Clients inside the
	// network are exempt by default: the limit is for the public
	// internet, and the install's own consumer would otherwise be the
	// first refused.
	renderExempt, err := custommw.ParseNetworks(cfg.RenderRateExempt, custommw.InternalNetworks)
	if err != nil {
		slog.Error("Invalid RENDER_RATE_EXEMPT", "error", err)
		os.Exit(1)
	}
	// limited builds the middleware for one group of routes. Each has
	// its own limiter, so tiles and staticmaps draw on separate budgets.
	limited := func(what, rateVar string, perMinute, burst float64) func(http.Handler) http.Handler {
		l := custommw.NewRenderLimiter(custommw.RenderLimitConfig{
			PerMinute: perMinute,
			Burst:     burst,
			Exempt:    renderExempt,
		})
		if l == nil {
			slog.Warn(what+" rate limiting disabled", "var", rateVar)
		} else {
			slog.Info(what+" rate limiting enabled",
				"perMinute", perMinute, "burst", burst, "exempt", renderExempt)
		}
		label := strings.ToLower(what) + "_rate_limit"
		return custommw.RenderLimit(l, func(ip string) {
			slog.Warn(what+" rate limit exceeded", "ip", ip)
			if services.GlobalMetrics != nil {
				services.GlobalMetrics.RecordHTTPError(label, http.StatusTooManyRequests)
			}
		})
	}
	renderLimited := limited("Render", "RENDER_RATE_PER_MINUTE", cfg.RenderRatePerMinute, cfg.RenderRateBurst)
	tileLimited := limited("Tile", "TILE_RATE_PER_MINUTE", cfg.TileRatePerMinute, cfg.TileRateBurst)

	// Public routes. Tiles, TileJSON and the style list are read by
	// browser map clients on other origins, so they carry CORS.
	r.Group(func(r chi.Router) {
		r.Use(custommw.CORS(custommw.ParseOrigins(cfg.CORSAllowedOrigins)))
		noContent := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
		for _, pattern := range []string{"/styles", "/tile/{style}/{z}/{x}/{y}/{scale}/{format}", "/tile/{file}"} {
			r.Options(pattern, noContent)
		}
		r.Get("/styles", stylesHandler.Get)
		// Inside CORS, so a browser client can read the 429. Only the
		// tiles are limited: TileJSON and the style list render nothing.
		r.With(tileLimited).Get("/tile/{style}/{z}/{x}/{y}/{scale}/{format}", tileHandler.Get)
		r.Get("/tile/{file}", tileJSONHandler.Get) // {style}.json
	})

	r.Group(func(r chi.Router) {
		// In this order. The limiter first, so a client's bodies in
		// flight are bounded by its burst before any is read. Then the
		// body bound: these routes decode JSON from anyone, and without
		// it the size and the time a body may take were unlimited. The
		// debug logger last, so what it buffers and prints is already
		// bounded; it sits here, not on the whole router, because there
		// it printed the admin login form (see DebugRequestBody).
		r.Use(renderLimited)
		r.Use(custommw.MaxBody(int64(cfg.RenderMaxBodyMB)<<20, cfg.RequestTimeout))
		r.Use(custommw.DebugRequestBody())

		r.Get("/staticmap", staticMapHandler.Get)
		r.Post("/staticmap", staticMapHandler.Post)
		r.Get("/staticmap/{template}", staticMapHandler.GetTemplate)
		r.Post("/staticmap/{template}", staticMapHandler.PostTemplate)
		r.Get("/staticmap/pregenerated/{id}", staticMapHandler.GetPregenerated)

		r.Get("/multistaticmap", multiStaticMapHandler.Get)
		r.Post("/multistaticmap", multiStaticMapHandler.Post)
		r.Get("/multistaticmap/{template}", multiStaticMapHandler.GetTemplate)
		r.Post("/multistaticmap/{template}", multiStaticMapHandler.PostTemplate)
		r.Get("/multistaticmap/pregenerated/{id}", multiStaticMapHandler.GetPregenerated)
	})

	// Metrics endpoint
	// The metrics label styles, dataset names and upstream hosts, and
	// this server's only port is the public one, so the endpoint takes
	// a bearer token. Without METRICS_TOKEN it answers 404: closed, and
	// indistinguishable from an endpoint that was never mounted.
	if cfg.MetricsToken == "" {
		slog.Warn("/metrics is closed: set METRICS_TOKEN to let a scraper read it",
			"var", "METRICS_TOKEN")
	} else {
		slog.Info("/metrics requires a bearer token", "var", "METRICS_TOKEN")
		// Nothing counts or slows guesses at the token, so its length
		// is the whole defence.
		if len(cfg.MetricsToken) < minMetricsTokenLen {
			slog.Warn("METRICS_TOKEN is short and guesses at it are not limited: use a long random value, e.g. `openssl rand -hex 32`",
				"var", "METRICS_TOKEN", "length", len(cfg.MetricsToken), "recommended", minMetricsTokenLen)
		}
	}
	r.Handle("/metrics", custommw.MetricsAuth(cfg.MetricsToken, promhttp.Handler()))

	// Admin routes: login form with a session cookie, or Basic auth for
	// scripts. CrossOriginProtection rejects cross-site POST/PUT/DELETE,
	// which a browser holding the session (or cached Basic credentials)
	// would otherwise send for any page that asked it to.
	adminAuth := custommw.NewAdminAuth(custommw.AdminAuthConfig{
		Username:    cfg.AdminUsername,
		Password:    cfg.AdminPassword,
		SessionTTL:  cfg.AdminSessionTTL,
		RenderLogin: views.LoginRenderer(templateRenderer),
	})
	views.SetAdminUsername(cfg.AdminUsername)
	if why := weakAdminPassword(cfg.AdminUsername, cfg.AdminPassword); why != "" {
		slog.Warn("ADMIN_PASSWORD is weak: "+why+". The login limit slows guessing, it does not stop it: use a long random value, e.g. `openssl rand -base64 18`",
			"var", "ADMIN_PASSWORD", "recommended", minAdminPasswordLen)
	}
	crossOrigin := http.NewCrossOriginProtection()
	if cfg.PprofEnabled {
		slog.Warn("pprof endpoints enabled, behind the admin login", "path", pprofPath)
		if cfg.AdminUsername == "" || cfg.AdminPassword == "" {
			slog.Warn("PPROF_ENABLED has no effect while the dashboard is off: pprof needs the admin login",
				"var", "ADMIN_USERNAME, ADMIN_PASSWORD")
		}
	}
	r.Route("/admin", func(r chi.Router) {
		r.Use(crossOrigin.Handler)
		r.Use(custommw.AdminHeaders)

		r.Get("/login", adminAuth.LoginPage)
		r.Post("/login", adminAuth.Login)
		r.Post("/logout", adminAuth.Logout)

		r.Group(func(r chi.Router) {
			r.Use(adminAuth.Middleware)

			// Admin views
			r.Get("/", func(w http.ResponseWriter, req *http.Request) {
				http.Redirect(w, req, "/admin/stats", http.StatusFound)
			})
			r.Get("/stats", statsView.Render)

			r.Get("/datasets", datasetsView.Render)
			r.Get("/datasets/add", datasetsView.RenderAdd)

			r.Get("/fonts", fontsView.Render)
			r.Get("/fonts/add", fontsView.RenderAdd)

			r.Get("/styles", stylesView.Render)
			r.Get("/styles/external/add", stylesView.RenderAddExternal)
			r.Get("/styles/local/add", stylesView.RenderAddLocal)

			r.Get("/templates", templatesView.Render)
			r.Get("/templates/add", templatesView.RenderAdd)
			r.Get("/templates/edit/{name}", templatesView.RenderEdit)

			r.Get("/convert", convertView.Render)

			r.Get("/map", mapView.Render)
			r.Get("/tiles", mapView.RenderTileCache)

			// The metrics for a browser: /metrics wants a bearer token,
			// which a browser cannot send, so the dashboard's link to it
			// always answered 404. Here the login is the credential,
			// whether or not METRICS_TOKEN is set.
			r.Method(http.MethodGet, "/metrics", promhttp.Handler())

			if cfg.PprofEnabled {
				mountPprof(r)
			}

			// Admin API
			r.Route("/api", func(r chi.Router) {
				// Datasets
				r.Post("/datasets/download", datasetsHandler.Download)
				r.Delete("/datasets/{name}", datasetsHandler.Delete)
				r.Post("/datasets/add", datasetsHandler.Add)
				r.Get("/datasets/downloads", datasetsHandler.GetDownloadStatus)
				r.Post("/datasets/downloads/{name}/clear", datasetsHandler.ClearDownload)
				r.Post("/datasets/downloads/{name}/cancel", datasetsHandler.CancelDownload)
				r.Post("/datasets/combine", datasetsHandler.Combine)
				r.Post("/datasets/{name}/activate", datasetsHandler.SetActive)
				r.Post("/datasets/reload-tileserver", datasetsHandler.ReloadTileserver)

				// Dataset details, tile cache per style, tile seeding
				r.Get("/datasets/info", tilesAdminHandler.DatasetInfos)
				r.Get("/datasets/{name}/info", tilesAdminHandler.DatasetInfo)
				r.Get("/tiles/cache", tilesAdminHandler.CacheStatus)
				r.Post("/tiles/cache/scan", tilesAdminHandler.CacheScan)
				r.Delete("/tiles/cache/{style}", tilesAdminHandler.CachePurge)
				r.Get("/tiles/seed", tilesAdminHandler.SeedStatus)
				r.Post("/tiles/seed", tilesAdminHandler.SeedStart)
				r.Post("/tiles/seed/estimate", tilesAdminHandler.SeedEstimate)
				r.Post("/tiles/seed/cancel", tilesAdminHandler.SeedCancel)

				// Fonts
				r.Post("/fonts/add", fontsHandler.Add)
				r.Delete("/fonts/delete/{name}", fontsHandler.Delete)
				r.Get("/fonts/file/{name}", fontsHandler.GetFile)

				// Styles
				r.Post("/styles/external/add", stylesHandler.AddExternal)
				r.Delete("/styles/external/{id}", stylesHandler.DeleteExternal)
				r.Post("/styles/local/add", stylesHandler.AddLocal)
				r.Delete("/styles/local/{id}", stylesHandler.DeleteLocal)

				// Templates
				r.Post("/templates/preview", templatesHandler.Preview)
				r.Post("/templates/save", templatesHandler.Save)
				r.Post("/templates/testdata", templatesHandler.SaveTestData)
				r.Delete("/templates/delete/{name}", templatesHandler.Delete)
				r.Get("/templates/versions/{name}", templatesHandler.GetVersions)
				r.Get("/templates/version/{name}/{timestamp}", templatesHandler.GetVersionContent)
				r.Delete("/templates/version/{name}/{timestamp}", templatesHandler.DeleteVersion)

				// Convert
				r.Post("/convert/leaf-to-jet", convertHandler.LeafToJet)

				// Settings
				r.Get("/settings/debug", settingsHandler.GetDebugStatus)
				r.Post("/settings/debug/toggle", settingsHandler.ToggleDebug)

				// Cache management
				r.Get("/cache/delay/{folder}", settingsHandler.GetCacheDelay)
				r.Post("/cache/drop/{folder}", settingsHandler.DropCache)
			})
		})
	})

	staticFS, _ := fs.Sub(static.FS, ".")
	staticHandler := http.StripPrefix("/static/", http.FileServer(http.FS(staticFS)))
	r.Get("/static/*", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		staticHandler.ServeHTTP(w, req)
	})

	r.Get("/favicon.ico", serveFavicon)

	// Root redirect
	r.Get("/", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/admin/stats", http.StatusFound)
	})

	// Handle SIGHUP for graceful reload (templates, renderer pools, tile cache).
	// Triggered via: docker kill -s HUP <container> or kill -HUP <pid>
	hupCh := make(chan os.Signal, 1)
	signal.Notify(hupCh, syscall.SIGHUP)
	hupCtx, cancelHup := context.WithCancel(context.Background())
	hupDone := make(chan struct{})
	go func() {
		defer close(hupDone)
		for {
			select {
			case <-hupCtx.Done():
				return
			case _, ok := <-hupCh:
				if !ok {
					return
				}
				slog.Info("SIGHUP received, reloading...")

				// Reload templates from disk
				if err := services.GlobalJetRenderer.LoadTemplatesFromDisk(); err != nil {
					slog.Error("Failed to reload templates", "error", err)
				} else {
					slog.Info("Templates reloaded")
				}

				// Reload renderer pools (picks up new styles, refreshes mbtiles)
				reloadCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				if err := renderEngine.ReloadStyles(reloadCtx); err != nil {
					slog.Error("Failed to reload renderer", "error", err)
				} else {
					slog.Info("Renderer pools reloaded")
				}
				cancel()

				// Invalidate every cached client response — same URL may
				// produce different bytes after a style/dataset reload.
				// Clients holding a previous ETag get a fresh download on
				// their next request.
				handlers.BumpContentVersion()
			}
		}
	}()

	// Start server with graceful shutdown on SIGINT / SIGTERM.
	addr := cfg.Hostname + ":" + cfg.Port
	server := &http.Server{
		Addr:              addr,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	serverErr := make(chan error, 1)
	go func() {
		slog.Info("Starting server", "address", addr)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-serverErr:
		slog.Error("Server failed", "error", err)
		os.Exit(1)
	case sig := <-stop:
		slog.Info("Shutdown signal received", "signal", sig)
	}

	// Stop the SIGHUP reload listener and wait for the goroutine to finish
	// before closing the renderer — prevents a race between the goroutine's
	// renderEngine.ReloadStyles call and renderEngine.Close.
	signal.Stop(hupCh)
	cancelHup()
	<-hupDone

	// Drain in-flight HTTP requests with a bounded grace period before
	// closing the renderer, so the requests finish their renders rather
	// than fail against a closed one.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		slog.Warn("Server shutdown error", "error", err)
	}
	if err := renderEngine.Close(); err != nil {
		slog.Error("Renderer shutdown", "error", err)
	}

	if pyroscopeProfiler != nil {
		if err := pyroscopeProfiler.Stop(); err != nil {
			slog.Warn("Pyroscope stop error", "error", err)
		}
	}
	slog.Info("Server stopped")
}

// minAdminPasswordLen is the ADMIN_PASSWORD length below which startup
// warns. The login limiter allows five guesses per client and a hundred
// from all clients together per quarter of an hour: some ten thousand a
// day, which a short or common password does not outlast for long.
const minAdminPasswordLen = 12

// weakAdminPassword says why the admin password is easy to guess, or
// returns "" when it is not, or when the dashboard is off.
func weakAdminPassword(username, password string) string {
	switch {
	case username == "" || password == "":
		return ""
	case strings.EqualFold(password, username):
		return "it is the same as the username"
	case len(password) < minAdminPasswordLen:
		return fmt.Sprintf("it has %d characters", len(password))
	}
	return ""
}

// minMetricsTokenLen is the METRICS_TOKEN length below which startup
// warns. 24 characters of a random hex or base64 value is 96 bits or
// more, beyond guessing at any request rate this server can answer.
const minMetricsTokenLen = 24

func initCacheCleaners(cfg *config.Config) {
	// Tile cache
	if cfg.TileCacheMaxAge != nil && cfg.TileCacheDelay != nil {
		cleaner := services.NewCacheCleaner("Cache/Tile", cfg.TileCacheMaxAge, cfg.TileCacheDelay, cfg.TileCacheDropAfter)
		cleaner.Start()
	}

	// Static map cache
	if cfg.StaticCacheMaxAge != nil && cfg.StaticCacheDelay != nil {
		cleaner := services.NewCacheCleaner("Cache/Static", cfg.StaticCacheMaxAge, cfg.StaticCacheDelay, cfg.StaticCacheDropAfter)
		cleaner.Start()
	}

	// Multi static map cache
	if cfg.MultiStaticMaxAge != nil && cfg.MultiStaticDelay != nil {
		cleaner := services.NewCacheCleaner("Cache/StaticMulti", cfg.MultiStaticMaxAge, cfg.MultiStaticDelay, cfg.MultiStaticDropAfter)
		cleaner.Start()
	}

	// Marker cache
	if cfg.MarkerCacheMaxAge != nil && cfg.MarkerCacheDelay != nil {
		cleaner := services.NewCacheCleaner("Cache/Marker", cfg.MarkerCacheMaxAge, cfg.MarkerCacheDelay, cfg.MarkerCacheDropAfter)
		cleaner.Start()
	}

	// Regeneratable cache
	if cfg.RegenCacheMaxAge != nil && cfg.RegenCacheDelay != nil {
		cleaner := services.NewCacheCleaner("Cache/Regeneratable", cfg.RegenCacheMaxAge, cfg.RegenCacheDelay, cfg.RegenCacheDropAfter)
		cleaner.Start()
	}
}

// absPath converts a relative path to absolute based on the process's
// working directory. These paths are baked into the prepared style.json
// that maplibre-native loads, so they must be absolute.
func absPath(rel string) string {
	abs, err := filepath.Abs(rel)
	if err != nil {
		return rel // best-effort fallback
	}
	return abs
}

// serveFavicon answers the /favicon.ico a browser asks for on its own. The
// admin pages name their icon; a tile or a static map opened in a tab does
// not, and gets this one.
func serveFavicon(w http.ResponseWriter, req *http.Request) {
	// Go knows no type for .ico and would sniff one from the bytes.
	w.Header().Set("Content-Type", "image/x-icon")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFileFS(w, req, static.FS, "img/favicon.ico")
}

// pprofPath is where the profiling endpoints live when PPROF_ENABLED is
// set.
const pprofPath = "/admin/debug/pprof"

// mountPprof mounts net/http/pprof on the admin router, at pprofPath.
//
// Under /admin, behind the login: at /debug/pprof it answered anyone,
// and besides describing the process it let a caller hold a CPU profile
// or a trace open for as long as it named in ?seconds=. The session
// cookie is scoped to /admin, which is one more reason the routes are
// here and not merely wrapped in the login where they were. Scripts send
// Basic credentials: `go tool pprof http://user:pass@host/admin/debug/pprof/heap`.
//
// Sub-profiles (heap, goroutine, allocs, block, mutex, threadcreate) are
// routed through pprof.Index. It finds the profile's name by cutting the
// literal "/debug/pprof/" off the path, so it is handed the path without
// the /admin prefix; left as it is, every profile URL showed the index.
//
// The routes detach the caller's request deadline: pprof.Profile and
// pprof.Trace honour ?seconds=N up to arbitrary durations, but the
// global custommw.Timeout cancels r.Context() at REQUEST_TIMEOUT
// (default 10s) and would cut a 60-second profile short without any
// error surfaced to the client.
func mountPprof(r chi.Router) {
	index := http.StripPrefix("/admin", http.HandlerFunc(pprof.Index)).ServeHTTP
	r.Route("/debug/pprof", func(r chi.Router) {
		r.Use(detachRequestTimeout)
		r.Get("/", index)
		r.Get("/cmdline", pprof.Cmdline)
		r.Get("/profile", pprof.Profile)
		r.Get("/symbol", pprof.Symbol)
		r.Post("/symbol", pprof.Symbol)
		r.Get("/trace", pprof.Trace)
		r.Get("/{name}", index)
	})
}

// detachRequestTimeout strips the upstream deadline and cancellation
// set by custommw.Timeout so handlers that legitimately sample for
// arbitrary durations (pprof.Profile, pprof.Trace) can honour their
// own `?seconds=N` parameter instead of being cut short at
// REQUEST_TIMEOUT. context.WithoutCancel preserves values (trace
// IDs, auth), only detaching the cancel/deadline chain.
func detachRequestTimeout(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithoutCancel(r.Context())))
	})
}
