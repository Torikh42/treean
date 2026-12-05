package events

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/torikh42/treean/internal/contracts"
)

// LookupAdapter implements contracts.EventLookupClient over EventRepository.
type LookupAdapter struct {
	repo EventRepository
}

// NewLookupAdapter constructs a LookupAdapter.
func NewLookupAdapter(repo EventRepository) *LookupAdapter {
	return &LookupAdapter{repo: repo}
}

// GetEvent fetches an event and translates it into a cross-module EventSummary DTO.
func (a *LookupAdapter) GetEvent(ctx context.Context, eventID uuid.UUID) (*contracts.EventSummary, error) {
	if a == nil || a.repo == nil {
		return nil, errors.New("looking up event: adapter or repository is nil")
	}
	ev, err := a.repo.FindByID(ctx, eventID)
	if err != nil {
		return nil, err
	}
	if ev == nil {
		return nil, nil
	}
	tiers := make([]contracts.TicketTierSummary, len(ev.TicketTypes))
	for i, tt := range ev.TicketTypes {
		tiers[i] = contracts.TicketTierSummary{
			ID:             tt.ID,
			EventID:        tt.EventID,
			Name:           tt.Name,
			PriceIDR:       tt.PriceIDR,
			TotalQuota:     tt.TotalQuota,
			RemainingQuota: tt.RemainingQuota,
			CreatedAt:      tt.CreatedAt,
		}
	}
	return &contracts.EventSummary{
		ID:          ev.ID,
		OrganizerID: ev.OrganizerID,
		Title:       ev.Title,
		Description: ev.Description,
		Venue:       ev.Venue,
		EventDate:   ev.EventDate,
		CreatedAt:   ev.CreatedAt,
		TicketTypes: tiers,
	}, nil
}
