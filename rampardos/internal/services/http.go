package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/lenisko/rampardos/internal/config"
)

// HTTPService handles all HTTP client operations
type HTTPService struct {
	// downloadClient fetches URLs a requester may have chosen (markers).
	// No overall timeout: each download bounds itself, body included.
	downloadClient *http.Client
	// configuredClient fetches URLs an admin configured (external
	// style tiles). Same policy, except that the configured URL's own
	// host may be internal. It has its own transport on purpose: a
	// connection it opened to an internal tile server must never be
	// reused for a requester-chosen URL. See ConfiguredDialContext.
	configuredClient *http.Client
	// assetPolicy decides which addresses an asset fetch may reach. It
	// is kept here so DownloadFile can reject a URL before dialling and
	// report it as the caller's error, while the transport's dialer
	// enforces it again per connection (redirects, DNS rebinding).
	assetPolicy *AssetHostPolicy
}

var globalHTTPService *HTTPService

// InitHTTPService initializes the global HTTP service with config.
//
// The download client's dialer refuses non-public addresses: marker
// URLs come straight from a public, unauthenticated request, so
// without it a caller could make this server fetch whatever only it
// can reach. See AssetHostPolicy.
func InitHTTPService(cfg *config.Config) {
	policy := NewAssetHostPolicy(cfg.AssetAllowedHosts)
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}

	globalHTTPService = &HTTPService{
		assetPolicy: policy,
		downloadClient: &http.Client{
			Timeout: 0,
			Transport: &http.Transport{
				DialContext:           policy.DialContext(dialer),
				ResponseHeaderTimeout: 30 * time.Second,
				MaxIdleConns:          cfg.HTTPMaxConns,
				MaxIdleConnsPerHost:   cfg.HTTPMaxConns,
				MaxConnsPerHost:       cfg.HTTPMaxConns,
				IdleConnTimeout:       90 * time.Second,
			},
		},
		configuredClient: &http.Client{
			Timeout: 0,
			Transport: &http.Transport{
				DialContext:           policy.ConfiguredDialContext(dialer),
				ResponseHeaderTimeout: 30 * time.Second,
				MaxIdleConns:          cfg.HTTPMaxConns,
				MaxIdleConnsPerHost:   cfg.HTTPMaxConns,
				MaxConnsPerHost:       cfg.HTTPMaxConns,
				IdleConnTimeout:       90 * time.Second,
			},
		},
	}
}

// AssetAllowedHosts lists the hosts ASSET_ALLOWED_HOSTS exempts from
// the public-address rule, for logging at startup.
func AssetAllowedHosts() []string {
	if globalHTTPService == nil {
		return nil
	}
	return globalHTTPService.assetPolicy.AllowedHosts()
}

// AssetDownloadTimeout bounds one tile or marker download, body included.
// Those run under context.WithoutCancel (a shared singleflight
// generation), and the download client bounds only response headers, so
// without it an upstream that stalls mid-body would hold the tile's
// singleflight key, and every request and seed waiting on it, forever.
const AssetDownloadTimeout = 30 * time.Second

// AssetMaxBytes bounds the size of one tile or marker download. A
// marker URL is the requester's choice, and without a bound it could
// name anything: the timeout alone let through whatever arrives in 30
// seconds, written to the cache disk. A map tile or a marker icon is
// far smaller; 16 MiB leaves room for a large tile at scale 4.
const AssetMaxBytes = 16 << 20

// assetMaxBytes is AssetMaxBytes, as a variable so a test can lower it.
var assetMaxBytes int64 = AssetMaxBytes

// ErrAssetTooLarge is returned for a download over AssetMaxBytes.
var ErrAssetTooLarge = errors.New("asset is larger than the download limit")

// DownloadFile downloads a file from a URL and saves it to the specified path.
// A timeout > 0 bounds the whole download, body included; 0 leaves only
// ctx and the client's response-header timeout. Either way the file may
// be at most AssetMaxBytes: this is for tiles and markers, and datasets
// have their own download manager.
//
// It is for URLs a requester may have chosen (markers): every address
// it connects to must be public, or on ASSET_ALLOWED_HOSTS.
func DownloadFile(ctx context.Context, fromURL, toPath, expectedType string, timeout time.Duration) error {
	return downloadFile(ctx, fromURL, toPath, expectedType, timeout, false)
}

