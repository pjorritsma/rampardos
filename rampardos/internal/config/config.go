package config

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds application configuration
type Config struct {
	Port           string
	Hostname       string
	RequestTimeout time.Duration

	// Renderer settings
	RendererPoolSize       int           // global cap on concurrent renders (semaphore size)
	RendererStylePoolSize  int           // ceiling on workers per (style, scale) pool (default: RendererPoolSize)
	RendererStylePoolMin   int           // workers a pool keeps when idle (default: 1)
	RendererStylePoolIdle  time.Duration // quiet interval before retiring one worker (default: 10m)
	RendererRenderTimeout  time.Duration // per-render deadline
	RendererStartupTimeout time.Duration // max handshake wait

	// HTTP client settings
	HTTPMaxConns int

	// Cache settings
	TileCacheMaxAge      *uint32
	TileCacheDelay       *uint32
	TileCacheDropAfter   *uint32
	StaticCacheMaxAge    *uint32
	StaticCacheDelay     *uint32
	StaticCacheDropAfter *uint32
	MultiStaticMaxAge    *uint32
	MultiStaticDelay     *uint32
	MultiStaticDropAfter *uint32
	MarkerCacheMaxAge    *uint32
	MarkerCacheDelay     *uint32
	MarkerCacheDropAfter *uint32
	RegenCacheMaxAge     *uint32
	RegenCacheDelay      *uint32
	RegenCacheDropAfter  *uint32

	// Image processing settings
	DefaultImageFormat      string // "png", "jpeg", or "webp" (default: png)
	OverrideClientFormat    bool   // If true, ignore client format and use DefaultImageFormat
	PNGCompressionLevel     string // "fast", "default", "best", or "none" (default: fast — flate level 9 is ~4-6x slower for ~25% size saving on map tiles)
	PNGFilter               string // "up", "paeth", or "adaptive" (default: up — see services.InitImageSettings)
	ImageQuality            int    // JPEG/WebP quality 1-100 (default: 90)
	MarkerImageCacheSize    int    // Max resized marker images to cache (default: 2000). Entry size varies by marker dimensions; a typical 40×40 NRGBA ≈ 6.4 KB; 2000 ≈ 12 MB.
	TileImageCacheSize      int    // Secondary cap on decoded tile images cached in memory (default: 500, 0 disables).
	TileImageCacheMB        int    // Byte budget for decoded tile images, in MB of pixels (default: 128, 0 disables). A 256 px tile is 256 KB, a 512 px or @2x tile 1 MB, so this is the real bound.
	CompositeImageCacheMB   int    // Byte budget for base/staticmap/multistaticmap images cached in memory, in MB of decoded pixels (default: 128, 0 disables). Entries vary ~0.5 MB (scale=1 staticmap) to tens of MB (scale=2 multistaticmap), so this is the real bound.
	CompositeImageCacheSize int    // Secondary cap on composite cache entry count (default: 1000, 0 disables).

	// Experimental features
	ExperimentalGSat bool // Enable Google Satellite external style

	// Render rate limit. Caps how much render work one client IP may
	// cause on /staticmap and /multistaticmap, which are public and
	// unauthenticated. 0 disables it.
	RenderRatePerMinute float64
	RenderRateBurst     float64
	// Tile rate limit: the same limiter on /tile, with its own, larger
	// budget. A map client asks for a screenful of tiles at once, and
	// one tile is a fraction of a staticmap. 0 disables it.
	TileRatePerMinute float64
	TileRateBurst     float64
	// RenderRateExempt lists client networks (CIDRs or addresses,
	// comma-separated) the render limit never applies to. Empty means
	// loopback and the private ranges, where the install's own consumer
	// (poracle) normally sits; "off" exempts nobody.
	RenderRateExempt string
	// RenderMaxBodyMB caps the request body of /staticmap and
	// /multistaticmap, in MiB. They are public and hold the whole JSON
	// body in memory. 0 leaves it unbounded.
	RenderMaxBodyMB int

	// TrustedProxies lists the networks (CIDRs or addresses,
	// comma-separated) whose X-Forwarded-For is believed when working
	// out a client's address. Empty means loopback and the private
	// ranges; "off" trusts nobody, for a server exposed directly.
	TrustedProxies string

	// Public API
	CORSAllowedOrigins string // "*", comma-separated origins, or "off" (default: *): CORS on /tile, TileJSON and /styles
	PublicURL          string // Base URL TileJSON puts in tile URLs, e.g. https://maps.example.com (default: derived from the request)

	// Admin styles preview tile centre. Drives the /admin/styles
	// preview thumbnails; choose a latitude/longitude representative
	// of the operator's deployment region.
	PreviewLatitude  float64
	PreviewLongitude float64

	// Admin dashboard login. Both credentials empty disables the
	// dashboard. Sessions live in memory, so a restart logs everyone out.
	AdminUsername   string
	AdminPassword   string
	AdminSessionTTL time.Duration

	// AssetAllowedHosts is a comma-separated list of hostnames that may
	// resolve to otherwise-blocked (private, loopback, link-local)
	// addresses when fetching markers and external tiles. Empty means
	// no exemptions: only public addresses are fetched.
	AssetAllowedHosts string

	// MetricsToken guards /metrics. Empty closes the endpoint: the
	// metrics name styles, dataset names and upstream hosts, which a
	// public scrape should not hand out.
	MetricsToken string

	// Diagnostics
	PprofEnabled bool // Mount net/http/pprof under /admin/debug/pprof, behind the admin login. Off by default — endpoints expose profiling data and pprof.Profile holds a goroutine for 30s per call.

	// Pyroscope settings
	PyroscopeServerAddress        string
	PyroscopeApplicationName      string
	PyroscopeMutexProfileFraction int
	PyroscopeBlockProfileRate     int
	PyroscopeLogger               bool
	PyroscopeApiKey               string
	PyroscopeBasicAuthUser        string
	PyroscopeBasicAuthPassword    string
}

