package middleware

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/lenisko/rampardos/internal/services"
)

const (
	sessionCookieName = "rampardos_session"
	sessionCookiePath = "/admin"

	// LoginPath is the admin login page. Unauthenticated page requests
	// are redirected here.
	LoginPath = "/admin/login"

	defaultAfterLogin = "/admin/stats"

	// Failed logins allowed per client within loginWindow. Once spent,
	// the client is refused until the window ends. A client is an IPv4
	// address or an IPv6 /64 (see loginKey).
	maxLoginFailures = 5
	loginWindow      = 15 * time.Minute

	// Cap on IPs the limiter tracks. ClientIP believes X-Forwarded-For
	// only from a trusted proxy, but a misconfigured proxy list, or a
	// client with a whole IPv6 prefix, can still pose as any number of
	// IPs; the cap keeps that from growing the map without bound.
	maxTrackedIPs = 4096

	// Failed logins allowed from all clients together within
	// loginWindow. Where a forged X-Forwarded-For is believed (see the
	// cap above) every guess gets a fresh IP, so the per-IP limit alone
	// does not bound guessing. Spent, it refuses password logins from
	// everyone until the window ends; existing sessions keep working.
	maxGlobalLoginFailures = 100
)

// LoginPageData is what the login page template receives.
type LoginPageData struct {
	Next     string
	Username string
	Error    string
	Disabled bool
}

// LoginRenderer renders the login page with the given status.
type LoginRenderer func(w http.ResponseWriter, status int, data LoginPageData)

// AdminAuthConfig configures AdminAuth.
type AdminAuthConfig struct {
	Username    string
	Password    string
	SessionTTL  time.Duration
	RenderLogin LoginRenderer
}

// AdminAuth guards the admin dashboard. Browsers log in through a form
// and get an in-memory session cookie; scripts may still send HTTP Basic
// credentials with each request. Both paths share one failed-login limit
// per client (see loginKey). With no credentials configured the
// dashboard is off.
//
// It does not protect against cross-site requests by itself: mount it
// behind http.CrossOriginProtection, because a browser that once used
// Basic auth resends those credentials on cross-site form posts.
type AdminAuth struct {
	userHash    [32]byte
	passHash    [32]byte
	enabled     bool
	ttl         time.Duration
	renderLogin LoginRenderer

	sessions *sessionStore
	limiter  *loginLimiter
	now      func() time.Time
}

// NewAdminAuth builds the admin authenticator.
func NewAdminAuth(cfg AdminAuthConfig) *AdminAuth {
	ttl := cfg.SessionTTL
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	a := &AdminAuth{
		userHash:    sha256.Sum256([]byte(cfg.Username)),
		passHash:    sha256.Sum256([]byte(cfg.Password)),
		enabled:     cfg.Username != "" && cfg.Password != "",
		ttl:         ttl,
		renderLogin: cfg.RenderLogin,
		now:         time.Now,
	}
	a.sessions = newSessionStore(a.clock)
	a.limiter = newLoginLimiter(a.clock)
	return a
}

func (a *AdminAuth) clock() time.Time { return a.now() }

// checkCredentials compares both values in constant time. Hashing first
// makes the comparison independent of the input lengths.
func (a *AdminAuth) checkCredentials(user, pass string) bool {
	u := sha256.Sum256([]byte(user))
	p := sha256.Sum256([]byte(pass))
	userOK := subtle.ConstantTimeCompare(u[:], a.userHash[:])
	passOK := subtle.ConstantTimeCompare(p[:], a.passHash[:])
	return userOK&passOK == 1
}

