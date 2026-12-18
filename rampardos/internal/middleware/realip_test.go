package middleware

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"testing"
)

func mustNetworks(t *testing.T, list string) []netip.Prefix {
	t.Helper()
	p, err := ParseNetworks(list, InternalNetworks)
	if err != nil {
		t.Fatalf("ParseNetworks(%q): %v", list, err)
	}
	return p
}

// resolvedIP runs one request through ClientIP and returns the address
// the limiters would key on.
func resolvedIP(t *testing.T, trusted []netip.Prefix, remote string, header http.Header) string {
	t.Helper()
	var got string
	h := ClientIP(trusted)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = clientIP(r)
	}))
	req := httptest.NewRequest(http.MethodGet, "/staticmap", nil)
	req.RemoteAddr = remote
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	return got
}

// A peer that is not a trusted proxy is the client, whatever it claims.
// chi's RealIP believed each of these headers from anyone.
func TestClientIPIgnoresHeadersFromUntrustedPeer(t *testing.T) {
	trusted := mustNetworks(t, "")
	for _, name := range []string{"X-Forwarded-For", "X-Real-IP", "True-Client-IP"} {
		got := resolvedIP(t, trusted, "203.0.113.7:4000", http.Header{name: {"1.2.3.4"}})
		if got != "203.0.113.7" {
			t.Errorf("%s from an untrusted peer: client %q, want the peer 203.0.113.7", name, got)
		}
	}
}

// Behind a proxy the client is the entry the proxy appended. What the
// client wrote in front of it is not believed.
func TestClientIPTakesTheEntryTheProxyAppended(t *testing.T) {
	trusted := mustNetworks(t, "")
	cases := []struct {
		name string
		xff  []string
		want string
	}{
		{"one proxy", []string{"198.51.100.4"}, "198.51.100.4"},
		{"forged entry in front", []string{"9.9.9.9, 198.51.100.4"}, "198.51.100.4"},
		{"forged private entry in front", []string{"10.9.9.9, 198.51.100.4"}, "198.51.100.4"},
		{"two proxies", []string{"9.9.9.9, 198.51.100.4, 10.0.0.3"}, "198.51.100.4"},
		{"two header lines", []string{"9.9.9.9", "198.51.100.4"}, "198.51.100.4"},
		{"entry with a port", []string{"198.51.100.4:5123"}, "198.51.100.4"},
		{"IPv6 client", []string{"2001:db8::1"}, "2001:db8::1"},
		{"internal caller through the proxy", []string{"172.18.0.5, 10.0.0.3"}, "172.18.0.5"},
		{"garbage in front", []string{"nonsense, 198.51.100.4"}, "198.51.100.4"},
		{"garbage behind a proxy hop", []string{"198.51.100.4, nonsense, 10.0.0.3"}, "10.0.0.3"},
	}
	for _, c := range cases {
		got := resolvedIP(t, trusted, "10.0.0.2:4000", http.Header{"X-Forwarded-For": c.xff})
		if got != c.want {
			t.Errorf("%s: client %q, want %q", c.name, got, c.want)
		}
	}
}

// Without a usable X-Forwarded-For the proxy itself is the client.
// X-Real-IP and True-Client-IP carry no chain, so they are never read:
// a proxy that does not set them forwards the client's own value.
func TestClientIPFallsBackToThePeer(t *testing.T) {
	trusted := mustNetworks(t, "")
	for _, h := range []http.Header{
		{},
		{"X-Real-Ip": {"1.2.3.4"}},
		{"True-Client-Ip": {"1.2.3.4"}},
		{"X-Forwarded-For": {"nonsense"}},
		{"X-Forwarded-For": {""}},
	} {
		if got := resolvedIP(t, trusted, "10.0.0.2:4000", h); got != "10.0.0.2" {
			t.Errorf("headers %v: client %q, want the peer 10.0.0.2", h, got)
		}
	}
}

// An IPv4-mapped peer is the IPv4 proxy it carries.
func TestClientIPUnmapsThePeer(t *testing.T) {
	trusted := mustNetworks(t, "")
	got := resolvedIP(t, trusted, "[::ffff:10.0.0.2]:4000", http.Header{"X-Forwarded-For": {"198.51.100.4"}})
	if got != "198.51.100.4" {
		t.Errorf("client %q, want 198.51.100.4", got)
	}
}

// TRUSTED_PROXIES=off is a server exposed directly: no header counts.
func TestClientIPTrustsNobodyWhenOff(t *testing.T) {
	trusted := mustNetworks(t, "off")
	got := resolvedIP(t, trusted, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {"198.51.100.4"}})
	if got != "10.0.0.2" {
		t.Errorf("client %q, want the peer 10.0.0.2", got)
	}
}

func TestParseNetworks(t *testing.T) {
	contains := func(ps []netip.Prefix, ip string) bool {
		return networksContain(ps, netip.MustParseAddr(ip))
	}

	def := mustNetworks(t, "  ")
	for _, ip := range []string{"127.0.0.1", "10.1.2.3", "172.18.0.1", "192.168.1.1", "::1", "fd00::1"} {
		if !contains(def, ip) {
			t.Errorf("default does not contain %s", ip)
		}
	}
	for _, ip := range []string{"8.8.8.8", "172.32.0.1", "169.254.169.254", "2606:4700::1111"} {
		if contains(def, ip) {
			t.Errorf("default contains %s", ip)
		}
	}

	if off := mustNetworks(t, "OFF"); len(off) != 0 {
		t.Errorf("off parsed to %v, want none", off)
	}

	custom := mustNetworks(t, "203.0.113.9, 2001:db8::/32 ,::ffff:198.51.100.0/120")
	for _, ip := range []string{"203.0.113.9", "2001:db8:1::1", "198.51.100.77"} {
		if !contains(custom, ip) {
			t.Errorf("custom list does not contain %s", ip)
		}
	}
	if contains(custom, "203.0.113.10") || contains(custom, "10.0.0.1") {
		t.Error("custom list contains an address outside it (the default must not be merged in)")
	}

	for _, bad := range []string{"proxy.internal", "10.0.0.0/33", "10.0.0.1,nope"} {
		if _, err := ParseNetworks(bad, InternalNetworks); err == nil {
			t.Errorf("ParseNetworks(%q) succeeded, want an error", bad)
		}
	}
}

// The reason ClientIP exists: a caller rotating a forwarded header must
// stay one client to the render limiter. With chi's RealIP each of
// these requests arrived as a fresh address with a full bucket.
func TestForgedHeadersDoNotBuyAFreshRenderBudget(t *testing.T) {
	l := NewRenderLimiter(RenderLimitConfig{PerMinute: 60, Burst: 3})
	h := ClientIP(mustNetworks(t, ""))(RenderLimit(l, nil)(billingHandler(true)))

	for _, name := range []string{"X-Forwarded-For", "X-Real-IP", "True-Client-IP"} {
		refused := false
		for i := range 10 {
			req := httptest.NewRequest(http.MethodGet, "/staticmap", nil)
			req.RemoteAddr = "203.0.113.7:4000"
			req.Header.Set(name, "198.51.100."+strconv.Itoa(i+1))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code == http.StatusTooManyRequests {
				refused = true
				break
			}
		}
		if !refused {
			t.Errorf("rotating %s: 10 renders at burst 3 were all served", name)
		}
	}
}