// Load loads configuration from environment variables
func Load() *Config {
	cfg := &Config{
		Port:           getEnv("PORT", "9000"),
		Hostname:       getEnv("HOSTNAME", "0.0.0.0"),
		RequestTimeout: getEnvDuration("REQUEST_TIMEOUT", 10*time.Second),

		RendererPoolSize:       getEnvInt("RENDERER_POOL_SIZE", 0),
		RendererStylePoolSize:  getEnvInt("STYLE_POOL_SIZE", 0),
		RendererStylePoolMin:   getEnvInt("STYLE_POOL_MIN", 1),
		RendererStylePoolIdle:  getEnvSeconds("STYLE_POOL_IDLE_SECONDS", 600),
		RendererRenderTimeout:  getEnvSeconds("RENDERER_TIMEOUT_SECONDS", 15),
		RendererStartupTimeout: getEnvSeconds("RENDERER_STARTUP_TIMEOUT_SECONDS", 10),

		HTTPMaxConns: getEnvInt("HTTP_MAX_CONNS", 100),

		TileCacheMaxAge:      getEnvUint32("TILE_CACHE_MAX_AGE_MINUTES", 10080),
		TileCacheDelay:       getEnvUint32("TILE_CACHE_DELAY_SECONDS", 3600),
		TileCacheDropAfter:   getEnvUint32("TILE_CACHE_DROP_AFTER_MINUTES", 129600),
		StaticCacheMaxAge:    getEnvUint32("STATIC_CACHE_MAX_AGE_MINUTES", 10080),
		StaticCacheDelay:     getEnvUint32("STATIC_CACHE_DELAY_SECONDS", 3600),
		StaticCacheDropAfter: getEnvUint32("STATIC_CACHE_DROP_AFTER_MINUTES", 129600),
		MultiStaticMaxAge:    getEnvUint32("STATIC_MULTI_CACHE_MAX_AGE_MINUTES", 60),
		MultiStaticDelay:     getEnvUint32("STATIC_MULTI_CACHE_DELAY_SECONDS", 900),
		MultiStaticDropAfter: getEnvUint32("STATIC_MULTI_CACHE_DROP_AFTER_MINUTES", 129600),
		MarkerCacheMaxAge:    getEnvUint32("MARKER_CACHE_MAX_AGE_MINUTES", 1440),
		MarkerCacheDelay:     getEnvUint32("MARKER_CACHE_DELAY_SECONDS", 3600),
		MarkerCacheDropAfter: getEnvUint32("MARKER_CACHE_DROP_AFTER_MINUTES", 129600),
		RegenCacheMaxAge:     getEnvUint32("REGENERATABLE_CACHE_MAX_AGE_MINUTES", 10080),
		RegenCacheDelay:      getEnvUint32("REGENERATABLE_CACHE_DELAY_SECONDS", 3600),
		RegenCacheDropAfter:  getEnvUint32("REGENERATABLE_CACHE_DROP_AFTER_MINUTES", 129600),

		DefaultImageFormat:      getEnv("DEFAULT_IMAGE_FORMAT", "png"),
		OverrideClientFormat:    getEnvBool("OVERRIDE_CLIENT_FORMAT", false),
		PNGCompressionLevel:     getEnv("PNG_COMPRESSION_LEVEL", "fast"),
		PNGFilter:               getEnv("PNG_FILTER", "up"),
		ImageQuality:            getEnvInt("IMAGE_QUALITY", 90),
		MarkerImageCacheSize:    getEnvInt("MARKER_IMAGE_CACHE_SIZE", 2000),
		TileImageCacheSize:      getEnvInt("TILE_IMAGE_CACHE_SIZE", 500),
		TileImageCacheMB:        getEnvInt("TILE_IMAGE_CACHE_MB", 128),
		CompositeImageCacheMB:   getEnvInt("COMPOSITE_IMAGE_CACHE_MB", 128),
		CompositeImageCacheSize: getEnvInt("COMPOSITE_IMAGE_CACHE_SIZE", 1000),

		ExperimentalGSat: getEnvBool("EXPERIMENTAL_G_SAT", true),

		RenderRatePerMinute: getEnvFloat("RENDER_RATE_PER_MINUTE", 60),
		RenderRateBurst:     getEnvFloat("RENDER_RATE_BURST", 20),
		TileRatePerMinute:   getEnvFloat("TILE_RATE_PER_MINUTE", 600),
		TileRateBurst:       getEnvFloat("TILE_RATE_BURST", 200),
		RenderRateExempt:    strings.TrimSpace(os.Getenv("RENDER_RATE_EXEMPT")),
		RenderMaxBodyMB:     getEnvInt("RENDER_MAX_BODY_MB", 8),

		TrustedProxies: strings.TrimSpace(os.Getenv("TRUSTED_PROXIES")),

		CORSAllowedOrigins: getEnv("CORS_ALLOWED_ORIGINS", "*"),
		PublicURL:          strings.TrimSuffix(strings.TrimSpace(os.Getenv("PUBLIC_URL")), "/"),

		PreviewLatitude:  getEnvFloat("PREVIEW_LATITUDE", 52.5200),
		PreviewLongitude: getEnvFloat("PREVIEW_LONGITUDE", 13.4050),

		AdminUsername:   strings.TrimSpace(os.Getenv("ADMIN_USERNAME")),
		AdminPassword:   strings.TrimSpace(os.Getenv("ADMIN_PASSWORD")),
		AdminSessionTTL: getEnvDuration("ADMIN_SESSION_TTL", 12*time.Hour),

		AssetAllowedHosts: strings.TrimSpace(os.Getenv("ASSET_ALLOWED_HOSTS")),

		MetricsToken: strings.TrimSpace(os.Getenv("METRICS_TOKEN")),

		PprofEnabled: getEnvBool("PPROF_ENABLED", false),

		PyroscopeServerAddress:        getEnv("PYROSCOPE_SERVER_ADDRESS", ""),
		PyroscopeApplicationName:      getEnv("PYROSCOPE_APPLICATION_NAME", "tileserver-cache"),
		PyroscopeMutexProfileFraction: getEnvInt("PYROSCOPE_MUTEX_PROFILE_FRACTION", 5),
		PyroscopeBlockProfileRate:     getEnvInt("PYROSCOPE_BLOCK_PROFILE_RATE", 5),
		PyroscopeLogger:               getEnvBool("PYROSCOPE_LOGGER", false),
		PyroscopeApiKey:               getEnv("PYROSCOPE_API_KEY", ""),
		PyroscopeBasicAuthUser:        getEnv("PYROSCOPE_BASIC_AUTH_USER", ""),
		PyroscopeBasicAuthPassword:    getEnv("PYROSCOPE_BASIC_AUTH_PASSWORD", ""),
	}

	return cfg
}