// Middleware requires a valid session or valid Basic credentials.
func (a *AdminAuth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.enabled {
			recordAuthError(http.StatusUnauthorized)
			http.Error(w, "Dashboard disabled: set ADMIN_USERNAME and ADMIN_PASSWORD.", http.StatusUnauthorized)
			return
		}

		if a.hasSession(r) {
			next.ServeHTTP(w, r)
			return
		}

		if user, pass, ok := r.BasicAuth(); ok {
			ip := clientIP(r)
			key := loginKey(ip)
			if !a.limiter.attempt(key) {
				recordAuthError(http.StatusTooManyRequests)
				http.Error(w, "Too many failed logins, try again later.", http.StatusTooManyRequests)
				return
			}
			if a.checkCredentials(user, pass) {
				a.limiter.succeeded(key)
				next.ServeHTTP(w, r)
				return
			}
			slog.Warn("Admin login failed", "ip", ip, "method", "basic")
			// No WWW-Authenticate: a browser would answer with its
			// own credentials dialog instead of the login page.
			recordAuthError(http.StatusUnauthorized)
			http.Error(w, "Invalid credentials.", http.StatusUnauthorized)
			return
		}

		if isPageRequest(r) {
			http.Redirect(w, r, LoginPath+"?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
			return
		}
		http.Error(w, "Login required.", http.StatusUnauthorized)
	})
}

// LoginPage handles GET /admin/login.
func (a *AdminAuth) LoginPage(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))
	if a.enabled && a.hasSession(r) {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	a.render(w, http.StatusOK, LoginPageData{Next: next, Disabled: !a.enabled})
}

// Login handles POST /admin/login.
func (a *AdminAuth) Login(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	next := safeNext(r.PostForm.Get("next"))
	user := r.PostForm.Get("username")
	pass := r.PostForm.Get("password")
	data := LoginPageData{Next: next, Username: user}

	if !a.enabled {
		data.Disabled = true
		a.render(w, http.StatusUnauthorized, data)
		return
	}

	ip := clientIP(r)
	key := loginKey(ip)
	if !a.limiter.attempt(key) {
		recordAuthError(http.StatusTooManyRequests)
		data.Error = "Too many failed attempts. Try again in a few minutes."
		a.render(w, http.StatusTooManyRequests, data)
		return
	}

	if !a.checkCredentials(user, pass) {
		slog.Warn("Admin login failed", "ip", ip, "method", "form")
		recordAuthError(http.StatusUnauthorized)
		data.Error = "Invalid username or password."
		a.render(w, http.StatusUnauthorized, data)
		return
	}

	a.limiter.succeeded(key)
	token, err := a.sessions.create(a.ttl)
	if err != nil {
		slog.Error("Failed to create admin session", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	slog.Info("Admin logged in", "ip", ip)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     sessionCookiePath,
		MaxAge:   int(a.ttl / time.Second),
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// Logout handles POST /admin/logout.
func (a *AdminAuth) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookieName); err == nil {
		a.sessions.remove(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     sessionCookiePath,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, LoginPath, http.StatusSeeOther)
}

func (a *AdminAuth) hasSession(r *http.Request) bool {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return false
	}
	return a.sessions.valid(c.Value)
}

func (a *AdminAuth) render(w http.ResponseWriter, status int, data LoginPageData) {
	w.Header().Set("Cache-Control", "no-store")
	if a.renderLogin == nil {
		http.Error(w, http.StatusText(status), status)
		return
	}
	a.renderLogin(w, status, data)
}

// isPageRequest reports whether an unauthenticated request should be
// sent to the login page rather than get a bare 401.
func isPageRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if strings.HasPrefix(r.URL.Path, "/admin/api/") {
		return false
	}
	return true
}

// safeNext keeps the post-login redirect on an admin page of this
// server, so the login form cannot be used as an open redirect.
func safeNext(next string) string {
	if next == "" || !strings.HasPrefix(next, "/admin") ||
		strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\\\r\n") {
		return defaultAfterLogin
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return defaultAfterLogin
	}
	if u.Path != "/admin" && !strings.HasPrefix(u.Path, "/admin/") {
		return defaultAfterLogin
	}
	if u.Path == LoginPath || strings.HasPrefix(u.Path, "/admin/api/") {
		return defaultAfterLogin
	}
	return next
}

// recordAuthError counts rejected credentials and the dashboard being
// off. A plain redirect to the login page is not an error.
func recordAuthError(status int) {
	if services.GlobalMetrics != nil {
		services.GlobalMetrics.RecordHTTPError("admin_auth", status)
	}
}

