package services

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
)

// blockedNetworks are the ranges this server must not be talked into
// connecting to on a requester's behalf: everything the IANA
// special-purpose registries mark as not globally reachable.
//
// Loopback and the private ranges reach services that are reachable
// only because this process sits inside the network. Link-local covers
// the cloud metadata endpoints (169.254.169.254 and fd00:ec2::254),
// which hand out credentials to anything that asks; 100.64/10 holds
// Alibaba's (100.100.100.200). The rest name no host this server has
// any business fetching a marker from, and some are routed inside
// networks precisely because nothing public uses them (198.18/15,
// 240/4).
//
// A table, not a chain of net.IP helpers: what is refused is then one
// list to read against the registry, and a missing range is a missing
// line. The helpers covered loopback, private, link-local and
// multicast and left the rest open.
var blockedNetworks = mustPrefixes(
	// IPv4
	"0.0.0.0/8",       // "this network"; 0.0.0.0 reaches the local host
	"10.0.0.0/8",      // private
	"100.64.0.0/10",   // carrier-grade NAT
	"127.0.0.0/8",     // loopback
	"169.254.0.0/16",  // link-local, cloud metadata
	"172.16.0.0/12",   // private
	"192.0.0.0/24",    // IETF protocol assignments
	"192.0.2.0/24",    // documentation
	"192.88.99.0/24",  // 6to4 relay anycast (deprecated)
	"192.168.0.0/16",  // private
	"198.18.0.0/15",   // benchmarking
	"198.51.100.0/24", // documentation
	"203.0.113.0/24",  // documentation
	"224.0.0.0/4",     // multicast
	"240.0.0.0/4",     // reserved, limited broadcast
	// IPv6
	"::/96",          // unspecified, loopback, IPv4-compatible (deprecated)
	"64:ff9b:1::/48", // local-use NAT64
	"100::/64",       // discard-only
	"2001::/23",      // IETF protocol assignments, Teredo
	"2001:db8::/32",  // documentation
	"2002::/16",      // 6to4: an IPv4 address in an IPv6 one
	"fc00::/7",       // unique-local
	"fe80::/10",      // link-local
	"fec0::/10",      // site-local (deprecated)
	"ff00::/8",       // multicast
)

// nat64Prefix is the well-known NAT64 prefix. An address in it is an
// IPv4 address a gateway will connect to, so it is judged as that
// address rather than refused or allowed wholesale.
var nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")

func mustPrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(cidrs))
	for i, c := range cidrs {
		out[i] = netip.MustParsePrefix(c)
	}
	return out
}

// blockedAddr reports whether addr is one this server must not connect
// to for a requester. An invalid address is blocked.
func blockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	// An IPv4-mapped IPv6 address (::ffff:127.0.0.1) is the IPv4
	// address it carries; as IPv6 it would match none of the IPv4
	// lines. A zone only names an interface.
	addr = addr.Unmap().WithZone("")
	if nat64Prefix.Contains(addr) {
		b := addr.As16()
		return blockedAddr(netip.AddrFrom4([4]byte(b[12:16])))
	}
	for _, p := range blockedNetworks {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// blockedIP is blockedAddr for a net.IP.
func blockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	return !ok || blockedAddr(addr)
}

// AssetHostPolicy decides which hosts an asset fetch may reach.
//
// The staticmap endpoints are public and the requester supplies marker
// URLs, so without this the server fetches whatever it is told to —
// including addresses only it can reach. The check runs per connection
// rather than on the URL, because the HTTP client follows redirects: a
// URL on a public host can still land on 169.254.169.254, and a name
// checked up front can resolve differently when it is dialled (DNS
// rebinding). Dialling is the only point where the address is final.
type AssetHostPolicy struct {
	// allowed holds lowercase hostnames exempt from the IP check, for
	// an operator who serves markers from inside their own network.
	allowed map[string]bool
}

// NewAssetHostPolicy builds a policy. allowHosts is a comma-separated
// list of hostnames (no scheme, no port) that may resolve to otherwise
// blocked addresses.
func NewAssetHostPolicy(allowHosts string) *AssetHostPolicy {
	p := &AssetHostPolicy{allowed: map[string]bool{}}
	for _, h := range strings.Split(allowHosts, ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			p.allowed[h] = true
		}
	}
	return p
}