func getEnv(key, defaultValue string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return defaultValue
}

func getEnvDuration(key string, defaultValue time.Duration) time.Duration {
	val := os.Getenv(key)
	if val == "" {
		return defaultValue
	}

	// Try parsing as duration string (e.g., "30s", "1m")
	if d, err := time.ParseDuration(val); err == nil {
		return d
	}

	// Try parsing as seconds integer
	if secs, err := strconv.Atoi(val); err == nil {
		return time.Duration(secs) * time.Second
	}

	return defaultValue
}

func getEnvBool(key string, defaultValue bool) bool {
	val := os.Getenv(key)
	if val == "" {
		return defaultValue
	}
	switch strings.ToLower(val) {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	default:
		slog.Warn("invalid value for env var", "var", key, "value", val)
		return defaultValue
	}
}

func getEnvUint32(key string, defaultValue ...uint32) *uint32 {
	val := os.Getenv(key)
	if val == "" {
		if len(defaultValue) > 0 {
			return &defaultValue[0]
		}
		return nil
	}
	i, err := strconv.ParseUint(val, 10, 32)
	if err != nil {
		slog.Warn("invalid value for env var", "var", key, "value", val, "error", err)
		return nil
	}
	u := uint32(i)
	return &u
}

func getEnvInt(key string, defaultValue int) int {
	val := os.Getenv(key)
	if val == "" {
		return defaultValue
	}
	i, err := strconv.Atoi(val)
	if err != nil {
		return defaultValue
	}
	return i
}

func getEnvFloat(key string, defaultValue float64) float64 {
	val := os.Getenv(key)
	if val == "" {
		return defaultValue
	}
	f, err := strconv.ParseFloat(val, 64)
	if err != nil {
		return defaultValue
	}
	return f
}

func getEnvSeconds(key string, defaultValue int) time.Duration {
	val := os.Getenv(key)
	if val == "" {
		return time.Duration(defaultValue) * time.Second
	}
	secs, err := strconv.Atoi(val)
	if err != nil {
		return time.Duration(defaultValue) * time.Second
	}
	return time.Duration(secs) * time.Second
}
