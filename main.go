package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/soerenschneider/taki/internal/app"
	"github.com/soerenschneider/taki/internal/audit"
	"github.com/soerenschneider/taki/internal/auth"
	"github.com/soerenschneider/taki/internal/catalog"
	"github.com/soerenschneider/taki/internal/collection"
	"github.com/soerenschneider/taki/internal/config"
	"github.com/soerenschneider/taki/internal/credentials"
	"github.com/soerenschneider/taki/internal/deezer"
	"github.com/soerenschneider/taki/internal/flac"
	"github.com/soerenschneider/taki/internal/godeez"
	"github.com/soerenschneider/taki/internal/health"
	"github.com/soerenschneider/taki/internal/library"
	"github.com/soerenschneider/taki/internal/metaflac"
	"github.com/soerenschneider/taki/internal/metrics"
	"github.com/soerenschneider/taki/internal/musicbrainz"
	"github.com/soerenschneider/taki/internal/server"
	"github.com/soerenschneider/taki/internal/ui"
)

// version is set at build time with -ldflags "-X main.version=..." (see the
// Makefile). A plain go build falls back to the module version Go records from
// VCS. It is logged at startup and sent to MusicBrainz in the User-Agent.
var version = "dev"

func init() {
	if version != "dev" {
		return
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		version = bi.Main.Version
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == godeez.Subcommand {
		os.Exit(godeez.Main(os.Args[2:]))
	}

	configPath := flag.String("config", "config.yaml", "path to the config file")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("taki", version)
		return
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatal(err)
	}

	runner, err := godeez.NewRunner(cfg.Godeez, cfg.DownloadDir)
	if err != nil {
		log.Fatal(err)
	}
	lib, err := library.Open(cfg.DownloadDir)
	if err != nil {
		log.Fatal(err)
	}
	creds, err := credentials.Open(filepath.Join(cfg.DownloadDir, ".taki", "arl.json"), os.Getenv("DEEZER_ARL"))
	if err != nil {
		log.Fatal(err)
	}
	if creds.ARL() == "" {
		log.Print("no Deezer ARL configured yet; set one in the UI settings or with PUT /settings/arl")
	}
	if cfg.ARLCheckInterval == 0 {
		log.Print("periodic ARL checks are off; it is checked at startup and after an ARL failure only")
	}

	var coll *collection.Collection
	var cat *catalog.Catalog
	if cfg.LibraryDir != "" {
		if coll, err = collection.Open(cfg.LibraryDir); err != nil {
			log.Fatal(err)
		}
		// Kept with taki's other state, so the library is only ever read.
		cat = catalog.Open(cfg.LibraryDir, filepath.Join(cfg.DownloadDir, ".taki", "library-index.json.gz"))
	}

	rulesPath := filepath.Join(cfg.DownloadDir, ".taki", "rules.json")
	rules, err := app.LoadRules(rulesPath)
	if err != nil {
		log.Fatal(err)
	}
	var mb *musicbrainz.Client
	if cfg.MusicBrainzContact != "" {
		mb = musicbrainz.New(version, cfg.MusicBrainzContact)
	} else {
		log.Print("no musicbrainzContact configured; MusicBrainz lookups are off")
	}

	auditLog, err := audit.Open(cfg.AuditLog)
	if err != nil {
		log.Fatal(err)
	}
	defer func() {
		if err := auditLog.Close(); err != nil {
			log.Printf("audit log: %v", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The metrics come before the app, which reports its events to them. A
	// nil *Metrics must not become the Monitor: the interface would not be
	// nil.
	var mon *metrics.Metrics
	var monitor app.Monitor
	if cfg.MetricsListen != "" {
		mon = metrics.New(version)
		monitor = mon
	}

	core := app.New(ctx, app.Deps{
		Runner:      runner,
		Library:     lib,
		Tagger:      metaflac.Tagger{Bin: cfg.Metaflac},
		Tester:      flac.Tester{Bin: cfg.Flac},
		Credentials: creds,
		Collection:  coll,

		ARLCheckInterval: cfg.ARLCheckInterval,
		Rules:            rules,
		RulesPath:        rulesPath,
		MusicBrainz:      mb,
		Audit:            auditLog,
		Catalog:          cat,
		LibraryReadOnly:  cfg.LibraryReadOnly,
		JobsPath:         filepath.Join(cfg.DownloadDir, ".taki", "jobs.json"),
		StateDir:         filepath.Join(cfg.DownloadDir, ".taki"),
		// Discographies and new releases use Deezer's public API.
		Deezer:               deezer.NewCatalog(),
		ReleaseCheckInterval: cfg.NewReleasesInterval,
		Monitor:              monitor,
		ReplayGain:           cfg.ReplayGain,
	})
	if cat != nil {
		go cat.Run(ctx)
	}

	mux := http.NewServeMux()
	if err := server.Register(mux, core, cfg.BasePath); err != nil {
		log.Fatal(err)
	}
	webUI := ui.New(core, cfg.BasePath)
	health.Register(mux, core)

	var handler http.Handler = withActor(mux)
	if o := cfg.OIDC; o != nil {
		key, err := auth.LoadKey(filepath.Join(cfg.DownloadDir, ".taki", "session.key"))
		if err != nil {
			log.Fatal(err)
		}
		login, err := auth.New(auth.Config{
			Issuer: o.Issuer, ClientID: o.ClientID, ClientSecret: o.ClientSecret,
			RedirectURL: o.RedirectURL, Scopes: o.Scopes,
			RequiredRole: o.RequiredRole, RoleClaim: o.RoleClaim,
			SessionTTL: o.SessionTTL, BasePath: cfg.BasePath, Key: key,
		})
		if err != nil {
			log.Fatal(err)
		}
		login.Register(mux)
		go login.Discover(ctx)
		webUI.LogoutButton = true
		handler = login.Require(handler)
		if o.RequiredRole != "" {
			log.Printf("login with OIDC at %s required, with the role %q", o.Issuer, o.RequiredRole)
		} else {
			log.Printf("login with OIDC at %s required; every account of the provider may log in", o.Issuer)
		}
	} else {
		log.Print("no oidc configured; the UI and API have no login")
	}
	webUI.Register(mux)

	// Metrics get a server of their own, so they can be reached on another
	// port than the UI, e.g. only from the monitoring network.
	var metricsServer *http.Server
	if mon != nil {
		mon.Watch(core)
		ln, err := net.Listen("tcp", cfg.MetricsListen)
		if err != nil {
			log.Fatalf("metrics: %v", err)
		}
		metricsMux := http.NewServeMux()
		metricsMux.Handle("GET /metrics", mon.Handler())
		health.Register(metricsMux, core)
		metricsServer = &http.Server{Handler: metricsMux, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := metricsServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("metrics: %v", err)
			}
		}()
		log.Printf("Prometheus metrics at http://%s/metrics", ln.Addr())
	}

	httpServer := &http.Server{
		Addr: cfg.Listen,
		// Rejects cross-origin browser requests that change state, so another
		// site cannot start downloads or edit tags through a visitor's browser.
		// Non-browser clients such as curl send no Origin and are unaffected.
		Handler:           underBasePath(cfg.BasePath, http.NewCrossOriginProtection().Handler(limitBody(handler)), core),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if metricsServer != nil {
			_ = metricsServer.Shutdown(shutdownCtx)
		}
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	log.Printf("taki %s listening on %s (UI at %s/ui/), downloading to %s", version, cfg.Listen, cfg.BasePath, cfg.DownloadDir)
	log.Printf("audit log: %s", cfg.AuditLog)
	if coll != nil {
		log.Printf("library: %s", cfg.LibraryDir)
	} else {
		log.Print("no libraryDir configured; moving albums to a library is disabled")
	}
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// underBasePath serves h under the base path, which it strips from the
// requests, so the handlers see the paths as at /. /healthz and /readyz
// stay at / too, for health checks that do not know the base path, and /
// redirects to the UI.
func underBasePath(base string, h http.Handler, core *app.App) http.Handler {
	if base == "" {
		return h
	}
	mux := http.NewServeMux()
	mux.Handle(base+"/", http.StripPrefix(base, h))
	mux.Handle(base, http.RedirectHandler(base+"/", http.StatusMovedPermanently))
	mux.Handle("GET /{$}", http.RedirectHandler(base+"/ui/", http.StatusFound))
	health.Register(mux, core)
	return mux
}

// limitBody caps request bodies. The largest legitimate one is a cover
// upload; the margin covers the UI's multipart encoding.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, app.MaxCoverBytes+1<<20)
		next.ServeHTTP(w, r)
	})
}

// withActor attributes the request's changes in the audit log to the UI or
// the API, the client's address and the logged-in user.
func withActor(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor := audit.Actor{Via: "api", Remote: r.RemoteAddr, User: auth.UserOf(r.Context())}
		if strings.HasPrefix(r.URL.Path, "/ui/") {
			actor.Via = "ui"
		}
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			actor.Remote = host
		}
		next.ServeHTTP(w, r.WithContext(audit.WithActor(r.Context(), actor)))
	})
}