// AllowedHosts lists the exempt hosts, for logging at startup.
func (p *AssetHostPolicy) AllowedHosts() []string {
	if p == nil {
		return nil
	}
	out := make([]string, 0, len(p.allowed))
	for h := range p.allowed {
		out = append(out, h)
	}
	return out
}

// ErrBlockedAddress is returned when a fetch is refused. It deliberately
// does not name the address: the caller supplied the URL, and telling
// them which addresses answer turns this endpoint into a port scanner.
var ErrBlockedAddress = errors.New("refusing to fetch from a non-public address")

// CheckURL rejects a URL this server will not fetch at all, before any
// connection is made. It is a cheap first pass; the address check at
// dial time is what actually holds, since redirects and DNS can both
// move the target afterwards.
func (p *AssetHostPolicy) CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	// Only http(s). file://, gopher:// and friends are not fetches a
	// requester gets to ask this server to perform.
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("invalid URL: no host")
	}
	return nil
}

// controlConn is the net.Dialer Control hook: it runs after the address
// is resolved and before the connection is made, for every address the
// dialer tries, redirects included.
func (p *AssetHostPolicy) controlConn(_ string, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrBlockedAddress
	}
	// ParseAddr, unlike net.ParseIP, keeps a zone and refuses nothing
	// the dialer would dial; an address it cannot read is refused.
	addr, err := netip.ParseAddr(host)
	if err != nil || blockedAddr(addr) {
		return ErrBlockedAddress
	}
	return nil
}

// configuredHostKey carries, in a fetch's context, the host of a URL an
// admin configured. See ConfiguredDialContext.
type configuredHostKey struct{}

// withConfiguredHost marks ctx as a fetch of an admin-configured URL on
// host (a name or an IP literal, no port).
func withConfiguredHost(ctx context.Context, host string) context.Context {
	return context.WithValue(ctx, configuredHostKey{}, strings.ToLower(host))
}

// DialContext returns a dial function that refuses blocked addresses,
// for an http.Transport. Hosts on the allowlist bypass the check.
func (p *AssetHostPolicy) DialContext(base *net.Dialer) func(context.Context, string, string) (net.Conn, error) {
	return p.dialContext(base, false)
}

// ConfiguredDialContext is DialContext for fetches of URLs an admin
// configured (an external style's tile URL), not ones a requester
// supplied. The host of the configured URL itself may be anywhere,
// private addresses and IP literals included: the admin put it there,
// and an internal tile server is an ordinary thing to point a style at.
//
// Only that host is let through, and only for that fetch. A redirect to
// any other host is judged like a requester's URL, so a third-party
// tile server still cannot send this server to 169.254.169.254.
//
// It must be the dialer of a transport used for nothing else. A
// transport keeps connections and reuses them by host and port without
// dialling again, so on a shared one a requester's marker URL naming
// the internal tile server would ride a connection this let through.
func (p *AssetHostPolicy) ConfiguredDialContext(base *net.Dialer) func(context.Context, string, string) (net.Conn, error) {
	return p.dialContext(base, true)
}

func (p *AssetHostPolicy) dialContext(base *net.Dialer, configured bool) func(context.Context, string, string) (net.Conn, error) {
	guarded := *base
	guarded.Control = p.controlConn

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, ErrBlockedAddress
		}
		// The transport hands the request's context values to the dial,
		// so this is the host of the URL this very fetch was started
		// for. An IP literal counts here, unlike on the allowlist: it
		// exempts one fetch whose first hop the admin chose, not every
		// fetch that ever lands on that address.
		if configured {
			if h, _ := ctx.Value(configuredHostKey{}).(string); h != "" && h == strings.ToLower(host) {
				return base.DialContext(ctx, network, addr)
			}
		}
		// Only an allowlisted *name* is exempt, never a bare IP. An
		// address literal names no host, so exempting it would let
		// every host that resolves to that address through — including
		// a redirect target that merely shares it.
		if p != nil && net.ParseIP(host) == nil && p.allowed[strings.ToLower(host)] {
			return base.DialContext(ctx, network, addr)
		}
		return guarded.DialContext(ctx, network, addr)
	}
}
