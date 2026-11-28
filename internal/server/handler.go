package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"

	"github.com/soerenschneider/taki/api"
	"github.com/soerenschneider/taki/internal/app"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	middleware "github.com/oapi-codegen/nethttp-middleware"
)

// Register adds the JSON API routes to mux. Every request is validated
// against the OpenAPI spec before it reaches a handler, so path patterns,
// required fields and additionalProperties: false are enforced; for
// example, a download request asking for "quality": "mp3_320" is rejected
// instead of silently ignored.
func Register(mux *http.ServeMux, core *app.App, basePath string) error {
	spec, err := api.GetSpec()
	if err != nil {
		return fmt.Errorf("load OpenAPI spec: %w", err)
	}
	// The spec lists no servers; validate paths only, whatever the host.
	spec.Servers = nil

	validator := middleware.OapiRequestValidatorWithOptions(spec, &middleware.Options{
		Options: openapi3filter.Options{
			MultiError: true,
			// Keep validation errors to one line instead of dumping the schema.
			SchemaValidationOptions: []openapi3.SchemaValidationOption{openapi3.DisableSchemaErrorDetails()},
		},
		ErrorHandlerWithOpts: func(_ context.Context, err error, w http.ResponseWriter, _ *http.Request, opts middleware.ErrorHandlerOpts) {
			writeError(w, opts.StatusCode, err.Error())
		},
	})

	strict := api.NewStrictHandlerWithOptions(New(core, basePath), nil, api.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeError(w, http.StatusBadRequest, err.Error())
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("api: %s %s: %v", r.Method, r.URL.Path, err)
			writeError(w, http.StatusInternalServerError, err.Error())
		},
	})

	api.HandlerWithOptions(strict, api.StdHTTPServerOptions{
		BaseRouter:  mux,
		Middlewares: []api.MiddlewareFunc{validator},
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeError(w, http.StatusBadRequest, err.Error())
		},
	})
	return nil
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(api.Error{Message: msg})
}
