package auth

import (
	"log/slog"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/torikh42/treean/internal/platform/middleware"
)

// Config configures the auth vertical module.
type Config struct {
	JWTSecret    string
	LoginAcctMax int
}

// Module encapsulates auth persistence, business logic, HTTP handlers, and route registration.
type Module struct {
	repo    *UserRepo
	service *Service
	handler *Handler
}

// NewModule wires the auth module from infrastructure primitives.
func NewModule(pool *pgxpool.Pool, cfg Config, limiter RateLimiter, logger *slog.Logger) *Module {
	repo := NewUserRepo(pool)
	svc := NewService(repo, cfg.JWTSecret)
	if limiter != nil {
		svc.WithLoginRateLimiter(limiter, cfg.LoginAcctMax)
	}
	return &Module{
		repo:    repo,
		service: svc,
		handler: NewHandler(svc, logger),
	}
}

// WithTokenBlacklist attaches Redis-backed JWT revocation on logout without requiring rate limiting enabled.
func (m *Module) WithTokenBlacklist(store FlagStore) *Module {
	if m != nil && m.service != nil && store != nil {
		m.service.WithTokenBlacklist(NewRedisTokenBlacklist(store))
	}
	return m
}

// RegisterRoutes mounts auth endpoints onto the shared Huma API.
func (m *Module) RegisterRoutes(api huma.API) {
	if m == nil {
		return
	}
	registerRoutes(api, m.handler)
}

// Authenticator returns the JWT verifier used by HTTP auth middleware.
func (m *Module) Authenticator() middleware.Authenticator {
	if m == nil {
		return nil
	}
	return m.service
}
