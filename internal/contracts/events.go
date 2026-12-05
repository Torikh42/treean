// Package contracts defines transport-neutral cross-module interfaces and JSON-serializable DTOs.
package contracts

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// TicketTierSummary represents a ticket tier exposed across module boundaries.
type TicketTierSummary struct {
	ID             uuid.UUID `json:"id"`
	EventID        uuid.UUID `json:"event_id"`
	Name           string    `json:"name"`
	PriceIDR       int64     `json:"price_idr"`
	TotalQuota     int32     `json:"total_quota"`
	RemainingQuota int32     `json:"remaining_quota"`
	CreatedAt      time.Time `json:"created_at"`
}

// EventSummary represents an event and its tiers exposed across module boundaries.
type EventSummary struct {
	ID          uuid.UUID           `json:"id"`
	OrganizerID uuid.UUID           `json:"organizer_id"`
	Title       string              `json:"title"`
	Description string              `json:"description"`
	Venue       string              `json:"venue"`
	EventDate   time.Time           `json:"event_date"`
	CreatedAt   time.Time           `json:"created_at"`
	TicketTypes []TicketTierSummary `json:"ticket_types"`
}

// EventLookupClient provides read-only event lookup across module boundaries.
type EventLookupClient interface {
	GetEvent(ctx context.Context, eventID uuid.UUID) (*EventSummary, error)
}

// EventCacheInvalidator clears stale public event caches after quota or order mutations.
type EventCacheInvalidator interface {
	InvalidateEvents(ctx context.Context, eventIDs ...uuid.UUID)
}
