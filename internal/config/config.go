// Package config loads the taki configuration file.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	// Listen is the HTTP listen address.
	Listen string `yaml:"listen"`
	// BasePath serves taki under a path prefix, e.g. "/taki" behind a
	// reverse proxy that forwards /taki/ unchanged. Empty serves it at /.
	BasePath string `yaml:"basePath"`
	// DownloadDir is where godeez stores albums, one directory per album.
	DownloadDir string `yaml:"downloadDir"`
	// LibraryDir is the permanent library albums are moved to, laid out as
	// <genre>/<artist>/<year> - <album>. Optional; it must already exist.
	LibraryDir string `yaml:"libraryDir"`
	// LibraryReadOnly makes the albums already in the library read-only:
	// the library pages only show them and their issues, and no fix, tag
	// edit or cover change is offered or accepted. Moving new downloads in
	// still works.
	LibraryReadOnly bool `yaml:"libraryReadOnly"`
	// Godeez is the path to a godeez binary to use instead of the one built
	// into taki. Empty, the default, uses the built-in one.
	Godeez string `yaml:"godeez"`
	// Metaflac is the path to the metaflac binary.
	Metaflac string `yaml:"metaflac"`
	// Flac is the path to the flac binary, used to test downloads.
	Flac string `yaml:"flac"`
	// ARLCheckInterval is how often the Deezer ARL is checked in the
	// background, e.g. "12h"; "0" disables the periodic checks.
	ARLCheckInterval time.Duration `yaml:"arlCheckInterval"`
	// MusicBrainzContact is an email address or URL sent to MusicBrainz with
	// every lookup, as its API requires. Lookups are off without it.
	MusicBrainzContact string `yaml:"musicbrainzContact"`
	// NewReleasesInterval is how often the library's artists are checked on
	// Deezer for new albums, e.g. "24h"; "0" turns the checks off.
	NewReleasesInterval time.Duration `yaml:"newReleasesInterval"`
	// ReplayGain adds ReplayGain tags, track and album gain, to every album
	// moved into the library, so players can even out loudness. Default
	// true.
	ReplayGain bool `yaml:"replayGain"`
	// MetricsListen is the address of a separate HTTP server for
	// Prometheus metrics at /metrics, e.g. ":9090"; empty starts none.
	MetricsListen string `yaml:"metricsListen"`
	// AuditLog is the JSON Lines file every change is recorded in. Default
	// <downloadDir>/.taki/audit.jsonl.
	AuditLog string `yaml:"auditLog"`
	// OIDC requires a login with an OpenID Connect provider for the UI
	// and the API. Off when nil.
	OIDC *OIDC `yaml:"oidc"`
}

// OIDC configures the login with an OpenID Connect provider.
type OIDC struct {
	// Issuer is the provider's issuer URL, e.g.
	// https://sso.example.com/realms/home for a Keycloak realm.
	Issuer   string `yaml:"issuer"`
	ClientID string `yaml:"clientId"`
	// ClientSecret, or ClientSecretFile holding it; neither for a public
	// client. The TAKI_OIDC_CLIENT_SECRET environment variable overrides
	// both.
	ClientSecret     string `yaml:"clientSecret"`
	ClientSecretFile string `yaml:"clientSecretFile"`
	// RedirectURL is taki's callback as browsers reach it:
	// <external URL><basePath>/auth/callback.
	RedirectURL string `yaml:"redirectURL"`
	// Scopes are requested in addition to openid. Default profile, email.
	Scopes []string `yaml:"scopes"`
	// RequiredRole, when set, is the role an account needs to log in.
	RequiredRole string `yaml:"requiredRole"`
	// RoleClaim is the dotted path of the claim listing the roles. Empty
	// looks in Keycloak's realm and client roles.
	RoleClaim string `yaml:"roleClaim"`
	// SessionTTL is how long a login lasts. Default 12h.
	SessionTTL time.Duration `yaml:"sessionTTL"`
}

