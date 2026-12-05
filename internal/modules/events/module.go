package events

import (
	"log/slog"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/torikh42/treean/internal/contracts"
	platformredis "github.com/torikh42/treean/internal/platform/redis"
)

// Module encapsulates event persistence, catalog caching, cross-module adapters, and HTTP routes.
type Module struct {
	repo    *EventRepo
	cache   *EventCache
	service *Service
	handler *Handler
	lookup  *LookupAdapter
}

// NewModule wires the events module from infrastructure primitives.
func NewModule(
	pool *pgxpool.Pool,
	redisClient *platformredis.Client,
	cacheTTL time.Duration,
	logger *slog.Logger,
) *Module {
	repo := NewEventRepo(pool)
	cache := NewEventCache(redisClient)
	svc := NewService(repo, nil)
	if redisClient != nil {
		svc.WithCache(cache, cacheTTL)
	}
	return &Module{
		repo:    repo,
		cache:   cache,
		service: svc,
		handler: NewHandler(svc, logger),
		lookup:  NewLookupAdapter(repo),
	}
}

// SetExpiryClient wires the cross-module OrderExpiryClient for lazy quota expiry checks.
func (m *Module) SetExpiryClient(expiry contracts.OrderExpiryClient) {
	if m != nil && m.service != nil {
		m.service.SetExpiryClient(expiry)
	}
}

// RegisterRoutes mounts event endpoints onto the shared Huma API.
func (m *Module) RegisterRoutes(api huma.API) {
	if m == nil {
		return
	}
	registerRoutes(api, m.handler)
}

// LookupClient returns the cross-module EventLookupClient adapter.
func (m *Module) LookupClient() contracts.EventLookupClient {
	if m == nil {
		return nil
	}
	return m.lookup
}

// CacheInvalidator returns the cross-module EventCacheInvalidator implemented by EventCache.
func (m *Module) CacheInvalidator() contracts.EventCacheInvalidator {
	if m == nil || m.cache == nil || !m.cache.client.Enabled() {
		return nil
	}
	return m.cache
}
