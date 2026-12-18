package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lenisko/rampardos/internal/services"
	"github.com/prometheus/client_golang/prometheus"
)

func metricsBody() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("rampardos_requests_total 1"))
	})
}

func scrape(t *testing.T, h http.Handler, authz string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// The scraper's own credential gets through; everything else does not.
func TestMetricsAuthAcceptsTheToken(t *testing.T) {
	h := MetricsAuth("s3cret", metricsBody())

	if rec := scrape(t, h, "Bearer s3cret"); rec.Code != http.StatusOK {
		t.Fatalf("correct token: status %d, want 200", rec.Code)
	}
	// Prometheus writes the scheme as given; accept it case-insensitively.
	if rec := scrape(t, h, "bearer s3cret"); rec.Code != http.StatusOK {
		t.Errorf("lowercase scheme: status %d, want 200", rec.Code)
	}
}

func TestMetricsAuthRefusesWithoutTheToken(t *testing.T) {
	h := MetricsAuth("s3cret", metricsBody())

	for name, authz := range map[string]string{
		"absent":       "",
		"wrong":        "Bearer nope",
		"empty bearer": "Bearer ",
		"basic":        "Basic czNjcmV0",
		"bare token":   "s3cret",
		"prefix only":  "Bearer s3cre",
	} {
		rec := scrape(t, h, authz)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", name, rec.Code)
		}
		if body := rec.Body.String(); len(body) > 0 && containsMetric(body) {
			t.Errorf("%s: refused response leaked metrics", name)
		}
	}
}

// A refusal must not invite a browser credentials dialog, for the same
// reason the admin login never sends this header.
func TestMetricsAuthSendsNoWWWAuthenticate(t *testing.T) {
	h := MetricsAuth("s3cret", metricsBody())
	rec := scrape(t, h, "")
	if v := rec.Header().Get("WWW-Authenticate"); v != "" {
		t.Fatalf("WWW-Authenticate sent: %q", v)
	}
}

// No token configured closes the endpoint rather than opening it, and
// it looks the same as one that was never mounted.
func TestMetricsAuthClosedWithoutConfiguredToken(t *testing.T) {
	h := MetricsAuth("", metricsBody())

	for _, authz := range []string{"", "Bearer anything", "Bearer "} {
		rec := scrape(t, h, authz)
		if rec.Code != http.StatusNotFound {
			t.Errorf("authz %q: status %d, want 404", authz, rec.Code)
		}
		if containsMetric(rec.Body.String()) {
			t.Errorf("authz %q: leaked metrics while closed", authz)
		}
	}
}

func containsMetric(body string) bool {
	for i := 0; i+9 <= len(body); i++ {
		if body[i:i+9] == "rampardos" {
			return true
		}
	}
	return false
}

// errorCount reads rampardos_errors_total{type,reason} from the default
// registry, where the metrics manager registers it.
func errorCount(t *testing.T, typ, reason string) float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, f := range families {
		if f.GetName() != "rampardos_errors_total" {
			continue
		}
		for _, m := range f.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["type"] == typ && labels["reason"] == reason {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// A refused scrape is counted as its own kind of error. Under the admin
// login's label it read as failed dashboard logins, which is the signal
// an operator watches for a password-guessing run.
func TestMetricsAuthRefusalHasItsOwnErrorLabel(t *testing.T) {
	if services.GlobalMetrics == nil {
		services.InitMetrics()
	}
	h := MetricsAuth("s3cret", metricsBody())

	metricsBefore := errorCount(t, "metrics_auth", "http_404")
	adminBefore := errorCount(t, "admin_auth", "http_404")
	scrape(t, h, "Bearer wrong")
	scrape(t, h, "")

	if got := errorCount(t, "metrics_auth", "http_404") - metricsBefore; got != 2 {
		t.Errorf("metrics_auth errors rose by %v, want 2", got)
	}
	if got := errorCount(t, "admin_auth", "http_404") - adminBefore; got != 0 {
		t.Errorf("admin_auth errors rose by %v for a refused scrape, want 0", got)
	}
}
