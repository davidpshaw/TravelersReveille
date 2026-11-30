package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// sessionCookie is the login cookie's name.
const sessionCookie = "reveille_session"

// sessionLifetime is how long a login lasts.
const sessionLifetime = 30 * 24 * time.Hour

// authorized reports whether a request may use the UI and API.
//
// With no password set, everything is allowed. Otherwise the request needs
// a valid login cookie, or the password as a bearer token
// ("Authorization: Bearer <password>") for scripts and Home Assistant.
//
// Parameters:
//   - r: the request.
//
// Returns:
//   - bool: true if the request is allowed.
func (s *Server) authorized(r *http.Request) bool {
	if s.Password == "" {
		return true
	}
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return s.checkPassword(token)
	}
	c, err := r.Cookie(sessionCookie)
	return err == nil && s.validSession(c.Value)
}

// checkPassword compares a password in constant time, so the comparison's
// speed reveals nothing about how much of it was right.
//
// Parameters:
//   - given: the password to check.
//
// Returns:
//   - bool: true if it matches.
func (s *Server) checkPassword(given string) bool {
	a := sha256.Sum256([]byte(given))
	b := sha256.Sum256([]byte(s.Password))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// signSession makes a cookie value that expires at exp: the expiry time
// plus an HMAC signature, so it can't be forged or extended.
//
// Parameters:
//   - exp: when the session ends.
//
// Returns:
//   - string: "<unix expiry>.<hex signature>".
func (s *Server) signSession(exp time.Time) string {
	v := strconv.FormatInt(exp.Unix(), 10)
	return v + "." + hex.EncodeToString(s.mac(v))
}

// mac computes the HMAC-SHA256 of v with the session secret.
//
// Parameters:
//   - v: the text to sign.
//
// Returns:
//   - []byte: the 32-byte signature.
func (s *Server) mac(v string) []byte {
	m := hmac.New(sha256.New, s.secret)
	m.Write([]byte(v))
	return m.Sum(nil)
}

// validSession checks a cookie value's signature and expiry.
//
// Parameters:
//   - v: the cookie value.
//
// Returns:
//   - bool: true if it was signed by this server and hasn't expired.
func (s *Server) validSession(v string) bool {
	exp, sig, ok := strings.Cut(v, ".")
	if !ok {
		return false
	}
	got, err := hex.DecodeString(sig)
	if err != nil || !hmac.Equal(got, s.mac(exp)) {
		return false
	}
	t, err := strconv.ParseInt(exp, 10, 64)
	return err == nil && time.Now().Unix() < t
}

// safeNext keeps a post-login redirect on this site, so the login page can't
// be used to bounce people to another website.
//
// Parameters:
//   - next: the requested path.
//
// Returns:
//   - string: next if it is a local path, otherwise "/".
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	return next
}

// loginPage shows the login form (or goes home if no password is set).
//
// Parameters:
//   - w: the response writer.
//   - r: the request; ?next= is where to go after logging in.
//
// Returns: nothing.
func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if s.Password == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.render(w, http.StatusOK, "login", pageData{Title: "Log in", Next: safeNext(r.URL.Query().Get("next"))})
}

// login checks the submitted password and sets the session cookie.
// A wrong password waits half a second before answering, to slow guessing.
//
// Parameters:
//   - w: the response writer.
//   - r: the form post, with "password" and "next" fields.
//
// Returns: nothing.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.Password == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	next := safeNext(r.PostFormValue("next"))
	if !s.checkPassword(r.PostFormValue("password")) {
		time.Sleep(500 * time.Millisecond)
		s.render(w, http.StatusUnauthorized, "login", pageData{Title: "Log in", Error: "Wrong password.", Next: next})
		return
	}
	exp := time.Now().Add(sessionLifetime)
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: s.signSession(exp), Path: "/", Expires: exp,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil,
	})
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// logout clears the session cookie.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
