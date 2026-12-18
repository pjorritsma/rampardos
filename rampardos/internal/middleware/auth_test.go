package middleware

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func newTestAuth(t *testing.T) (*AdminAuth, *fakeClock, *LoginPageData) {
	t.Helper()
	clock := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	var last LoginPageData
	a := NewAdminAuth(AdminAuthConfig{
		Username:   "admin",
		Password:   "secret",
		SessionTTL: time.Hour,
		RenderLogin: func(w http.ResponseWriter, status int, data LoginPageData) {
			last = data
			w.WriteHeader(status)
		},
	})
	a.now = clock.now
	return a, clock, &last
}

var okHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusTeapot)
})

func loginRequest(user, pass, next, ip string) *http.Request {
	form := url.Values{"username": {user}, "password": {pass}, "next": {next}}
	r := httptest.NewRequest(http.MethodPost, LoginPath, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr = ip + ":1234"
	return r
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	t.Fatal("no session cookie set")
	return nil
}

func TestUnauthenticatedPageRedirectsToLogin(t *testing.T) {
	a, _, _ := newTestAuth(t)
	rec := httptest.NewRecorder()
	a.Middleware(okHandler).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/styles?x=1", nil))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	want := LoginPath + "?next=" + url.QueryEscape("/admin/styles?x=1")
	if got := rec.Header().Get("Location"); got != want {
		t.Fatalf("Location = %q, want %q", got, want)
	}
}

func TestUnauthenticatedAPIGets401WithoutBrowserDialog(t *testing.T) {
	a, _, _ := newTestAuth(t)
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/admin/api/settings/debug", nil),
		httptest.NewRequest(http.MethodPost, "/admin/api/cache/drop/Tile", nil),
	} {
		rec := httptest.NewRecorder()
		a.Middleware(okHandler).ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s: status = %d, want 401", r.Method, r.URL.Path, rec.Code)
		}
		if rec.Header().Get("WWW-Authenticate") != "" {
			t.Fatalf("%s %s: WWW-Authenticate set; browsers would show their own dialog", r.Method, r.URL.Path)
		}
	}
}

func TestLoginSessionAndLogout(t *testing.T) {
	a, _, _ := newTestAuth(t)

	rec := httptest.NewRecorder()
	a.Login(rec, loginRequest("admin", "secret", "/admin/fonts", "10.0.0.1"))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/fonts" {
		t.Fatalf("login: status %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
	c := sessionCookie(t, rec)
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/admin" {
		t.Fatalf("cookie attributes: %+v", c)
	}

	req := httptest.NewRequest(http.MethodGet, "/admin/stats", nil)
	req.AddCookie(c)
	rec = httptest.NewRecorder()
	a.Middleware(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusTeapot {
		t.Fatalf("with session: status = %d, want handler", rec.Code)
	}

	out := httptest.NewRequest(http.MethodPost, "/admin/logout", nil)
	out.AddCookie(c)
	a.Logout(httptest.NewRecorder(), out)

	rec = httptest.NewRecorder()
	a.Middleware(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("after logout: status = %d, want redirect to login", rec.Code)
	}
}

func TestSessionExpires(t *testing.T) {
	a, clock, _ := newTestAuth(t)
	rec := httptest.NewRecorder()
	a.Login(rec, loginRequest("admin", "secret", "", "10.0.0.1"))
	c := sessionCookie(t, rec)

	clock.t = clock.t.Add(time.Hour)
	req := httptest.NewRequest(http.MethodGet, "/admin/stats", nil)
	req.AddCookie(c)
	rec = httptest.NewRecorder()
	a.Middleware(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expired session: status = %d, want redirect", rec.Code)
	}
}

func TestBasicAuthStillWorksForScripts(t *testing.T) {
	a, _, _ := newTestAuth(t)

	req := httptest.NewRequest(http.MethodPost, "/admin/api/datasets/reload-tileserver", nil)
	req.SetBasicAuth("admin", "secret")
	rec := httptest.NewRecorder()
	a.Middleware(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusTeapot {
		t.Fatalf("valid basic: status = %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/admin/api/datasets/reload-tileserver", nil)
	req.SetBasicAuth("admin", "wrong")
	rec = httptest.NewRecorder()
	a.Middleware(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid basic: status = %d, want 401", rec.Code)
	}
}

func TestFailedLoginsAreRateLimited(t *testing.T) {
	a, clock, last := newTestAuth(t)

	for i := 0; i < maxLoginFailures; i++ {
		rec := httptest.NewRecorder()
		a.Login(rec, loginRequest("admin", "nope", "", "10.0.0.2"))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want 401", i, rec.Code)
		}
	}

	// The right password is refused too while the IP is locked out.
	rec := httptest.NewRecorder()
	a.Login(rec, loginRequest("admin", "secret", "", "10.0.0.2"))
	if rec.Code != http.StatusTooManyRequests || last.Error == "" {
		t.Fatalf("locked: status = %d, error %q", rec.Code, last.Error)
	}

	// Basic auth shares the limit.
	req := httptest.NewRequest(http.MethodGet, "/admin/api/settings/debug", nil)
	req.RemoteAddr = "10.0.0.2:1"
	req.SetBasicAuth("admin", "secret")
	rec = httptest.NewRecorder()
	a.Middleware(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("basic while locked: status = %d, want 429", rec.Code)
	}

	// Another IP is unaffected.
	rec = httptest.NewRecorder()
	a.Login(rec, loginRequest("admin", "secret", "", "10.0.0.3"))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("other ip: status = %d", rec.Code)
	}

	// The window ends.
	clock.t = clock.t.Add(loginWindow)
	rec = httptest.NewRecorder()
	a.Login(rec, loginRequest("admin", "secret", "", "10.0.0.2"))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("after window: status = %d", rec.Code)
	}
}

