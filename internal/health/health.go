// Package health serves health checks for container platforms and load
// balancers: /healthz says the process answers, /readyz what works.
package health

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/soerenschneider/taki/internal/app"
)

// source is what readiness is taken from: the app, or a fake in tests.
type source interface{ Health() app.Health }

// Register adds /healthz and /readyz to mux.
func Register(mux *http.ServeMux, src source) {
	mux.HandleFunc("GET /healthz", live)
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) { ready(w, src) })
}

// live answers whenever the process does. It checks nothing else, so that
// a platform restarting failed processes never restarts taki for, say,
// an unmounted library.
func live(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

// ready reports every check as JSON: 200 while taki works, if
// degraded, and 503 when it cannot.
func ready(w http.ResponseWriter, src source) {
	h := src.Health()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if h.Status == app.HealthFail {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	if err := json.NewEncoder(w).Encode(h); err != nil {
		log.Printf("readyz: %v", err)
	}
}
