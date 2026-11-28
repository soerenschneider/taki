// Package config loads the taki configuration file.
package config

import (
	"bytes"
	"errors"
	"fmt"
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