// An IPv6 client holds a whole /64, so its failures are counted on the
// prefix: counted per address, every guess came from a fresh one and
// only the global limit, which locks everyone out, held it back.
func TestLoginLimitCountsAnIPv6PrefixAsOneClient(t *testing.T) {
	a, _, _ := newTestAuth(t)
	login := func(pass, addr string) int {
		r := loginRequest("admin", pass, "", "192.0.2.1")
		r.RemoteAddr = "[" + addr + "]:1234"
		rec := httptest.NewRecorder()
		a.Login(rec, r)
		return rec.Code
	}

	for i := 0; i < maxLoginFailures; i++ {
		if code := login("nope", fmt.Sprintf("2001:db8:1:2::%x", i+1)); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want 401", i, code)
		}
	}
	// A fresh address in the same /64 is the same client: locked out,
	// even with the right password.
	if code := login("secret", "2001:db8:1:2:ffff::1"); code != http.StatusTooManyRequests {
		t.Fatalf("same /64, new address: status = %d, want 429", code)
	}
	// Basic auth shares the count.
	req := httptest.NewRequest(http.MethodGet, "/admin/api/settings/debug", nil)
	req.RemoteAddr = "[2001:db8:1:2::abcd]:1"
	req.SetBasicAuth("admin", "secret")
	rec := httptest.NewRecorder()
	a.Middleware(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("basic from the same /64: status = %d, want 429", rec.Code)
	}
	// The neighbouring /64 is somebody else.
	if code := login("secret", "2001:db8:1:3::1"); code != http.StatusSeeOther {
		t.Fatalf("other /64: status = %d, want 303", code)
	}
}

// Parallel guesses from one IP must not all pass the limit check before
// any failure is counted: at most maxLoginFailures passwords are checked.
func TestParallelFailedLoginsShareTheLimit(t *testing.T) {
	// Not newTestAuth: its renderer records the last page in a shared
	// variable, a data race under parallel logins.
	a := NewAdminAuth(AdminAuthConfig{
		Username:    "admin",
		Password:    "secret",
		SessionTTL:  time.Hour,
		RenderLogin: func(w http.ResponseWriter, status int, _ LoginPageData) { w.WriteHeader(status) },
	})
	const n = 200
	var wg sync.WaitGroup
	var checked, limited atomic.Int32
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rec := httptest.NewRecorder()
			a.Login(rec, loginRequest("admin", "nope", "", "10.0.0.9"))
			switch rec.Code {
			case http.StatusUnauthorized:
				checked.Add(1)
			case http.StatusTooManyRequests:
				limited.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if checked.Load() != maxLoginFailures || limited.Load() != n-maxLoginFailures {
		t.Fatalf("%d guesses checked, %d limited; want %d checked", checked.Load(), limited.Load(), maxLoginFailures)
	}
}

// A client forging X-Forwarded-For gets a fresh IP per guess; the global
// limit bounds guessing anyway.
func TestGlobalLoginLimitBoundsForgedIPs(t *testing.T) {
	a, clock, _ := newTestAuth(t)
	for i := 0; i < maxGlobalLoginFailures; i++ {
		rec := httptest.NewRecorder()
		a.Login(rec, loginRequest("admin", "nope", "", fmt.Sprintf("10.1.%d.%d", i/256, i%256)))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("guess %d: status = %d, want 401", i, rec.Code)
		}
	}

	rec := httptest.NewRecorder()
	a.Login(rec, loginRequest("admin", "secret", "", "10.2.0.1"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("fresh IP after the global limit: status = %d, want 429", rec.Code)
	}

	clock.t = clock.t.Add(loginWindow)
	rec = httptest.NewRecorder()
	a.Login(rec, loginRequest("admin", "secret", "", "10.2.0.1"))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("after the window: status = %d", rec.Code)
	}
}

