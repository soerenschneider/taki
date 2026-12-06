// Package auth puts an OpenID Connect login in front of taki. A browser
// that has no session is sent to the identity provider, and comes back
// with a signed session cookie; with a required role, only accounts that
// have it get one. There are no roles within taki: whoever logs in may do
// everything.
package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Config configures the login.
type Config struct {
	// Issuer is the provider's issuer URL, e.g.
	// https://sso.example.com/realms/home for a Keycloak realm.
	Issuer       string
	ClientID     string
	ClientSecret string // empty for a public client, which relies on PKCE
	// RedirectURL is taki's callback as the browser reaches it, e.g.
	// https://example.com/taki/auth/callback.
	RedirectURL string
	// Scopes are requested in addition to openid.
	Scopes []string
	// RequiredRole, when set, is a role an account must have to log in.
	RequiredRole string
	// RoleClaim is the dotted path of the claim listing the roles, e.g.
	// "groups". Empty looks in Keycloak's realm roles (realm_access.roles)
	// and the client's roles (resource_access.<clientID>.roles).
	RoleClaim string
	// SessionTTL is how long a login lasts.
	SessionTTL time.Duration
	// BasePath is the prefix taki is served under; empty at /.
	BasePath string
	// Key signs the cookies; at least 32 bytes.
	Key []byte
}

const (
	sessionCookie = "taki_session"
	loginCookie   = "taki_login"
	loginTTL      = 10 * time.Minute
)

// Auth handles the login and checks every request for a session.
type Auth struct {
	cfg    Config
	signer signer
	secure bool // cookies only over HTTPS, when the callback is HTTPS
	// postLogout is where the provider sends the browser after logging
	// out.
	postLogout string
	httpClient *http.Client

	mu sync.Mutex
	pr *provider // discovered on first use, so taki starts while the IdP is down
}

type provider struct {
	oauth      oauth2.Config
	idToken    *oidc.IDTokenVerifier
	access     *oidc.IDTokenVerifier
	endSession string
}

// New returns the login for cfg.
func New(cfg Config) (*Auth, error) {
	if len(cfg.Key) < 32 {
		return nil, errors.New("auth: the signing key must have at least 32 bytes")
	}
	u, err := url.Parse(cfg.RedirectURL)
	if err != nil {
		return nil, fmt.Errorf("auth: redirect URL: %w", err)
	}
	return &Auth{
		cfg:        cfg,
		signer:     signer{key: cfg.Key},
		secure:     u.Scheme == "https",
		postLogout: (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: cfg.BasePath + "/auth/logged-out"}).String(),
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}, nil
}

// Discover looks up the provider, so that a wrong issuer is reported at
// startup rather than at the first login. Failing is not fatal: the next
// login tries again.
func (a *Auth) Discover(ctx context.Context) {
	if _, err := a.provider(ctx); err != nil {
		log.Printf("auth: %v; retrying at the next login", err)
	}
}

func (a *Auth) provider(ctx context.Context) (*provider, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pr != nil {
		return a.pr, nil
	}
	ctx = oidc.ClientContext(ctx, a.httpClient)
	p, err := oidc.NewProvider(ctx, a.cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("discover OIDC provider %s: %w", a.cfg.Issuer, err)
	}
	var meta struct {
		EndSession string `json:"end_session_endpoint"`
	}
	_ = p.Claims(&meta)
	a.pr = &provider{
		oauth: oauth2.Config{
			ClientID:     a.cfg.ClientID,
			ClientSecret: a.cfg.ClientSecret,
			Endpoint:     p.Endpoint(),
			RedirectURL:  a.cfg.RedirectURL,
			Scopes:       append([]string{oidc.ScopeOpenID}, a.cfg.Scopes...),
		},
		idToken: p.Verifier(&oidc.Config{ClientID: a.cfg.ClientID}),
		// Keycloak puts the roles into the access token by default. Its
		// audience is not the client, so only the signature, issuer and
		// expiry are checked; it came straight from the token endpoint.
		access:     p.Verifier(&oidc.Config{SkipClientIDCheck: true}),
		endSession: meta.EndSession,
	}
	return a.pr, nil
}

// Register adds the login routes, all under /auth/, to mux.
func (a *Auth) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/login", a.login)
	mux.HandleFunc("GET /auth/callback", a.callback)
	mux.HandleFunc("POST /auth/logout", a.logout)
	mux.HandleFunc("GET /auth/logged-out", a.loggedOut)
}

// session is the content of the session cookie.
type session struct {
	Sub  string `json:"sub"`
	Name string `json:"name"`
}

