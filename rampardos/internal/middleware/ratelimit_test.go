package middleware

import (
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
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

// Admission needs one whole token. A bucket that could not hold one —
// a burst under 1, or a rate under 1 with no burst set — refused every
// request for good, the first included.
func TestRenderLimitBurstHoldsAtLeastOneToken(t *testing.T) {
	for _, cfg := range []RenderLimitConfig{
		{PerMinute: 60, Burst: 0.5},
		{PerMinute: 0.5},
	} {
		l := NewRenderLimiter(cfg)
		if l == nil {
			t.Fatalf("%+v: no limiter", cfg)
		}
		now := time.Now()
		l.now = func() time.Time { return now }
		h := RenderLimit(l, nil)(billingHandler(true))

		if rec := request(t, h, "203.0.113.30"); rec.Code != http.StatusOK {
			t.Errorf("%+v: first request status %d, want 200", cfg, rec.Code)
		}
		if rec := request(t, h, "203.0.113.30"); rec.Code != http.StatusTooManyRequests {
			t.Errorf("%+v: second request status %d, want 429", cfg, rec.Code)
		}
	}
}

// A rate that is not a number is "off", like 0. As a limiter its
// arithmetic would be NaN throughout and nobody would ever be admitted.
func TestRenderLimitNaNRateIsDisabled(t *testing.T) {
	if l := NewRenderLimiter(RenderLimitConfig{PerMinute: math.NaN(), Burst: 5}); l != nil {
		t.Fatal("a NaN rate built a limiter")
	}
	// A NaN burst falls back to the rate, as 0 does.
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: math.NaN()})
	if l == nil || l.burst != 60 {
		t.Fatalf("NaN burst: limiter %+v, want burst 60", l)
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

// An exempt network is the install's own consumer: never refused and
// never charged, however much it renders. Everyone else is still
// limited.
func TestRenderLimitExemptNetworks(t *testing.T) {
	exempt, err := ParseNetworks("", InternalNetworks)
	if err != nil {
		t.Fatal(err)
	}
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: 2, Exempt: exempt})
	h := RenderLimit(l, nil)(billingHandler(true))

	for _, ip := range []string{"172.18.0.5", "127.0.0.1"} {
		for i := range 50 {
			if rec := request(t, h, ip); rec.Code != http.StatusOK {
				t.Fatalf("exempt %s, render %d: status %d, want 200", ip, i+1, rec.Code)
			}
		}
	}
	l.mu.Lock()
	n := len(l.buckets)
	l.mu.Unlock()
	if n != 0 {
		t.Errorf("exempt clients hold %d buckets, want none", n)
	}

	for range 2 {
		request(t, h, "203.0.113.9")
	}
	if rec := request(t, h, "203.0.113.9"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("public client past its burst: status %d, want 429", rec.Code)
	}
}

// Burst bounds the renders one client has in flight, not just the ones
// it has already been charged for. Checked against spent tokens alone,
// all ten of these passed on the first token: none had been charged
// yet when the others were admitted.
func TestRenderLimitBoundsRendersInFlight(t *testing.T) {
	const burst, callers = 3, 10
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: burst})
	now := time.Now()
	l.now = func() time.Time { return now } // no refill mid-test

	entered := make(chan struct{}, callers)
	gate := make(chan struct{})
	h := RenderLimit(l, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-gate
		ChargeRender(r)
		w.WriteHeader(http.StatusOK)
	}))

	var served, refused atomic.Int32
	var wg sync.WaitGroup
	for range callers {
		wg.Go(func() {
			switch rec := request(t, h, "203.0.113.20"); rec.Code {
			case http.StatusOK:
				served.Add(1)
			case http.StatusTooManyRequests:
				refused.Add(1)
			default:
				t.Errorf("status %d, want 200 or 429", rec.Code)
			}
		})
	}

	// The admitted renders block on gate, so nothing is charged yet:
	// the refusals below come from the claims alone.
	for range burst {
		<-entered
	}
	deadline := time.Now().Add(5 * time.Second)
	for refused.Load() < callers-burst && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := refused.Load(); got != callers-burst {
		t.Errorf("%d refused while %d renders were in flight, want %d", got, burst, callers-burst)
	}
	select {
	case <-entered:
		t.Errorf("more than %d renders in flight at burst %d", burst, burst)
	default:
	}

	close(gate)
	wg.Wait()
	if got := served.Load(); got != burst {
		t.Errorf("%d served, want %d", got, burst)
	}
	// All three rendered, so the budget is spent, not merely claimed.
	if rec := request(t, h, "203.0.113.20"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("after %d renders at burst %d: status %d, want 429", burst, burst, rec.Code)
	}
}

