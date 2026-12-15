package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// fakeIdP is a minimal OIDC provider: it logs everyone in at once, as the
// user with the claims of the test.
type fakeIdP struct {
	*httptest.Server
	key      *rsa.PrivateKey
	clientID string
	idClaims map[string]any // added to the ID token
	atClaims map[string]any // added to the access token
	nonce    string
}

func newFakeIdP(t *testing.T, clientID string) *fakeIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &fakeIdP{key: key, clientID: clientID}
	mux := http.NewServeMux()
	idp.Server = httptest.NewServer(mux)
	t.Cleanup(idp.Close)

	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                idp.URL,
			"authorization_endpoint":                idp.URL + "/auth",
			"token_endpoint":                        idp.URL + "/token",
			"jwks_uri":                              idp.URL + "/keys",
			"end_session_endpoint":                  idp.URL + "/logout",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("GET /auth", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge_method") != "S256" {
			http.Error(w, "PKCE required", http.StatusBadRequest)
			return
		}
		idp.nonce = q.Get("nonce")
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=c0de&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("code") != "c0de" || r.FormValue("code_verifier") == "" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": idp.sign(t, merge(map[string]any{"aud": "account", "azp": clientID}, idp.atClaims)),
			"token_type":   "Bearer",
			"expires_in":   300,
			"id_token":     idp.sign(t, merge(map[string]any{"aud": clientID, "nonce": idp.nonce, "preferred_username": "alice"}, idp.idClaims)),
		})
	})
	return idp
}

func (idp *fakeIdP) sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	claims = merge(map[string]any{"iss": idp.URL, "sub": "u1", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}, claims)
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: idp.key, KeyID: "k"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(claims)
	jws, err := s.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	out, err := jws.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func merge(a, b map[string]any) map[string]any {
	maps.Copy(a, b)
	return a
}

// newTaki serves a page behind the login under /taki.
func newTaki(t *testing.T, idp *fakeIdP, cfg Config) (*httptest.Server, *http.Client) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ui/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello " + UserOf(r.Context())))
	})
	mux.HandleFunc("GET /albums", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("[]")) })
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	outer := http.NewServeMux()
	srv := httptest.NewServer(outer)
	t.Cleanup(srv.Close)

	cfg.Issuer, cfg.ClientID, cfg.BasePath = idp.URL, idp.clientID, "/taki"
	cfg.RedirectURL = srv.URL + "/taki/auth/callback"
	cfg.SessionTTL = time.Hour
	cfg.Key = make([]byte, 32)
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	a.Register(mux)
	outer.Handle("/taki/", http.StripPrefix("/taki", a.Require(mux)))

	jar, _ := cookiejar.New(nil)
	return srv, &http.Client{Jar: jar}
}

func get(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

func TestLogin(t *testing.T) {
	tests := []struct {
		name     string
		cfg      Config
		idClaims map[string]any
		atClaims map[string]any
		want     int
	}{
		{name: "no role required", want: http.StatusOK},
		{
			name:     "realm role in access token",
			cfg:      Config{RequiredRole: "taki"},
			atClaims: map[string]any{"realm_access": map[string]any{"roles": []string{"offline_access", "taki"}}},
			want:     http.StatusOK,
		},
		{
			name:     "client role in ID token",
			cfg:      Config{RequiredRole: "user"},
			idClaims: map[string]any{"resource_access": map[string]any{"taki-client": map[string]any{"roles": []string{"user"}}}},
			want:     http.StatusOK,
		},
		{
			name:     "role of another client",
			cfg:      Config{RequiredRole: "user"},
			atClaims: map[string]any{"resource_access": map[string]any{"other": map[string]any{"roles": []string{"user"}}}},
			want:     http.StatusForbidden,
		},
		{
			name:     "role missing",
			cfg:      Config{RequiredRole: "taki"},
			atClaims: map[string]any{"realm_access": map[string]any{"roles": []string{"offline_access"}}},
			want:     http.StatusForbidden,
		},
		{
			name:     "custom claim",
			cfg:      Config{RequiredRole: "/music", RoleClaim: "groups"},
			idClaims: map[string]any{"groups": []string{"/music"}},
			want:     http.StatusOK,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			idp := newFakeIdP(t, "taki-client")
			idp.idClaims, idp.atClaims = tt.idClaims, tt.atClaims
			srv, c := newTaki(t, idp, tt.cfg)

			code, body := get(t, c, srv.URL+"/taki/ui/library?x=1")
			if code != tt.want {
				t.Fatalf("status %d, want %d: %s", code, tt.want, body)
			}
			if tt.want == http.StatusOK && body != "hello alice" {
				t.Errorf("body %q", body)
			}
			// Without a session, the API answers 401.
			if code, _ := get(t, c, srv.URL+"/taki/albums"); tt.want == http.StatusOK && code != http.StatusOK {
				t.Errorf("API with session: %d", code)
			} else if tt.want != http.StatusOK && code != http.StatusUnauthorized {
				t.Errorf("API without session: %d", code)
			}
		})
	}
}