// loginState is kept in a cookie between the redirect to the provider and
// the callback.
type loginState struct {
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
	Next     string `json:"next"`
}

type userKey struct{}

// UserOf returns the name of the logged-in user of ctx, or "" without a
// login.
func UserOf(ctx context.Context) string {
	s, _ := ctx.Value(userKey{}).(string)
	return s
}

// Require passes requests with a valid session on to next. Without one,
// pages redirect to the login, and API calls get 401. The login itself,
// health checks and static files need no session.
func (a *Auth) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/auth/") || strings.HasPrefix(p, "/ui/static/") || p == "/healthz" || p == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		var s session
		if c, err := r.Cookie(sessionCookie); err == nil && a.signer.decode("session", c.Value, &s) == nil {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, s.Name)))
			return
		}

		switch {
		case r.Header.Get("HX-Request") == "true":
			// htmx follows HX-Redirect with a full page load; a plain
			// redirect would swap the login page into the fragment.
			back := a.cfg.BasePath + "/ui/"
			if cur, err := url.Parse(r.Header.Get("HX-Current-URL")); err == nil {
				if n, ok := a.safeNext(cur.RequestURI()); ok {
					back = n
				}
			}
			w.Header().Set("HX-Redirect", a.loginURL(back))
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method == http.MethodGet && (p == "/" || strings.HasPrefix(p, "/ui/")):
			http.Redirect(w, r, a.loginURL(a.cfg.BasePath+r.URL.RequestURI()), http.StatusFound)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"login required"}` + "\n"))
		}
	})
}

func (a *Auth) loginURL(next string) string {
	return a.cfg.BasePath + "/auth/login?next=" + url.QueryEscape(next)
}

// safeNext reports whether next is a path of taki's to return to after
// the login, and not a link to another site.
func (a *Auth) safeNext(next string) (string, bool) {
	if !strings.HasPrefix(next, a.cfg.BasePath+"/") || strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\\\r\n") {
		return "", false
	}
	return next, true
}

func (a *Auth) login(w http.ResponseWriter, r *http.Request) {
	next, ok := a.safeNext(r.URL.Query().Get("next"))
	if !ok {
		next = a.cfg.BasePath + "/ui/"
	}
	pr, err := a.provider(r.Context())
	if err != nil {
		log.Printf("auth: %v", err)
		a.page(w, http.StatusBadGateway, "Login unavailable", "The identity provider cannot be reached. Try again later.", false)
		return
	}
	st := loginState{State: random(), Nonce: random(), Verifier: oauth2.GenerateVerifier(), Next: next}
	a.setCookie(w, loginCookie, a.signer.encode("login", st, loginTTL), a.cfg.BasePath+"/auth/", loginTTL)
	http.Redirect(w, r, pr.oauth.AuthCodeURL(st.State, oidc.Nonce(st.Nonce), oauth2.S256ChallengeOption(st.Verifier)), http.StatusFound)
}

func (a *Auth) callback(w http.ResponseWriter, r *http.Request) {
	var st loginState
	c, err := r.Cookie(loginCookie)
	if err != nil || a.signer.decode("login", c.Value, &st) != nil {
		// E.g. the login took longer than loginTTL: start over.
		http.Redirect(w, r, a.loginURL(a.cfg.BasePath+"/ui/"), http.StatusFound)
		return
	}
	a.setCookie(w, loginCookie, "", a.cfg.BasePath+"/auth/", -1)
	q := r.URL.Query()
	if q.Get("state") != st.State {
		a.page(w, http.StatusBadRequest, "Login failed", "The login request does not match. Try again.", false)
		return
	}
	if e := q.Get("error"); e != "" {
		log.Printf("auth: provider returned %s: %s", e, q.Get("error_description"))
		a.page(w, http.StatusForbidden, "Login failed", "The identity provider refused the login: "+e+".", false)
		return
	}

	pr, err := a.provider(r.Context())
	if err != nil {
		log.Printf("auth: %v", err)
		a.page(w, http.StatusBadGateway, "Login unavailable", "The identity provider cannot be reached. Try again later.", false)
		return
	}
	ctx := oidc.ClientContext(r.Context(), a.httpClient)
	tok, err := pr.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil {
		log.Printf("auth: exchange code: %v", err)
		a.page(w, http.StatusBadGateway, "Login failed", "The login could not be completed. Try again.", false)
		return
	}
	raw, _ := tok.Extra("id_token").(string)
	idTok, err := pr.idToken.Verify(ctx, raw)
	if err != nil || idTok.Nonce != st.Nonce {
		log.Printf("auth: invalid ID token: %v", err)
		a.page(w, http.StatusBadGateway, "Login failed", "The identity provider sent an invalid token.", false)
		return
	}
	var claims map[string]any
	if err := idTok.Claims(&claims); err != nil {
		log.Printf("auth: ID token claims: %v", err)
		a.page(w, http.StatusBadGateway, "Login failed", "The identity provider sent an invalid token.", false)
		return
	}
	name := userName(claims)

	if want := a.cfg.RequiredRole; want != "" {
		roles := a.roles(claims)
		// Not every provider issues JWT access tokens; one that does not
		// verify simply adds no roles.
		if at, err := pr.access.Verify(ctx, tok.AccessToken); err == nil {
			var atClaims map[string]any
			if at.Claims(&atClaims) == nil {
				roles = append(roles, a.roles(atClaims)...)
			}
		}
		if !slices.Contains(roles, want) {
			log.Printf("auth: %s lacks the role %q; login refused", name, want)
			a.page(w, http.StatusForbidden, "Access denied", "The account "+name+" does not have the role needed for taki.", true)
			return
		}
	}

	a.setCookie(w, sessionCookie, a.signer.encode("session", session{Sub: idTok.Subject, Name: name}, a.cfg.SessionTTL), a.cookiePath(), a.cfg.SessionTTL)
	log.Printf("auth: %s logged in", name)
	http.Redirect(w, r, st.Next, http.StatusFound)
}

// logout ends the session, and the one at the provider, which would log
// the browser straight back in otherwise.
func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	a.setCookie(w, sessionCookie, "", a.cookiePath(), -1)
	pr, err := a.provider(r.Context())
	if err != nil || pr.endSession == "" {
		http.Redirect(w, r, a.cfg.BasePath+"/auth/logged-out", http.StatusSeeOther)
		return
	}
	u, err := url.Parse(pr.endSession)
	if err != nil {
		http.Redirect(w, r, a.cfg.BasePath+"/auth/logged-out", http.StatusSeeOther)
		return
	}
	q := u.Query()
	q.Set("client_id", a.cfg.ClientID)
	q.Set("post_logout_redirect_uri", a.postLogout)
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

func (a *Auth) loggedOut(w http.ResponseWriter, _ *http.Request) {
	a.page(w, http.StatusOK, "Logged out", "You are logged out of taki.", false)
}

// roles returns the roles claims grant.
func (a *Auth) roles(claims map[string]any) []string {
	if a.cfg.RoleClaim != "" {
		return stringsAt(claims, strings.Split(a.cfg.RoleClaim, ".")...)
	}
	return append(stringsAt(claims, "realm_access", "roles"), stringsAt(claims, "resource_access", a.cfg.ClientID, "roles")...)
}

// stringsAt returns the strings of the claim at path: a list of strings,
// or a single string.
func stringsAt(claims map[string]any, path ...string) []string {
	var v any = claims
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func userName(claims map[string]any) string {
	for _, k := range []string{"preferred_username", "email", "name", "sub"} {
		if s, ok := claims[k].(string); ok && s != "" {
			return s
		}
	}
	return "unknown"
}

func (a *Auth) cookiePath() string {
	return a.cfg.BasePath + "/"
}

// setCookie sets a cookie, or deletes it when ttl is negative.
func (a *Auth) setCookie(w http.ResponseWriter, name, value, path string, ttl time.Duration) {
	c := &http.Cookie{
		Name: name, Value: value, Path: path,
		HttpOnly: true, Secure: a.secure,
		// Lax, as the callback is a navigation from the provider's site,
		// which must bring the login cookie along.
		SameSite: http.SameSiteLaxMode,
	}
	if ttl < 0 {
		c.MaxAge = -1
	} else {
		c.MaxAge = int(ttl.Seconds())
	}
	http.SetCookie(w, c)
}

// page writes a minimal page; the UI's templates are not available here.
func (a *Auth) page(w http.ResponseWriter, status int, title, msg string, logout bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	action := `<p><a href="` + html.EscapeString(a.loginURL(a.cfg.BasePath+"/ui/")) + `">Log in</a></p>`
	if logout {
		action = `<form method="post" action="` + html.EscapeString(a.cfg.BasePath+"/auth/logout") + `"><button>Log in as someone else</button></form>`
	}
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>%[1]s · taki</title>
<link rel="stylesheet" href="%[3]s/ui/static/style.css"></head>
<body><main><h1>%[1]s</h1><p>%[2]s</p>%[4]s</main></body></html>
`, html.EscapeString(title), html.EscapeString(msg), html.EscapeString(a.cfg.BasePath), action)
}

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