// A request that turns out free hands its claim back: it holds budget
// only while it is in flight.
func TestRenderLimitFreeRequestReturnsItsClaim(t *testing.T) {
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: 2})
	now := time.Now()
	l.now = func() time.Time { return now }

	entered := make(chan struct{}, 2)
	gate := make(chan struct{})
	var calls atomic.Int32
	h := RenderLimit(l, nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Only the first two hold their claim open. A third that is
		// wrongly admitted returns at once, so the test fails on its
		// status instead of hanging on the gate it would close itself.
		if calls.Add(1) <= 2 {
			entered <- struct{}{}
			<-gate
		}
		w.WriteHeader(http.StatusOK) // never calls ChargeRender
	}))

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { request(t, h, "203.0.113.21") })
	}
	<-entered
	<-entered
	if rec := request(t, h, "203.0.113.21"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("third request with both tokens claimed: status %d, want 429", rec.Code)
	}
	close(gate)
	wg.Wait()

	l.mu.Lock()
	b := l.buckets[renderKey("203.0.113.21")]
	tokens, inflight := b.tokens, b.inflight
	l.mu.Unlock()
	if tokens != 2 || inflight != 0 {
		t.Errorf("after two free requests: tokens=%v inflight=%d, want 2 and 0", tokens, inflight)
	}
}

// A handler that panics must not keep its claim, or each panic would
// cost the client a token for good.
func TestRenderLimitPanicReturnsItsClaim(t *testing.T) {
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: 1})
	h := RenderLimit(l, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	func() {
		defer func() { _ = recover() }()
		request(t, h, "203.0.113.22")
	}()

	l.mu.Lock()
	inflight := l.buckets[renderKey("203.0.113.22")].inflight
	l.mu.Unlock()
	if inflight != 0 {
		t.Errorf("inflight=%d after a panicking handler, want 0", inflight)
	}
}

// An IPv6 client holds a whole /64, so the budget is the /64's: every
// address in it draws on one bucket. IPv4 stays per address.
func TestRenderLimitKeysIPv6OnThePrefix(t *testing.T) {
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: 2})
	h := RenderLimit(l, nil)(billingHandler(true))

	from := func(remote string) int {
		req := httptest.NewRequest(http.MethodGet, "/staticmap", nil)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	from("[2001:db8:1:2::1]:1")
	from("[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:1")
	if code := from("[2001:db8:1:2::3]:1"); code != http.StatusTooManyRequests {
		t.Errorf("third address in one /64 at burst 2: status %d, want 429", code)
	}
	if code := from("[2001:db8:1:3::1]:1"); code != http.StatusOK {
		t.Errorf("address in another /64: status %d, want 200", code)
	}

	for key, want := range map[string]string{
		"2001:db8:1:2::1":     "2001:db8:1:2::/64",
		"198.51.100.7":        "198.51.100.7",
		"::ffff:198.51.100.7": "198.51.100.7", // IPv4-mapped is the IPv4 client
		"not-an-address":      "not-an-address",
	} {
		if got := renderKey(key); got != want {
			t.Errorf("renderKey(%q) = %q, want %q", key, got, want)
		}
	}
}

// Pruning must not drop a bucket whose requests are still in flight:
// their claims would go with it, and the client's next request would
// start on a fresh, full bucket.
func TestRenderLimitPruneKeepsBucketsInFlight(t *testing.T) {
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: 5})
	b, _ := l.reserve("203.0.113.23")
	if b == nil {
		t.Fatal("fresh client refused")
	}
	l.reserve("203.0.113.24")
	idle, _ := l.reserve("203.0.113.25")
	l.settle(idle, false)

	l.mu.Lock()
	l.pruneLocked(l.now())
	_, kept := l.buckets["203.0.113.23"]
	_, dropped := l.buckets["203.0.113.25"]
	l.mu.Unlock()
	if !kept {
		t.Error("bucket with a request in flight was pruned")
	}
	if dropped {
		t.Error("idle full bucket survived the prune")
	}
}

// The tracked-IP cap bounds memory against a flood of addresses, and
// must not refuse the caller that trips it.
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
