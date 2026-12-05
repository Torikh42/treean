package orders

import (
	"log/slog"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/torikh42/treean/internal/contracts"
)

// Module encapsulates order persistence, cross-module adapters, expiry worker, and HTTP routes.
type Module struct {
	repo    *OrderRepo
	service *Service
	handler *Handler
	adapter *ContractAdapter
	cache   contracts.EventCacheInvalidator
	logger  *slog.Logger
}

// NewModule wires the orders module from infrastructure primitives and sibling module contracts.
func NewModule(
	pool *pgxpool.Pool,
	eventLookup contracts.EventLookupClient,
	cacheInvalidator contracts.EventCacheInvalidator,
	logger *slog.Logger,
) *Module {
	repo := NewOrderRepo(pool)
	svc := NewService(repo, eventLookup)
	if cacheInvalidator != nil {
		svc.WithCache(cacheInvalidator)
	}
	return &Module{
		repo:    repo,
		service: svc,
		handler: NewHandler(svc, logger),
		adapter: NewContractAdapter(repo),
		cache:   cacheInvalidator,
		logger:  logger,
	}
}

// RegisterRoutes mounts order endpoints onto the shared Huma API.
func (m *Module) RegisterRoutes(api huma.API) {
	if m == nil {
		return
	}
	registerRoutes(api, m.handler)
}

// PaymentClient returns the cross-module OrderPaymentClient adapter.
func (m *Module) PaymentClient() contracts.OrderPaymentClient {
	if m == nil {
		return nil
	}
	return m.adapter
}

// ExpiryClient returns the cross-module OrderExpiryClient adapter.
func (m *Module) ExpiryClient() contracts.OrderExpiryClient {
	if m == nil {
		return nil
	}
	return m.adapter
}

// NewExpirySweeper constructs the module's background hold-expiration worker.
func (m *Module) NewExpirySweeper(interval time.Duration, batchSize int) *ExpirySweeper {
	if m == nil {
		return NewExpirySweeper(nil, nil, interval, batchSize)
	}
	sweeper := NewExpirySweeper(m.repo, m.logger, interval, batchSize)
	if m.cache != nil {
		sweeper.WithCache(m.cache)
	}
	return sweeper
}
