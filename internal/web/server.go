// Package web serves reveille's user interface and JSON API.
//
// The UI is plain HTML, CSS and JavaScript embedded in the binary, with no
// external libraries, CDNs or web fonts. Every response carries a strict
// Content-Security-Policy that allows scripts and styles only from this
// server's own files: no inline code, no eval.
package web

import (
	"context"
	"embed"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/davidpshaw/TravelersReveille/internal/discovery"
	"github.com/davidpshaw/TravelersReveille/internal/events"
	"github.com/davidpshaw/TravelersReveille/internal/icmp"
	"github.com/davidpshaw/TravelersReveille/internal/netinfo"
	"github.com/davidpshaw/TravelersReveille/internal/schedule"
	"github.com/davidpshaw/TravelersReveille/internal/store"
	"github.com/davidpshaw/TravelersReveille/internal/wol"
)

// staticFiles holds the CSS, JavaScript and icon; templateFiles the pages.
//
//go:embed static
var staticFiles embed.FS

//go:embed templates
var templateFiles embed.FS

// contentSecurityPolicy allows only this server's own files: no inline
// scripts or styles, no other sites, no framing.
const contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; " +
	"connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// Deps are the parts of the app the web server talks to.
type Deps struct {
	Store     *store.Store
	Scanner   *discovery.Scanner
	Waker     *wol.Waker
	Scheduler *schedule.Scheduler
	Hub       *events.Hub
	Pinger    *icmp.Pinger
	Ifaces    []netinfo.Interface
	OUICount  int
	Version   string
	Password  string // "" disables login
	Log       *slog.Logger
}

// Server handles every HTTP request.
type Server struct {
	Deps
	secret []byte // signs login cookies
	pages  map[string]*template.Template
	mux    *http.ServeMux
}

// New builds the server: parses the page templates, loads the cookie
// signing secret and registers every route.
//
// Parameters:
//   - ctx: cancels loading the secret.
//   - d: the app parts the handlers use.
//
// Returns:
//   - *Server: ready to serve.
//   - error: non-nil if a template is broken or the secret can't be loaded.
func New(ctx context.Context, d Deps) (*Server, error) {
	s := &Server{Deps: d, pages: map[string]*template.Template{}, mux: http.NewServeMux()}
	if d.Password != "" {
		secret, err := d.Store.SessionSecret(ctx)
		if err != nil {
			return nil, err
		}
		s.secret = secret
	}
	for _, page := range []string{"devices", "device", "schedules", "settings", "login"} {
		t, err := template.ParseFS(templateFiles, "templates/base.html", "templates/"+page+".html")
		if err != nil {
			return nil, err
		}
		s.pages[page] = t
	}
	s.routes()
	return s, nil
}

// routes registers every URL the server answers.
//
// Parameters: none.
//
// Returns: nothing.
func (s *Server) routes() {
	static, _ := fs.Sub(staticFiles, "static")
	s.mux.Handle("GET /static/", http.StripPrefix("/static/", staticHandler(http.FileServerFS(static))))

	s.mux.HandleFunc("GET /{$}", s.page("devices", "Devices"))
	s.mux.HandleFunc("GET /devices/{id}", s.page("device", "Device"))
	s.mux.HandleFunc("GET /schedules", s.page("schedules", "Schedules"))
	s.mux.HandleFunc("GET /settings", s.page("settings", "Settings"))
	s.mux.HandleFunc("GET /login", s.loginPage)
	s.mux.HandleFunc("POST /login", s.login)
	s.mux.HandleFunc("POST /logout", s.logout)

	s.mux.HandleFunc("GET /api/health", s.health)
	s.mux.HandleFunc("GET /api/events", s.events)
	s.mux.HandleFunc("GET /api/devices", s.listDevices)
	s.mux.HandleFunc("GET /api/devices/{id}", s.getDevice)
	s.mux.HandleFunc("PATCH /api/devices/{id}", s.updateDevice)
	s.mux.HandleFunc("DELETE /api/devices/{id}", s.deleteDevice)
	s.mux.HandleFunc("POST /api/devices/{id}/wake", s.wakeDevice)
	s.mux.HandleFunc("GET /api/devices/{id}/wakes", s.deviceWakes)
	s.mux.HandleFunc("POST /api/wake", s.wakeMAC)
	s.mux.HandleFunc("GET /api/wakes", s.allWakes)
	s.mux.HandleFunc("GET /api/schedules", s.listSchedules)
	s.mux.HandleFunc("POST /api/schedules", s.createSchedule)
	s.mux.HandleFunc("PATCH /api/schedules/{id}", s.updateSchedule)
	s.mux.HandleFunc("DELETE /api/schedules/{id}", s.deleteSchedule)
	s.mux.HandleFunc("GET /api/cron/preview", s.cronPreview)
	s.mux.HandleFunc("POST /api/scan", s.startScan)
	s.mux.HandleFunc("GET /api/scan", s.scanStatus)
	s.mux.HandleFunc("GET /api/subnets", s.listSubnets)
	s.mux.HandleFunc("GET /api/settings", s.getSettings)
	s.mux.HandleFunc("PATCH /api/settings", s.updateSettings)
	s.mux.HandleFunc("GET /api/info", s.info)
}

