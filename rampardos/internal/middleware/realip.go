package middleware

import (
	"fmt"
	"net/http"
	"net/netip"
	"strings"
)

// InternalNetworks is loopback plus the private ranges: the addresses a
// reverse proxy or a sidecar client (poracle) on the same host or
// container network connects from. It is the default for both
// TRUSTED_PROXIES and RENDER_RATE_EXEMPT.
const InternalNetworks = "127.0.0.0/8,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,fc00::/7"

// ParseNetworks parses a comma-separated list of CIDRs and bare
// addresses. An empty list means def, and "off" means none: compose
// files pass an unset variable as empty, so empty cannot mean "none".
// A bad entry is an error rather than a skipped one, because a typo in
// either list silently changes who is trusted.
func ParseNetworks(list, def string) ([]netip.Prefix, error) {
	list = strings.TrimSpace(list)
	if strings.EqualFold(list, "off") {
		return nil, nil
	}
	if list == "" {
		list = def
	}
	var out []netip.Prefix
	for _, entry := range strings.Split(list, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if p, err := netip.ParsePrefix(entry); err == nil {
			// Addresses are compared unmapped, so an IPv4-mapped
			// prefix (::ffff:10.0.0.0/104) becomes the IPv4 one it
			// means; left as written it would match nothing.
			if p.Addr().Is4In6() {
				if p.Bits() < 96 {
					return nil, fmt.Errorf("%q is wider than the IPv4-mapped range", entry)
				}
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("%q is neither an address nor a CIDR", entry)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

// networksContain reports whether addr falls in any of the prefixes.
func networksContain(prefixes []netip.Prefix, addr netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// parseHostAddr reads an address that may carry a port ("1.2.3.4",
// "1.2.3.4:80", "[::1]:80"). An IPv4-mapped IPv6 address is judged as
// the IPv4 address it carries, and a zone is dropped.
func parseHostAddr(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil {
		ap, err := netip.ParseAddrPort(s)
		if err != nil {
			return netip.Addr{}, false
		}
		a = ap.Addr()
	}
	return a.Unmap().WithZone(""), true
}

// ClientIP puts the client's address in r.RemoteAddr, taking it from
// X-Forwarded-For only when the connection comes from a trusted proxy.
//
// It replaces chi's RealIP, which believed True-Client-IP, X-Real-IP
// and the *first* X-Forwarded-For entry from any peer. Those are all
// values the requester writes, so one header gave every request a
// fresh address — and with it a fresh render budget and a fresh login
// failure count.
//
// A header is only as good as whoever sent it, so:
//   - a peer outside trusted is the client, whatever headers it sends;
//   - from a trusted peer, X-Forwarded-For is read right to left, each
//     proxy having appended the address it saw. The first entry that is
//     not itself a trusted proxy is the client. Everything left of it
//     was supplied by that client and is ignored;
//   - if every entry is trusted, the leftmost is the client (a caller
//     inside the network, reaching us through the proxy).
//
// Only X-Forwarded-For is read. X-Real-IP and True-Client-IP carry no
// chain: a proxy that does not set them passes the client's own value
// through, and nothing here could tell. The proxy must therefore
// append to (or set) X-Forwarded-For.
func ClientIP(trusted []netip.Prefix) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ip, ok := forwardedClient(r, trusted); ok {
				r.RemoteAddr = ip.String()
			}
			next.ServeHTTP(w, r)
		})
	}
}

// forwardedClient returns the client address X-Forwarded-For names, or
// false when the header is not to be used: the peer is not a trusted
// proxy, or it sent no usable entry.
func forwardedClient(r *http.Request, trusted []netip.Prefix) (netip.Addr, bool) {
	peer, ok := parseHostAddr(r.RemoteAddr)
	if !ok || !networksContain(trusted, peer) {
		return netip.Addr{}, false
	}
	// Several header lines are one list, in order.
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")

	var client netip.Addr
	found := false
	for i := len(hops) - 1; i >= 0; i-- {
		hop, ok := parseHostAddr(strings.TrimSpace(hops[i]))
		if !ok {
			// Not an address: nothing left of it can be believed
			// either. Stay with the nearest hop that was.
			break
		}
		client, found = hop, true
		if !networksContain(trusted, hop) {
			break
		}
	}
	return client, found
}
