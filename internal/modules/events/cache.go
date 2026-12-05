package events

import (
	"context"
	"time"

	"github.com/google/uuid"
	platformredis "github.com/torikh42/treean/internal/platform/redis"
)

const (
	eventCatalogCacheKey   = "events:catalog:v1"
	eventDetailCachePrefix = "events:detail:v1:"
	defaultEventCacheTTL   = 3 * time.Second
)

// CatalogCache provides optional fail-open short-TTL caching for public event views.
type CatalogCache interface {
	GetEventsCatalog(ctx context.Context) ([]Event, bool)
	SetEventsCatalog(ctx context.Context, events []Event, ttl time.Duration)
	GetEventDetail(ctx context.Context, eventID uuid.UUID) (*Event, bool)
	SetEventDetail(ctx context.Context, ev *Event, ttl time.Duration)
	InvalidateEvents(ctx context.Context, eventIDs ...uuid.UUID)
}

// EventCache implements CatalogCache and contracts.EventCacheInvalidator over platform Redis JSON helpers.
type EventCache struct {
	client *platformredis.Client
}

// NewEventCache constructs an EventCache backed by client (safe when client is nil).
func NewEventCache(client *platformredis.Client) *EventCache {
	return &EventCache{client: client}
}

// GetEventsCatalog returns cached public events on a hit, failing open (cache miss) on any error.
func (c *EventCache) GetEventsCatalog(ctx context.Context) ([]Event, bool) {
	if c == nil || !c.client.Enabled() {
		return nil, false
	}
	var evs []Event
	if !c.client.GetJSON(ctx, eventCatalogCacheKey, &evs) {
		return nil, false
	}
	return evs, true
}

// SetEventsCatalog caches public events best-effort for ttl without failing requests if Redis errors.
func (c *EventCache) SetEventsCatalog(ctx context.Context, events []Event, ttl time.Duration) {
	if c == nil || !c.client.Enabled() {
		return
	}
	if ttl <= 0 {
		ttl = defaultEventCacheTTL
	}
	if events == nil {
		events = []Event{}
	}
	c.client.SetJSON(ctx, eventCatalogCacheKey, events, ttl)
}

// GetEventDetail returns a cached single event detail on a hit, failing open on any error.
func (c *EventCache) GetEventDetail(ctx context.Context, eventID uuid.UUID) (*Event, bool) {
	if c == nil || !c.client.Enabled() || eventID == uuid.Nil {
		return nil, false
	}
	var ev Event
	if !c.client.GetJSON(ctx, eventDetailCacheKey(eventID), &ev) {
		return nil, false
	}
	return &ev, true
}

// SetEventDetail caches a single event detail best-effort for ttl.
func (c *EventCache) SetEventDetail(ctx context.Context, ev *Event, ttl time.Duration) {
	if c == nil || !c.client.Enabled() || ev == nil || ev.ID == uuid.Nil {
		return
	}
	if ttl <= 0 {
		ttl = defaultEventCacheTTL
	}
	c.client.SetJSON(ctx, eventDetailCacheKey(ev.ID), ev, ttl)
}

// InvalidateEvents removes the catalog list key and any targeted event detail keys best-effort.
func (c *EventCache) InvalidateEvents(ctx context.Context, eventIDs ...uuid.UUID) {
	if c == nil || !c.client.Enabled() {
		return
	}
	keys := make([]string, 0, 1+len(eventIDs))
	keys = append(keys, eventCatalogCacheKey)
	for _, id := range eventIDs {
		if id != uuid.Nil {
			keys = append(keys, eventDetailCacheKey(id))
		}
	}
	c.client.DelKeys(ctx, keys...)
}

func eventDetailCacheKey(eventID uuid.UUID) string {
	return eventDetailCachePrefix + eventID.String()
}
