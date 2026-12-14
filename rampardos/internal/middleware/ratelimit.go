package middleware

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Cap on IPs the render limiter tracks. RealIP trusts X-Forwarded-For,
// so a client that forges it can pose as any number of IPs; the cap
// keeps that from growing the map without bound. Same reasoning as
// maxTrackedIPs for logins, but counted separately: a flood of forged
// addresses on the public render routes must not evict the entries
// that are holding back a password-guessing run.
const maxTrackedRenderIPs = 8192

// RenderLimitConfig configures RenderLimit. A non-positive PerMinute
// disables the limiter entirely.
type RenderLimitConfig struct {
	// PerMinute is the sustained render budget per client IP.
	PerMinute float64
	// Burst is the most a single IP may spend at once. Zero means
	// PerMinute (a full minute's budget).
	Burst float64
}

// RenderLimiter caps how much *render work* one client IP may cause,
// as a token bucket per IP.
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
type RenderLimiter struct {
	perMinute float64
	burst     float64

	mu      sync.Mutex
	buckets map[string]*renderBucket
	now     func() time.Time
}

type renderBucket struct {
	tokens float64
	last   time.Time
}

// NewRenderLimiter builds a limiter from cfg. It returns nil when cfg
// disables limiting, and a nil *RenderLimiter allows everything, so
// callers need no branch of their own.
func NewRenderLimiter(cfg RenderLimitConfig) *RenderLimiter {
	if cfg.PerMinute <= 0 {
		return nil
	}
	burst := cfg.Burst
	if burst <= 0 {
		burst = cfg.PerMinute
	}
	return &RenderLimiter{
		perMinute: cfg.PerMinute,
		burst:     burst,
		buckets:   make(map[string]*renderBucket),
		now:       time.Now,
	}
}

// Allow reports whether ip still has budget, without spending any.
// A caller that is already over its limit is refused before the work
// starts; what it actually costs is settled by Charge afterwards.
func (l *RenderLimiter) Allow(ip string) (ok bool, retryAfter time.Duration) {
	if l == nil {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	b := l.bucketLocked(ip)
	if b.tokens >= 1 {
		return true, 0
	}
	// Time until one whole token is back.
	need := 1 - b.tokens
	secs := need * 60 / l.perMinute
	return false, time.Duration(math.Ceil(secs)) * time.Second
}

// Charge spends one token for ip. It is called only once the handler
// has done real render work, and may take the bucket negative: work
// already spent is never forgiven, it only delays the next Allow.
func (l *RenderLimiter) Charge(ip string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bucketLocked(ip).tokens--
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
			// login limiter accepts for a forged-IP flood.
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
// another. Callers hold mu.
func (l *RenderLimiter) pruneLocked(now time.Time) bool {
	for k, b := range l.buckets {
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

// RenderLimit refuses a client that has spent its render budget, and
// charges the ones whose handler reports real work via ChargeRender.
// A nil limiter returns the handler untouched.
func RenderLimit(l *RenderLimiter, onRejected func(string)) func(http.Handler) http.Handler {
	if l == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := clientIP(r)
			if ok, retryAfter := l.Allow(ip); !ok {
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

			charge := &renderCharge{}
			ctx := contextWithCharge(r.Context(), charge)
			next.ServeHTTP(w, r.WithContext(ctx))

			if charge.billable {
				l.Charge(ip)
			}
		})
	}
}