// isHTTPS reports whether the browser reached this server over HTTPS,
// which decides the session cookie's Secure flag. The server itself
// speaks plain HTTP, so it has to be told.
//
// X-Forwarded-Proto is the usual way, but a proxy sends it only when it
// is set up to (nginx is not, by default), and without it the cookie
// went out without Secure on an HTTPS site. So the browser's own word
// counts as well: the Origin of the login POST. CrossOriginProtection
// lets through only a same-origin POST, so that Origin is the origin of
// the page being logged in to.
//
// Either header is the requester's to write, and that is fine: it only
// decides a flag on the cookie handed back to that same requester.
func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	// A chain of proxies makes it a list; the first entry is the one
	// nearest the browser.
	proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	if strings.EqualFold(strings.TrimSpace(proto), "https") {
		return true
	}
	if origin, err := url.Parse(r.Header.Get("Origin")); err == nil && strings.EqualFold(origin.Scheme, "https") {
		return true
	}
	return false
}

// clientIP is the address the ClientIP middleware left in RemoteAddr.
func clientIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// loginKey is what a client's failed logins are counted on: the address
// for IPv4, the /64 for IPv6, as the render limiter keys its budgets.
// Counted per address, one IPv6 client, which is handed a whole /64, had
// 2^64 counters and was held back by the global limit alone. Reaching
// that limit refuses password logins from everyone, so a single client
// could keep the dashboard's login shut for as long as it cared to.
func loginKey(ip string) string { return renderKey(ip) }

// sessionStore keeps admin sessions in memory: a restart or a logout
// ends them, which a signed stateless cookie could not do.
type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]time.Time // token -> expiry
	now      func() time.Time
}

func newSessionStore(now func() time.Time) *sessionStore {
	return &sessionStore{sessions: make(map[string]time.Time), now: now}
}

func (s *sessionStore) create(ttl time.Duration) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(b)

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for t, exp := range s.sessions {
		if !now.Before(exp) {
			delete(s.sessions, t)
		}
	}
	s.sessions[token] = now.Add(ttl)
	return token, nil
}

func (s *sessionStore) valid(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[token]
	if !ok {
		return false
	}
	if !s.now().Before(exp) {
		delete(s.sessions, token)
		return false
	}
	return true
}

func (s *sessionStore) remove(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, token)
}

// loginLimiter counts failed logins per client (a loginKey), and from all
// clients together, in fixed windows.
//
// An attempt is counted as a failure before the password is checked
// (attempt) and taken back when it was right (succeeded). Checking the
// limit first and counting a failure afterwards let parallel guesses all
// pass the check before any of them was counted.
type loginLimiter struct {
	mu          sync.Mutex
	entries     map[string]*loginFailures
	global      int // failures from all clients since globalStart
	globalStart time.Time
	now         func() time.Time
}

type loginFailures struct {
	count int
	start time.Time
}

func newLoginLimiter(now func() time.Time) *loginLimiter {
	return &loginLimiter{entries: make(map[string]*loginFailures), now: now}
}

// attempt reserves one login attempt for ip, counted as a failure until
// succeeded takes it back. It reports false when ip, or all clients
// together, have no attempts left in the current window.
func (l *loginLimiter) attempt(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.globalStart) >= loginWindow {
		l.global, l.globalStart = 0, now
	}
	if l.global >= maxGlobalLoginFailures {
		return false
	}
	e, ok := l.entries[ip]
	if ok && now.Sub(e.start) >= loginWindow {
		delete(l.entries, ip)
		ok = false
	}
	switch {
	case ok:
		if e.count >= maxLoginFailures {
			return false
		}
		e.count++
	case len(l.entries) < maxTrackedIPs || l.pruneLocked(now):
		l.entries[ip] = &loginFailures{count: 1, start: now}
	default:
		// Map full of live entries (see maxTrackedIPs): this attempt
		// counts only against the global limit.
	}
	l.global++
	return true
}

// pruneLocked drops expired entries and reports whether there is room
// for another.
func (l *loginLimiter) pruneLocked(now time.Time) bool {
	for k, e := range l.entries {
		if now.Sub(e.start) >= loginWindow {
			delete(l.entries, k)
		}
	}
	return len(l.entries) < maxTrackedIPs
}

// succeeded clears ip's failures after a correct login and takes back
// the attempt reserved for it from the global count.
func (l *loginLimiter) succeeded(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, ip)
	if l.global > 0 {
		l.global--
	}
}
