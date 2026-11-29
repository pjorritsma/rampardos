package middleware

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func corsRequest(h http.Handler, method, origin string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/tile/x", nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestCORS(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	wildcard := CORS([]string{"*"})(ok)
	if got := corsRequest(wildcard, http.MethodGet, "https://a.example", nil).Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("wildcard: ACAO = %q", got)
	}

	list := CORS([]string{"https://a.example"})(ok)
	rec := corsRequest(list, http.MethodGet, "https://a.example", nil)
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://a.example" || rec.Header().Get("Vary") != "Origin" {
		t.Fatalf("listed origin: %v", rec.Header())
	}
	rec = corsRequest(list, http.MethodGet, "https://evil.example", nil)
	if rec.Header().Get("Access-Control-Allow-Origin") != "" || rec.Code != http.StatusOK {
		t.Fatalf("unlisted origin: %d %v", rec.Code, rec.Header())
	}
	if corsRequest(list, http.MethodGet, "", nil).Header().Get("Vary") != "Origin" {
		t.Fatal("a response without Origin must still vary on it")
	}

	pre := corsRequest(wildcard, http.MethodOptions, "https://a.example", map[string]string{
		"Access-Control-Request-Method":  "GET",
		"Access-Control-Request-Headers": "x-requested-with",
	})
	if pre.Code != http.StatusNoContent || pre.Header().Get("Access-Control-Allow-Headers") != "x-requested-with" ||
		pre.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("preflight: %d %v", pre.Code, pre.Header())
	}

	off := CORS(nil)(ok)
	if corsRequest(off, http.MethodGet, "https://a.example", nil).Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("disabled CORS set a header")
	}
}

func TestParseOrigins(t *testing.T) {
	cases := map[string][]string{
		"":                                      nil,
		"off":                                   nil,
		"None":                                  nil,
		"*":                                     {"*"},
		" https://a.example/ , http://b:8080 ,": {"https://a.example", "http://b:8080"},
	}
	for in, want := range cases {
		if got := ParseOrigins(in); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseOrigins(%q) = %v, want %v", in, got, want)
		}
	}
}