var basePathPattern = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// Load reads the YAML file at path, applies defaults, and creates DownloadDir.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	cfg := Config{
		Listen:   ":8080",
		Metaflac: "metaflac",
		Flac:     "flac",

		ARLCheckInterval:    12 * time.Hour,
		NewReleasesInterval: 24 * time.Hour,
		ReplayGain:          true,
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true) // a misspelt key is an error, not a silent default
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	cfg.BasePath = strings.TrimSuffix(cfg.BasePath, "/")
	if cfg.BasePath != "" && !basePathPattern.MatchString(cfg.BasePath) {
		return nil, fmt.Errorf("config: basePath %q must look like /taki: slash-separated letters, digits, '.', '_', '~' or '-'", cfg.BasePath)
	}
	if cfg.MetricsListen != "" && cfg.MetricsListen == cfg.Listen {
		return nil, fmt.Errorf("config: metricsListen %q must differ from listen", cfg.MetricsListen)
	}
	if cfg.NewReleasesInterval != 0 && cfg.NewReleasesInterval < time.Hour {
		return nil, errors.New("config: newReleasesInterval must be 0 (off) or at least 1h")
	}
	if cfg.ARLCheckInterval != 0 && cfg.ARLCheckInterval < 15*time.Minute {
		return nil, errors.New("config: arlCheckInterval must be 0 (off) or at least 15m")
	}
	if cfg.DownloadDir == "" {
		return nil, errors.New("config: downloadDir is required")
	}
	// A relative path is relative to the config file, not the working directory.
	if !filepath.IsAbs(cfg.DownloadDir) {
		cfg.DownloadDir = filepath.Join(filepath.Dir(path), cfg.DownloadDir)
	}
	cfg.DownloadDir, err = filepath.Abs(cfg.DownloadDir)
	if err != nil {
		return nil, err
	}
	if cfg.LibraryDir != "" {
		if !filepath.IsAbs(cfg.LibraryDir) {
			cfg.LibraryDir = filepath.Join(filepath.Dir(path), cfg.LibraryDir)
		}
		if cfg.LibraryDir, err = filepath.Abs(cfg.LibraryDir); err != nil {
			return nil, err
		}
		if cfg.LibraryDir == cfg.DownloadDir {
			return nil, errors.New("config: libraryDir must differ from downloadDir")
		}
	}
	if cfg.AuditLog == "" {
		cfg.AuditLog = filepath.Join(cfg.DownloadDir, ".taki", "audit.jsonl")
	} else if !filepath.IsAbs(cfg.AuditLog) {
		cfg.AuditLog = filepath.Join(filepath.Dir(path), cfg.AuditLog)
	}
	if cfg.AuditLog, err = filepath.Abs(cfg.AuditLog); err != nil {
		return nil, err
	}
	if cfg.OIDC != nil {
		if err := cfg.OIDC.load(filepath.Dir(path), cfg.BasePath); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(cfg.DownloadDir, 0o755); err != nil {
		return nil, fmt.Errorf("create download dir: %w", err)
	}

	// Fail at startup rather than on the first download or verification.
	bins := map[string]*string{"metaflac": &cfg.Metaflac, "flac": &cfg.Flac}
	if cfg.Godeez != "" {
		bins["godeez"] = &cfg.Godeez
	}
	for name, bin := range bins {
		path, err := exec.LookPath(*bin)
		if err != nil {
			return nil, fmt.Errorf("config: %s: %w", name, err)
		}
		*bin = path
	}

	return &cfg, nil
}

// load checks the OIDC settings and reads the client secret; dir is the
// config file's folder.
func (o *OIDC) load(dir, basePath string) error {
	if o.Issuer == "" || o.ClientID == "" || o.RedirectURL == "" {
		return errors.New("config: oidc needs issuer, clientId and redirectURL")
	}
	u, err := url.Parse(o.RedirectURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("config: oidc.redirectURL %q must be an absolute http(s) URL", o.RedirectURL)
	}
	if want := basePath + "/auth/callback"; u.Path != want {
		return fmt.Errorf("config: oidc.redirectURL must end in %s, e.g. https://taki.example.com%s", want, want)
	}

	if s := os.Getenv("TAKI_OIDC_CLIENT_SECRET"); s != "" {
		o.ClientSecret = s
	} else if o.ClientSecretFile != "" {
		if o.ClientSecret != "" {
			return errors.New("config: set oidc.clientSecret or oidc.clientSecretFile, not both")
		}
		f := o.ClientSecretFile
		if !filepath.IsAbs(f) {
			f = filepath.Join(dir, f)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("config: oidc.clientSecretFile: %w", err)
		}
		o.ClientSecret = strings.TrimSpace(string(b))
	}

	if o.Scopes == nil {
		o.Scopes = []string{"profile", "email"}
	}
	if o.SessionTTL == 0 {
		o.SessionTTL = 12 * time.Hour
	}
	if o.SessionTTL < 5*time.Minute {
		return errors.New("config: oidc.sessionTTL must be at least 5m")
	}
	return nil
}
