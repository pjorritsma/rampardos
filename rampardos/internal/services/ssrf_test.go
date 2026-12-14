package services

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The address classification is the whole guard: if it misjudges one
// range, that range is reachable from a public endpoint.
func TestBlockedIPClassification(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.255.255.254", // loopback
		"10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", // RFC1918
		"169.254.169.254",          // cloud metadata
		"0.0.0.0",                  // unspecified
		"224.0.0.1",                // multicast
		"100.64.0.1", "100.127.0.1", // carrier-grade NAT
		"::1",                      // IPv6 loopback
		"fe80::1",                  // IPv6 link-local
		"fc00::1", "fd00::1",       // IPv6 unique-local
		"fd00:ec2::254",            // IPv6 metadata
		"::",                       // IPv6 unspecified
		"::ffff:127.0.0.1",         // IPv4-mapped loopback
		"::ffff:169.254.169.254",   // IPv4-mapped metadata
		"64:ff9b::7f00:1",          // NAT64-embedded loopback
	}
	for _, s := range blocked {
		if ip := net.ParseIP(s); !blockedIP(ip) {
			t.Errorf("%s allowed, want blocked", s)
		}
	}

	allowed := []string{
		"8.8.8.8", "1.1.1.1", "93.184.216.34",
		"172.32.0.1",  // just outside RFC1918
		"100.63.0.1", "100.128.0.1", // just outside CGNAT
		"2606:4700::1111",
	}
	for _, s := range allowed {
		if ip := net.ParseIP(s); blockedIP(ip) {
			t.Errorf("%s blocked, want allowed", s)
		}
	}

	if !blockedIP(nil) {
		t.Error("nil IP allowed, want blocked")
	}
}

// Only http(s) fetches may be requested of this server.
func TestCheckURLRejectsOtherSchemes(t *testing.T) {
	p := NewAssetHostPolicy("")
	for _, raw := range []string{
		"file:///etc/passwd",
		"gopher://localhost:70/x",
		"ftp://example.com/x.png",
		"http://",
	} {
		if err := p.CheckURL(raw); err == nil {
			t.Errorf("%q accepted, want rejected", raw)
		}
	}
	for _, raw := range []string{"http://example.com/a.png", "https://cdn.example.com/a.png"} {
		if err := p.CheckURL(raw); err != nil {
			t.Errorf("%q rejected: %v", raw, err)
		}
	}
}

// End to end: a real listener on loopback must not be reachable, which
// is what a marker URL pointing at an internal service would do.
func TestDialerRefusesLoopbackServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("secret"))
	}))
	defer srv.Close()

	client := &http.Client{Transport: &http.Transport{
		DialContext: NewAssetHostPolicy("").DialContext(&net.Dialer{Timeout: 2 * time.Second}),
	}}
	resp, err := client.Get(srv.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("loopback server was reachable, want refused")
	}
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("error %v, want ErrBlockedAddress", err)
	}
}

// The escape hatch: an operator who serves markers internally names
// the host. The exemption is by name — an IP literal is never exempt,
// or naming one host would free every host sharing its address.
func TestAllowlistedHostIsReachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	_, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatalf("split %s: %v", srv.URL, err)
	}
	// A name that resolves to loopback, so the address is blocked and
	// only the allowlist can let it through.
	const name = "localhost"
	url := "http://" + name + ":" + port

	client := &http.Client{Transport: &http.Transport{
		DialContext: NewAssetHostPolicy(name).DialContext(&net.Dialer{Timeout: 2 * time.Second}),
	}}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("allowlisted host refused: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", resp.StatusCode)
	}

	// The same server, not allowlisted, stays blocked.
	other := &http.Client{Transport: &http.Transport{
		DialContext: NewAssetHostPolicy("elsewhere.example").DialContext(&net.Dialer{Timeout: 2 * time.Second}),
	}}
	if resp, err := other.Get(url); err == nil {
		resp.Body.Close()
		t.Fatal("non-allowlisted host reachable, want refused")
	}

	// Naming the address instead of the host must not work.
	byIP := &http.Client{Transport: &http.Transport{
		DialContext: NewAssetHostPolicy("127.0.0.1").DialContext(&net.Dialer{Timeout: 2 * time.Second}),
	}}
	if resp, err := byIP.Get(srv.URL); err == nil {
		resp.Body.Close()
		t.Fatal("IP literal on the allowlist let a blocked address through")
	}
}

// A redirect from a public-looking URL to an internal one is the case
// a URL-only check misses, so the dial-time check must catch it.
func TestRedirectToLoopbackIsRefused(t *testing.T) {
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("secret"))
	}))
	defer internal.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL, http.StatusFound)
	}))
	defer redirector.Close()

	_, redirPort, _ := net.SplitHostPort(strings.TrimPrefix(redirector.URL, "http://"))
	// Allowlist only the first hop, by name, so the redirect target is
	// judged on its own: that is exactly the bypass being tested.
	client := &http.Client{Transport: &http.Transport{
		DialContext: NewAssetHostPolicy("localhost").DialContext(&net.Dialer{Timeout: 2 * time.Second}),
	}}
	resp, err := client.Get("http://localhost:" + redirPort + "/")
	if err == nil {
		body := make([]byte, 16)
		n, _ := resp.Body.Read(body)
		resp.Body.Close()
		t.Fatalf("redirect to loopback followed, got %q", body[:n])
	}
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("error %v, want ErrBlockedAddress", err)
	}
}

// The refusal must not report which address answered: the caller chose
// the URL, and a distinguishable error turns this into a port scanner.
func TestBlockedErrorNamesNoAddress(t *testing.T) {
	msg := ErrBlockedAddress.Error()
	for _, leak := range []string{"127.0.0.1", "169.254", "10.", "localhost", ":"} {
		if strings.Contains(msg, leak) {
			t.Errorf("error message %q leaks %q", msg, leak)
		}
	}
}

func TestDialContextRejectsMalformedAddress(t *testing.T) {
	d := NewAssetHostPolicy("").DialContext(&net.Dialer{})
	if _, err := d(context.Background(), "tcp", "not-an-address"); err == nil {
		t.Fatal("malformed address accepted")
	}
}
