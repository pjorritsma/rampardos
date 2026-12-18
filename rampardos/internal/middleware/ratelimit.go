package middleware

import (
	"context"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

// Cap on IPs the render limiter tracks. ClientIP believes
// X-Forwarded-For only from a trusted proxy, but a misconfigured proxy
// list, or a client with a whole IPv6 prefix, can still pose as any
// number of IPs; the cap keeps that from growing the map without
// bound. Same reasoning as maxTrackedIPs for logins, but counted
// separately: a flood of addresses on the public render routes must
// not evict the entries that are holding back a password-guessing run.
const maxTrackedRenderIPs = 8192

// RenderLimitConfig configures RenderLimit. A non-positive PerMinute
// disables the limiter entirely.
type RenderLimitConfig struct {
	// PerMinute is the sustained render budget per client IP.
	PerMinute float64
	// Burst is the most a single IP may spend at once. Zero means
	// PerMinute (a full minute's budget).
	Burst float64
	// Exempt lists client networks that are never limited or charged.
	// The limiter is there for the public internet; the install's own
	// consumer (poracle) is one address whose requests nearly all miss
	// the caches, so at any real volume it would be the first — and on
	// a quiet day the only — client refused.
	Exempt []netip.Prefix
}

// RenderLimiter caps how much *render work* one client may cause, as a
// token bucket per client (see renderKey).
//
// It deliberately does not count requests. The renderer already has a
// global semaphore, so an overload does not take the server down — it
// queues, and requests fail with 504 at REQUEST_TIMEOUT. What that
// ceiling does not do is decide *whose* work fills the queue, which is
// what this limiter is for.
//
// So the charge happens after the handler knows whether it rendered:
// a 304, a composite-cache hit and a validation error cost nothing and
// are never charged. poracle's normal burst is many requests sharing a
// viewport, which the caches absorb; a caller sweeping parameters
// misses every cache and is charged for each one. Charging up front
// would have those two look identical.
//
// Admission does claim a token, and holds it until the handler
// returns: a free request hands it back, a render spends it. A client
// can therefore have at most as many requests in flight as it has
// tokens, whatever they turn out to cost (see reserve).
type RenderLimiter struct {
	perMinute float64
	burst     float64
	exempt    []netip.Prefix

	mu      sync.Mutex
	buckets map[string]*renderBucket
	now     func() time.Time
}

type renderBucket struct {
	tokens float64
	last   time.Time
	// inflight counts admitted requests that have not returned yet.
	// Each holds one token's worth of budget until it is known whether
	// it rendered.
	inflight int
}

// NewRenderLimiter builds a limiter from cfg. It returns nil when cfg
// disables limiting, and a nil *RenderLimiter allows everything, so
// callers need no branch of their own.
func NewRenderLimiter(cfg RenderLimitConfig) *RenderLimiter {
	// Written so that NaN, which compares false to everything, is "off"
	// as well: with it every bucket's arithmetic is NaN and nobody is
	// ever admitted.
	if !(cfg.PerMinute > 0) {
		return nil
	}
	burst := cfg.Burst
	if !(burst > 0) {
		burst = cfg.PerMinute
	}
	// Admission needs one whole token, so a bucket that cannot hold one
	// (a burst of 0.5, or a rate under 1 with no burst set) refused
	// every request for good.
	if burst < 1 {
		burst = 1
	}
	return &RenderLimiter{
		perMinute: cfg.PerMinute,
		burst:     burst,
		exempt:    cfg.Exempt,
		buckets:   make(map[string]*renderBucket),
		now:       time.Now,
	}
}

// Exempt reports whether ip is in a network the limiter leaves alone.
// An address that does not parse is not exempt.
func (l *RenderLimiter) Exempt(ip string) bool {
	if l == nil || len(l.exempt) == 0 {
		return false
	}
	addr, ok := parseHostAddr(ip)
	return ok && networksContain(l.exempt, addr)
}

// renderKey is what a client's budget is keyed on: the address itself
// for IPv4, the /64 for IPv6. An IPv6 client is routinely handed a
// whole /64 and can use any address in it, so a bucket per address gave
// it 2^64 budgets without forging anything.
func renderKey(ip string) string {
	addr, ok := parseHostAddr(ip)
	if !ok {
		return ip
	}
	if addr.Is4() {
		// The parsed form, so an IPv4-mapped spelling of the same
		// client (::ffff:1.2.3.4) lands in the same bucket.
		return addr.String()
	}
	return netip.PrefixFrom(addr, 64).Masked().String()
}

// reserve admits a request for key if it has a whole token that no
// request already in flight has claimed, and claims it. It returns the
// bucket to settle with, or nil and how long to wait.
//
// The claim is what makes Burst a bound on work in flight. Checking
// only the tokens already spent let one client start any number of
// renders at once on a single token: each passed the check before any
// of them had been charged, and the debt was booked only after the
// render queue had been filled.
func (l *RenderLimiter) reserve(key string) (*renderBucket, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	b := l.bucketLocked(key)
	free := b.tokens - float64(b.inflight)
	if free >= 1 {
		b.inflight++
		return b, 0
	}
	// Time until one whole unclaimed token is back. It may come sooner:
	// a request in flight that turns out free returns its claim.
	secs := (1 - free) * 60 / l.perMinute
	return nil, time.Duration(math.Ceil(secs)) * time.Second
}

// settle ends a reservation. A request that rendered spends the token
// it claimed; one that turned out free (a 304, a cache hit, a shared
// render, a rejected parameter) hands it back.
func (l *RenderLimiter) settle(b *renderBucket, rendered bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b.inflight--
	if rendered {
		b.tokens--
	}
}

// bucketLocked returns ip's bucket, refilled to now. Callers hold mu.
func (l *RenderLimiter) bucketLocked(ip string) *renderBucket {
	now := l.now()
	b, ok := l.buckets[ip]
	if !ok {
		if len(l.buckets) >= maxTrackedRenderIPs && !l.pruneLocked(now) {
			// Map full of live entries: serve this address from a
			// scratch bucket rather than evicting a tracked one. It
			// is unlimited for this call, which is the same bound the
			// login limiter accepts for a flood of addresses.
			return &renderBucket{tokens: l.burst, last: now}
		}
		b = &renderBucket{tokens: l.burst, last: now}
		l.buckets[ip] = b
		return b
	}

	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens = math.Min(l.burst, b.tokens+elapsed*l.perMinute/60)
	}
	b.last = now
	return b
}

