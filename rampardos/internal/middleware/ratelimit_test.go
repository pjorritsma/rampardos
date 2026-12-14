package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// handler that reports render work, as the staticmap handlers do.
func billingHandler(billable bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if billable {
			ChargeRender(r)
		}
		w.WriteHeader(http.StatusOK)
	})
}

func request(t *testing.T, h http.Handler, ip string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/staticmap", nil)
	req.RemoteAddr = ip + ":12345"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Work that actually rendered spends budget; once it is gone the next
// caller is refused with a Retry-After it can act on.
func TestRenderLimitRefusesAfterBurst(t *testing.T) {
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: 3})
	h := RenderLimit(l, nil)(billingHandler(true))

	for i := range 3 {
		if rec := request(t, h, "10.0.0.1"); rec.Code != http.StatusOK {
			t.Fatalf("request %d: status %d, want 200", i+1, rec.Code)
		}
	}
	rec := request(t, h, "10.0.0.1")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", rec.Code)
	}
	if ra := rec.Header().Get("Retry-After"); ra == "" {
		t.Error("no Retry-After header on a 429")
	}
}

// The whole point of charging after the fact: a cache hit or a 304
// costs nothing, so a shared viewport never exhausts anyone's budget.
func TestRenderLimitDoesNotChargeCachedWork(t *testing.T) {
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: 2})
	h := RenderLimit(l, nil)(billingHandler(false))

	for i := range 50 {
		if rec := request(t, h, "10.0.0.2"); rec.Code != http.StatusOK {
			t.Fatalf("cached request %d: status %d, want 200", i+1, rec.Code)
		}
	}
}

// One client's spending must not refuse another's.
func TestRenderLimitIsPerIP(t *testing.T) {
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: 1})
	h := RenderLimit(l, nil)(billingHandler(true))

	request(t, h, "10.0.0.3")
	if rec := request(t, h, "10.0.0.3"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("same IP: status %d, want 429", rec.Code)
	}
	if rec := request(t, h, "10.0.0.4"); rec.Code != http.StatusOK {
		t.Fatalf("other IP: status %d, want 200", rec.Code)
	}
}

// Budget comes back over time, so a refused client recovers on its own.
func TestRenderLimitRefillsOverTime(t *testing.T) {
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: 1})
	now := time.Now()
	l.now = func() time.Time { return now }
	h := RenderLimit(l, nil)(billingHandler(true))

	request(t, h, "10.0.0.5")
	if rec := request(t, h, "10.0.0.5"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", rec.Code)
	}
	now = now.Add(2 * time.Second) // 60/min = 1 token/s
	if rec := request(t, h, "10.0.0.5"); rec.Code != http.StatusOK {
		t.Fatalf("after refill: status %d, want 200", rec.Code)
	}
}

// A disabled limiter must be a pass-through, not a panic: nil is the
// documented "off" value and main.go passes it straight through.
func TestRenderLimitDisabled(t *testing.T) {
	if l := NewRenderLimiter(RenderLimitConfig{PerMinute: 0}); l != nil {
		t.Fatalf("PerMinute 0 returned a limiter, want nil")
	}
	h := RenderLimit(nil, nil)(billingHandler(true))
	for range 10 {
		if rec := request(t, h, "10.0.0.6"); rec.Code != http.StatusOK {
			t.Fatalf("status %d, want 200", rec.Code)
		}
	}
}

// The tracked-IP cap bounds memory against forged X-Forwarded-For,
// and must not refuse the caller that trips it.
func TestRenderLimitBoundsTrackedIPs(t *testing.T) {
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: 5})
	h := RenderLimit(l, nil)(billingHandler(true))

	for i := range maxTrackedRenderIPs + 500 {
		ip := netIP(i)
		if rec := request(t, h, ip); rec.Code != http.StatusOK {
			t.Fatalf("fresh IP %s: status %d, want 200", ip, rec.Code)
		}
	}
	l.mu.Lock()
	n := len(l.buckets)
	l.mu.Unlock()
	if n > maxTrackedRenderIPs {
		t.Fatalf("tracking %d IPs, want at most %d", n, maxTrackedRenderIPs)
	}
}

func netIP(i int) string {
	return "10." + itoa(i>>16&0xff) + "." + itoa(i>>8&0xff) + "." + itoa(i&0xff)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
