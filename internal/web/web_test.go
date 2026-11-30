package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/davidpshaw/TravelersReveille/internal/events"
	"github.com/davidpshaw/TravelersReveille/internal/icmp"
	"github.com/davidpshaw/TravelersReveille/internal/schedule"
	"github.com/davidpshaw/TravelersReveille/internal/store"
)

// newTestServer starts a Server on a temporary database.
//
// Parameters:
//   - t: the running test.
//   - password: the UI password, or "" for none.
//
// Returns:
//   - *httptest.Server: the running server.
func newTestServer(t *testing.T, password string) *httptest.Server {
	t.Helper()
	st, err := store.Open(store.Options{DataDir: t.TempDir(), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	pinger, _ := icmp.Open()
	hub := events.NewHub()
	srv, err := New(context.Background(), Deps{
		Store: st, Hub: hub, Pinger: pinger, Version: "test", Password: password,
		Scheduler: schedule.NewScheduler(st, nil, hub, slog.New(slog.DiscardHandler)),
		Log:       slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts
}

// noRedirect is an HTTP client that reports redirects instead of following them.
var noRedirect = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Timeout:       5 * time.Second,
}

// TestSecurityHeaders checks every response carries the strict CSP.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestSecurityHeaders(t *testing.T) {
	ts := newTestServer(t, "")
	for _, p := range []string{"/", "/settings", "/api/devices", "/static/app.css"} {
		res, err := noRedirect.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Errorf("%s: status %d", p, res.StatusCode)
		}
		if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe") {
			t.Errorf("%s: bad CSP %q", p, csp)
		}
	}
}

// TestPagesHaveNoInlineCode checks the HTML has no inline scripts, inline
// styles or external URLs, which the CSP would block anyway.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestPagesHaveNoInlineCode(t *testing.T) {
	ts := newTestServer(t, "")
	for _, p := range []string{"/", "/devices/1", "/schedules", "/settings"} {
		res, err := noRedirect.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		html := string(body)
		for _, bad := range []string{"<script>", "style=", " onclick", "http://", "https://"} {
			if strings.Contains(html, bad) {
				t.Errorf("%s contains %q", p, bad)
			}
		}
		if !strings.Contains(html, "?v=test") {
			t.Errorf("%s: asset links lack the version for cache busting", p)
		}
	}
}

// TestLogin checks that with a password set, pages redirect to the login
// form, the API answers 401, a wrong password is refused, and the right one
// sets a working cookie. A bearer token also works for scripts.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestLogin(t *testing.T) {
	ts := newTestServer(t, "s3cret")

	res, _ := noRedirect.Get(ts.URL + "/schedules")
	if res.StatusCode != http.StatusSeeOther || !strings.HasPrefix(res.Header.Get("Location"), "/login?next=/schedules") {
		t.Fatalf("want redirect to login, got %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	res, _ = noRedirect.Get(ts.URL + "/api/devices")
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("api without login: %d", res.StatusCode)
	}
	res, _ = noRedirect.Get(ts.URL + "/api/health")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("health should be public: %d", res.StatusCode)
	}

	res, _ = noRedirect.PostForm(ts.URL+"/login", url.Values{"password": {"nope"}})
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", res.StatusCode)
	}

	res, _ = noRedirect.PostForm(ts.URL+"/login", url.Values{"password": {"s3cret"}, "next": {"//evil.example"}})
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/" {
		t.Fatalf("login should redirect home, not off-site: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	var cookie *http.Cookie
	for _, c := range res.Cookies() {
		if c.Name == sessionCookie {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("bad cookie: %+v", cookie)
	}

	req, _ := http.NewRequest("GET", ts.URL+"/api/devices", nil)
	req.AddCookie(cookie)
	if res, _ := noRedirect.Do(req); res.StatusCode != http.StatusOK {
		t.Fatalf("api with cookie: %d", res.StatusCode)
	}
	req, _ = http.NewRequest("GET", ts.URL+"/api/devices", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "9999999999.deadbeef"})
	if res, _ := noRedirect.Do(req); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged cookie accepted: %d", res.StatusCode)
	}
	req, _ = http.NewRequest("GET", ts.URL+"/api/devices", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	if res, _ := noRedirect.Do(req); res.StatusCode != http.StatusOK {
		t.Fatalf("api with bearer token: %d", res.StatusCode)
	}
}

// TestCrossSiteRefused checks a state-changing request from another site is refused.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestCrossSiteRefused(t *testing.T) {
	ts := newTestServer(t, "")
	req, _ := http.NewRequest("POST", ts.URL+"/api/scan", nil)
	req.Header.Set("Origin", "http://evil.example")
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("want 403, got %d", res.StatusCode)
	}

	// A modern browser marks requests from other sites with Sec-Fetch-Site,
	// and that is refused even if the Origin header was hidden.
	req, _ = http.NewRequest("POST", ts.URL+"/api/scan", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Origin", "null")
	if res, _ := noRedirect.Do(req); res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site Sec-Fetch-Site: want 403, got %d", res.StatusCode)
	}
}

// TestLoginForm checks the login form works the ways browsers submit it:
// over HTTPS or localhost with "Sec-Fetch-Site: same-origin" (and possibly
// "Origin: null"), and over plain HTTP to a LAN address with only the
// page's own Origin.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestLoginForm(t *testing.T) {
	ts := newTestServer(t, "s3cret")
	cases := map[string]map[string]string{
		"https or localhost": {"Origin": "null", "Sec-Fetch-Site": "same-origin"},
		"plain http lan":     {"Origin": ts.URL},
	}
	for name, headers := range cases {
		form := url.Values{"password": {"s3cret"}, "next": {"/"}}
		req, _ := http.NewRequest("POST", ts.URL+"/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		res, err := noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != http.StatusSeeOther {
			t.Fatalf("%s: want 303 redirect after login, got %d", name, res.StatusCode)
		}
		found := false
		for _, c := range res.Cookies() {
			found = found || (c.Name == sessionCookie && c.Value != "")
		}
		if !found {
			t.Fatalf("%s: no session cookie set", name)
		}
	}
}

// TestReferrerPolicy checks pages send "Referrer-Policy: same-origin".
// With "no-referrer", Chromium browsers send "Origin: null" on form submits
// over plain HTTP, and the login form is refused as cross-site.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestReferrerPolicy(t *testing.T) {
	ts := newTestServer(t, "s3cret")
	res, err := noRedirect.Get(ts.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Header.Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("Referrer-Policy: want same-origin, got %q", got)
	}
}