// pruneLocked drops buckets that have been full (and so idle) long
// enough to carry no state, and reports whether there is room for
// another. A bucket with requests in flight carries their claims and
// stays. Callers hold mu.
func (l *RenderLimiter) pruneLocked(now time.Time) bool {
	for k, b := range l.buckets {
		if b.inflight > 0 {
			continue
		}
		idle := now.Sub(b.last).Seconds()
		if b.tokens+idle*l.perMinute/60 >= l.burst {
			delete(l.buckets, k)
		}
	}
	return len(l.buckets) < maxTrackedRenderIPs
}

// renderChargeKey marks a request whose handler did real render work.
type renderChargeKey struct{}

// renderCharge is what the middleware puts in the request context for
// the handler to flip.
type renderCharge struct{ billable bool }

// ChargeRender marks r as having done render work, so the limiter
// charges it when the handler returns. Safe to call on a request that
// carries no limiter, and safe to call more than once: one request is
// charged at most once.
//
// Handlers call this instead of the middleware charging every request,
// because only the handler knows whether a 304, a cache hit or a
// rejected parameter made the request free.
func ChargeRender(r *http.Request) {
	if c, ok := r.Context().Value(renderChargeKey{}).(*renderCharge); ok {
		c.billable = true
	}
}

// contextWithCharge attaches the per-request charge marker.
func contextWithCharge(ctx context.Context, c *renderCharge) context.Context {
	return context.WithValue(ctx, renderChargeKey{}, c)
}

// RenderLimit refuses a client whose render budget is spent or claimed
// by its own requests in flight, and charges the ones whose handler
// reports real work via ChargeRender. A nil limiter returns the handler
// untouched.
func RenderLimit(l *RenderLimiter, onRejected func(string)) func(http.Handler) http.Handler {
	if l == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := clientIP(r)
			if l.Exempt(ip) {
				// No charge marker: ChargeRender is then a no-op.
				next.ServeHTTP(w, r)
				return
			}
			bucket, retryAfter := l.reserve(renderKey(ip))
			if bucket == nil {
				if onRejected != nil {
					onRejected(ip)
				}
				secs := int(retryAfter / time.Second)
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				http.Error(w, "Too many render requests, slow down.", http.StatusTooManyRequests)
				return
			}

			// Deferred, so a handler that panics still returns its
			// claim; it is charged if it had already reported work.
			charge := &renderCharge{}
			defer func() { l.settle(bucket, charge.billable) }()

			ctx := contextWithCharge(r.Context(), charge)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
