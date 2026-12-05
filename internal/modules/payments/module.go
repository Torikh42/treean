package payments

import (
	"log/slog"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/torikh42/treean/internal/contracts"
)

// Module encapsulates webhook audit persistence, payment settlement orchestration, and HTTP routes.
type Module struct {
	repo    *WebhookRepo
	service *Service
	handler *Handler
}

// NewModule wires the payments module from infrastructure primitives and sibling module contracts.
func NewModule(
	pool *pgxpool.Pool,
	orderClient contracts.OrderPaymentClient,
	eventLookup contracts.EventLookupClient,
	cacheInvalidator contracts.EventCacheInvalidator,
	webhookSecret string,
	logger *slog.Logger,
) *Module {
	repo := NewWebhookRepo(pool)
	svc := NewService(orderClient, repo, eventLookup, webhookSecret)
	if cacheInvalidator != nil {
		svc.WithCache(cacheInvalidator)
	}
	return &Module{
		repo:    repo,
		service: svc,
		handler: NewHandler(svc, logger),
	}
}

// RegisterRoutes mounts payment endpoints onto the shared Huma API.
func (m *Module) RegisterRoutes(api huma.API) {
	if m == nil {
		return
	}
	registerRoutes(api, m.handler)
}