// DownloadConfiguredFile is DownloadFile for a URL an admin configured:
// an external style's tile URL. Its own host may be internal, which
// DownloadFile would refuse; anything it redirects to elsewhere is
// still held to the public-address rule.
//
// Never pass it a URL, or a host, that came from a request.
func DownloadConfiguredFile(ctx context.Context, fromURL, toPath, expectedType string, timeout time.Duration) error {
	return downloadFile(ctx, fromURL, toPath, expectedType, timeout, true)
}

func downloadFile(ctx context.Context, fromURL, toPath, expectedType string, timeout time.Duration, configured bool) error {
	if globalHTTPService == nil {
		return fmt.Errorf("HTTP service not initialized")
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	// Cheap first pass: scheme and host. The dialer re-checks every
	// address this actually connects to, which is what holds against
	// redirects and DNS rebinding.
	if globalHTTPService.assetPolicy != nil {
		if err := globalHTTPService.assetPolicy.CheckURL(fromURL); err != nil {
			return err
		}
	}

	parsedURL, err := url.Parse(fromURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	host := parsedURL.Host

	client := globalHTTPService.downloadClient
	if configured {
		client = globalHTTPService.configuredClient
		ctx = withConfiguredHost(ctx, parsedURL.Hostname())
	}

	startTime := time.Now()
	GlobalMetrics.RecordHTTPClientRequest(host)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fromURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("User-Agent", "TileserverCache")

	// A shared client (connection pooling, no overall timeout for large files)
	resp, err := client.Do(req)
	if err != nil {
		GlobalMetrics.RecordHTTPClientError(host)
		// A refused address is the caller's doing, not a transport
		// failure: report it as itself, without naming the address.
		if errors.Is(err, ErrBlockedAddress) {
			GlobalMetrics.RecordError("http_client", "blocked_address")
			return ErrBlockedAddress
		}
		return fmt.Errorf("failed to download file: %w", err)
	}
	defer resp.Body.Close()

	duration := time.Since(startTime).Seconds()
	GlobalMetrics.RecordHTTPClientDuration(host, duration)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		GlobalMetrics.RecordHTTPClientError(host)
		GlobalMetrics.RecordError("http_client", fmt.Sprintf("status_%d", resp.StatusCode))
		return fmt.Errorf("failed to load file. Got %d", resp.StatusCode)
	}

	if expectedType != "" {
		contentType := resp.Header.Get("Content-Type")
		if contentType != "" && !hasPrefix(contentType, expectedType) {
			return fmt.Errorf("failed to load file. Got invalid type: %s", contentType)
		}
	}

	// A length the server announces up front is refused before a byte
	// is written; one it does not announce is caught by the read below.
	if resp.ContentLength > assetMaxBytes {
		GlobalMetrics.RecordError("http_client", "too_large")
		return ErrAssetTooLarge
	}

	// Write to a temp file then rename atomically, so concurrent
	// readers never see a partially-downloaded file.
	dir := filepath.Dir(toPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	file, err := os.CreateTemp(filepath.Dir(toPath), filepath.Base(toPath)+".tmp.*")
	if err != nil {
		return fmt.Errorf("failed to create file: %w", err)
	}

	// One byte past the limit is read, to tell a file that is exactly
	// the limit from one that goes on.
	tmpName := file.Name()
	written, err := io.Copy(file, io.LimitReader(resp.Body, assetMaxBytes+1))
	file.Close()
	if err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("failed to write file: %w", err)
	}
	if written > assetMaxBytes {
		os.Remove(tmpName)
		GlobalMetrics.RecordError("http_client", "too_large")
		return ErrAssetTooLarge
	}

	if written == 0 {
		os.Remove(tmpName)
		return fmt.Errorf("failed to load file. Got empty data")
	}

	if err := os.Rename(tmpName, toPath); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}