func TestRequire(t *testing.T) {
	idp := newFakeIdP(t, "taki-client")
	srv, c := newTaki(t, idp, Config{})
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	resp, err := c.Get(srv.URL + "/taki/ui/log?page=2")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusFound || loc != "/taki/auth/login?next="+url.QueryEscape("/taki/ui/log?page=2") {
		t.Errorf("page: %d to %q", resp.StatusCode, loc)
	}

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/taki/ui/jobs", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Current-URL", srv.URL+"/taki/ui/library")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if hx := resp.Header.Get("HX-Redirect"); resp.StatusCode != http.StatusUnauthorized || hx != "/taki/auth/login?next="+url.QueryEscape("/taki/ui/library") {
		t.Errorf("htmx: %d to %q", resp.StatusCode, hx)
	}

	if code, _ := get(t, c, srv.URL+"/taki/healthz"); code != http.StatusOK {
		t.Errorf("healthz: %d", code)
	}

	// The login does not send the browser off to another site.
	var a Auth
	a.cfg.BasePath = "/taki"
	for _, next := range []string{"//evil.example/", "https://evil.example/", "/other/", "/taki\\..", "/takievil"} {
		if _, ok := a.safeNext(next); ok {
			t.Errorf("safeNext(%q) accepted", next)
		}
	}
	if _, ok := a.safeNext("/taki/ui/log?x=1"); !ok {
		t.Error("safeNext rejected a local path")
	}
}

func TestLogout(t *testing.T) {
	idp := newFakeIdP(t, "taki-client")
	srv, c := newTaki(t, idp, Config{})
	if code, _ := get(t, c, srv.URL+"/taki/ui/"); code != http.StatusOK {
		t.Fatalf("login: %d", code)
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Post(srv.URL+"/taki/auth/logout", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if !strings.HasPrefix(loc.String(), idp.URL+"/logout?") || loc.Query().Get("post_logout_redirect_uri") != srv.URL+"/taki/auth/logged-out" {
		t.Errorf("logout redirects to %s", loc)
	}
	if code, _ := get(t, c, srv.URL+"/taki/albums"); code != http.StatusUnauthorized {
		t.Errorf("after logout: %d", code)
	}
}

func TestSigner(t *testing.T) {
	s := signer{key: make([]byte, 32)}
	v := s.encode("session", session{Name: "alice"}, time.Hour)

	var got session
	if err := s.decode("session", v, &got); err != nil || got.Name != "alice" {
		t.Fatalf("decode: %v %+v", err, got)
	}
	if s.decode("login", v, &got) == nil {
		t.Error("a session cookie passed as a login cookie")
	}
	if s.decode("session", "x"+v, &got) == nil {
		t.Error("tampered cookie accepted")
	}
	if s.decode("session", s.encode("session", session{}, -time.Second), &got) == nil {
		t.Error("expired cookie accepted")
	}
	other := signer{key: []byte(strings.Repeat("k", 32))}
	if other.decode("session", v, &got) == nil {
		t.Error("cookie of another key accepted")
	}
}