// A correct login takes its reserved attempt back from the global count,
// so successful logins never use up the global limit.
func TestSuccessfulLoginsDoNotSpendTheGlobalLimit(t *testing.T) {
	a, _, _ := newTestAuth(t)
	for i := 0; i < maxGlobalLoginFailures+10; i++ {
		rec := httptest.NewRecorder()
		a.Login(rec, loginRequest("admin", "secret", "", "10.3.0.1"))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("login %d: status = %d", i, rec.Code)
		}
	}
}

func TestDisabledWithoutCredentials(t *testing.T) {
	a := NewAdminAuth(AdminAuthConfig{Username: "admin"})
	rec := httptest.NewRecorder()
	a.Middleware(okHandler).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/stats", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}

	// Empty credentials must never match.
	req := httptest.NewRequest(http.MethodGet, "/admin/stats", nil)
	req.SetBasicAuth("admin", "")
	rec = httptest.NewRecorder()
	a.Middleware(okHandler).ServeHTTP(rec, req)
	if rec.Code == http.StatusTeapot {
		t.Fatal("disabled dashboard let a request through")
	}
}

func TestSafeNext(t *testing.T) {
	cases := map[string]string{
		"":                         defaultAfterLogin,
		"/admin/fonts":             "/admin/fonts",
		"/admin/styles?x=1":        "/admin/styles?x=1",
		"/admin":                   "/admin",
		"//evil.example/admin":     defaultAfterLogin,
		"https://evil.example/":    defaultAfterLogin,
		"/administrator":           defaultAfterLogin,
		"/admin/login":             defaultAfterLogin,
		"/admin/api/cache/drop/x":  defaultAfterLogin,
		"/admin\\@evil.example":    defaultAfterLogin,
		"/staticmap":               defaultAfterLogin,
		"/admin/x\r\nSet-Cookie:a": defaultAfterLogin,
	}
	for in, want := range cases {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

// The admin router mounts AdminAuth behind http.CrossOriginProtection.
// This pins the property the dashboard relies on: a cross-site form
// post carrying a valid session is refused before it reaches a handler.
func TestCrossSitePostIsRejected(t *testing.T) {
	a, _, _ := newTestAuth(t)
	rec := httptest.NewRecorder()
	a.Login(rec, loginRequest("admin", "secret", "", "10.0.0.1"))
	c := sessionCookie(t, rec)

	h := http.NewCrossOriginProtection().Handler(a.Middleware(okHandler))

	cross := httptest.NewRequest(http.MethodPost, "http://maps.local/admin/api/cache/drop/Tile", nil)
	cross.AddCookie(c)
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, cross)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site post: status = %d, want 403", rec.Code)
	}

	same := httptest.NewRequest(http.MethodPost, "http://maps.local/admin/api/cache/drop/Tile", nil)
	same.AddCookie(c)
	same.Header.Set("Sec-Fetch-Site", "same-origin")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, same)
	if rec.Code != http.StatusTeapot {
		t.Fatalf("same-origin post: status = %d, want handler", rec.Code)
	}
}

// The cookie's Secure flag depended on X-Forwarded-Proto alone: behind a
// proxy that does not send it, an HTTPS site handed out a session cookie
// a plain-HTTP request would carry. The Origin of the login POST says
// the same thing, and comes from the browser.
func TestSessionCookieIsSecureWhenTheBrowserIsOnHTTPS(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header map[string]string
		want   bool
	}{
		{"no hint", nil, false},
		{"proxy says https", map[string]string{"X-Forwarded-Proto": "https"}, true},
		{"chain of proxies", map[string]string{"X-Forwarded-Proto": "https, http"}, true},
		{"proxy says http", map[string]string{"X-Forwarded-Proto": "http"}, false},
		{"browser on https, proxy silent", map[string]string{"Origin": "https://maps.example.com"}, true},
		{"browser on http", map[string]string{"Origin": "http://192.168.1.10:9000"}, false},
		{"unusable origin", map[string]string{"Origin": "null"}, false},
	} {
		a, _, _ := newTestAuth(t)
		r := loginRequest("admin", "secret", "", "10.0.0.2")
		for k, v := range tc.header {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		a.Login(rec, r)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: login status = %d, want 303", tc.name, rec.Code)
		}
		if got := sessionCookie(t, rec).Secure; got != tc.want {
			t.Errorf("%s: Secure = %v, want %v", tc.name, got, tc.want)
		}
	}
}
