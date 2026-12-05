package server

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	chiMiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/torikh42/treean/internal/platform/middleware"
)

const (
	bearerScheme          = "bearer"
	maxRequestBodyBytes   = int64(1 << 20)
	defaultRequestTimeout = 30 * time.Second
)

// BearerSecurity returns the Huma OpenAPI security requirement for JWT bearer endpoints.
func BearerSecurity() []map[string][]string {
	return []map[string][]string{{bearerScheme: {}}}
}

// RouteRegistrar registers a domain module's endpoints onto the shared Huma API.
type RouteRegistrar interface {
	RegisterRoutes(api huma.API)
}

// RouterDeps bundles infrastructure handlers, middleware policies, and module registrars.
type RouterDeps struct {
	Logger             *slog.Logger
	Authenticator      middleware.Authenticator
	System             *SystemHandler
	Modules            []RouteRegistrar
	RateLimiter        middleware.RateLimiter
	RateLimitPolicy    middleware.RateLimitPolicy
	CORSAllowedOrigins []string
}

// NewRouter constructs the Chi mux, configures Huma v2 + Scalar docs, and mounts all module routes.
func NewRouter(deps RouterDeps) http.Handler {
	logger := SafeLogger(deps.Logger)
	ConfigureHumaErrorFactory()

	allowedOrigins := deps.CORSAllowedOrigins
	if len(allowedOrigins) == 0 {
		allowedOrigins = defaultCORSAllowedOrigins()
	}

	r := chi.NewRouter()
	r.Use(chiMiddleware.RequestID)
	r.Use(middleware.WithClientIP)
	r.Use(middleware.RequestLogger(logger))
	r.Use(middleware.Recoverer(logger))
	r.Use(middleware.CORS(allowedOrigins))
	r.Use(middleware.MaxBodyBytes(maxRequestBodyBytes))
	r.Use(chiMiddleware.Timeout(defaultRequestTimeout))

	sysHandler := deps.System
	if sysHandler == nil {
		sysHandler = NewSystemHandler(nil, logger)
	}
	r.Get("/health", sysHandler.Health)

	cfg := huma.DefaultConfig("Treean API", "1.0.0")
	cfg.DocsRenderer = huma.DocsRendererScalar
	cfg.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		bearerScheme: {
			Type:         "http",
			Scheme:       bearerScheme,
			BearerFormat: "JWT",
		},
	}

	api := humachi.New(r, cfg)
	api.UseMiddleware(middleware.NewHumaAuthMiddleware(api, deps.Authenticator, logger))
	api.UseMiddleware(middleware.NewHumaRateLimitMiddleware(api, deps.RateLimiter, deps.RateLimitPolicy))

	for _, mod := range deps.Modules {
		if mod != nil {
			mod.RegisterRoutes(api)
		}
	}

	return r
}

func defaultCORSAllowedOrigins() []string {
	return []string{
		"http://localhost:5173",
		"http://127.0.0.1:5173",
		"http://localhost:3000",
		"http://127.0.0.1:3000",
	}
}
