package health

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/soerenschneider/taki/internal/app"
)

type fake app.Health

func (f fake) Health() app.Health { return app.Health(f) }

func TestEndpoints(t *testing.T) {
	get := func(mux *http.ServeMux, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	for _, c := range []struct {
		status string
		code   int
	}{{app.HealthOK, 200}, {app.HealthDegraded, 200}, {app.HealthFail, 503}} {
		mux := http.NewServeMux()
		Register(mux, fake{Status: c.status, Checks: map[string]app.Check{"downloadDir": {Status: c.status, Detail: "x"}}})

		// Alive whatever the checks say.
		if rec := get(mux, "/healthz"); rec.Code != 200 || rec.Body.String() != "ok\n" {
			t.Errorf("%s: healthz %d %q", c.status, rec.Code, rec.Body)
		}
		rec := get(mux, "/readyz")
		var got app.Health
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if rec.Code != c.code || got.Status != c.status || got.Checks["downloadDir"].Detail != "x" {
			t.Errorf("%s: readyz %d %s", c.status, rec.Code, rec.Body)
		}
	}
}