// ServeHTTP adds security headers, checks login, and passes the request on.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	// "same-origin", not "no-referrer": with no-referrer, Chromium browsers
	// send "Origin: null" on form submits, which sameOrigin must refuse.
	// Other sites still get no referrer.
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Frame-Options", "DENY")

	if !s.sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross-site request refused")
		return
	}
	if !s.authorized(r) && !publicPath(r.URL.Path) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusUnauthorized, "login required")
			return
		}
		http.Redirect(w, r, "/login?next="+safeNext(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}
	s.mux.ServeHTTP(w, r)
}

// sameOrigin refuses state-changing requests sent by other websites.
//
// Browsers send a Sec-Fetch-Site header saying where a request came from:
// "same-origin" (one of our own pages), "none" (the user typed the address
// or used a bookmark), or "same-site"/"cross-site" (another site). When it
// is present it decides. Browsers only send it to HTTPS and localhost
// addresses, though, so a plain-HTTP LAN address like http://192.168.1.5
// never gets it.
//
// Without it, the Origin header decides: browsers send it on POST, PATCH
// and DELETE requests, and if it names a different host the request is
// refused. "Origin: null" (an origin the browser chose to hide) is refused
// too. Pages send "Referrer-Policy: same-origin" so that the app's own forms
// carry their real Origin. Tools like curl send neither header and are
// allowed (the login password or API token still applies to them).
//
// Parameters:
//   - r: the request.
//
// Returns:
//   - bool: false only for a cross-site state-changing request.
func (s *Server) sameOrigin(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return true
	case "":
		// Not sent: fall through to the Origin check below.
	default:
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // not a browser, or a same-origin request from an older one
	}
	o := strings.TrimPrefix(strings.TrimPrefix(origin, "http://"), "https://")
	return o == r.Host
}

// publicPath lists the URLs that work without logging in.
//
// Parameters:
//   - p: the request path.
//
// Returns:
//   - bool: true for the login page, static files and the health check.
func publicPath(p string) bool {
	return p == "/login" || p == "/api/health" || strings.HasPrefix(p, "/static/")
}

// staticHandler serves static files with a long cache lifetime. Every page
// links them with "?v=<version>", so a new release changes the URL and the
// browser fetches the new file instead of using a stale copy.
//
// Parameters:
//   - next: the file server.
//
// Returns:
//   - http.Handler: the file server with caching headers added.
func staticHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		next.ServeHTTP(w, r)
	})
}

// pageData is what every page template receives.
type pageData struct {
	Title       string
	Page        string
	Version     string
	AuthEnabled bool
	DeviceID    string
	Error       string
	Next        string
}

// page returns a handler that renders one page template.
//
// Parameters:
//   - name: the template name, e.g. "devices".
//   - title: the browser-tab title.
//
// Returns:
//   - http.HandlerFunc: the handler.
func (s *Server) page(name, title string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.render(w, http.StatusOK, name, pageData{Title: title, DeviceID: r.PathValue("id")})
	}
}

// render executes a page template with the common fields filled in.
//
// Parameters:
//   - w: the response writer.
//   - status: the HTTP status code.
//   - name: the template name.
//   - d: the page data; Page, Version and AuthEnabled are set here.
//
// Returns: nothing.
func (s *Server) render(w http.ResponseWriter, status int, name string, d pageData) {
	d.Page, d.Version, d.AuthEnabled = name, s.Version, s.Password != ""
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(status)
	if err := s.pages[name].ExecuteTemplate(w, "base", d); err != nil {
		s.Log.Error("rendering page failed", "page", name, "err", err)
	}
}

// NewHTTPServer wraps the handler in an http.Server with sensible timeouts.
// There is no overall read or write timeout, because the live-update stream
// stays open; request bodies are capped in size instead.
//
// Parameters:
//   - addr: the listen address, e.g. ":8085".
//   - h: the handler.
//
// Returns:
//   - *http.Server: ready for ListenAndServe.
func NewHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}
