package orders

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/torikh42/treean/internal/contracts"
	"github.com/torikh42/treean/internal/shared"
)

const errMsgInvalidOrderQty = "order total_tickets must be between 1 and 4"

// CreateOrderInput represents a buyer's multi-item checkout request.
type CreateOrderInput struct {
	EventID        uuid.UUID
	Items          []CheckoutItemInput
	IdempotencyKey string
}

// Service orchestrates ticket booking, cancellation, and history lookup.
type Service struct {
	orders OrderRepository
	events contracts.EventLookupClient
	cache  contracts.EventCacheInvalidator
}

// NewService constructs an orders Service.
func NewService(orders OrderRepository, events contracts.EventLookupClient) *Service {
	return &Service{orders: orders, events: events}
}

// WithCache attaches an optional EventCacheInvalidator cleared on order mutations.
func (s *Service) WithCache(cache contracts.EventCacheInvalidator) *Service {
	if s != nil {
		s.cache = cache
	}
	return s
}

// CreateOrder validates total quantity (1..4) and delegates atomic dual-locked creation to repository.
func (s *Service) CreateOrder(ctx context.Context, actor shared.Actor, in CreateOrderInput) (*Order, error) {
	res, err := s.CreateOrderWithResult(ctx, actor, in)
	if err != nil {
		return nil, err
	}
	return res.Order, nil
}

// CreateOrderWithResult validates checkout input, enforces Idempotency-Key deduplication, and invalidates event cache.
func (s *Service) CreateOrderWithResult(ctx context.Context, actor shared.Actor, in CreateOrderInput) (*CreateOrderResult, error) {
	if err := shared.ValidateServiceCall(ctx, "creating order", s != nil && s.orders != nil); err != nil {
		return nil, err
	}
	if err := shared.ValidateAuthenticatedActor(actor); err != nil {
		return nil, err
	}
	if in.EventID == uuid.Nil {
		return nil, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "event_id is required")
	}

	cleanKey := strings.TrimSpace(in.IdempotencyKey)
	if utf8.RuneCountInString(cleanKey) > maxIdempotencyKeyRunes {
		return nil, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "Idempotency-Key must be at most 128 characters")
	}

	deduped, err := normalizeOrderItems(in.Items)
	if err != nil {
		return nil, err
	}

	nowUTC := time.Now().UTC()
	if idempCreator, ok := s.orders.(IdempotentOrderCreator); ok {
		res, createErr := idempCreator.CreateOrderIdempotent(ctx, in.EventID, actor.ID, deduped, cleanKey, nowUTC)
		if createErr != nil {
			return nil, createErr
		}
		if s.cache != nil && res != nil && !res.IdempotentReplay {
			s.cache.InvalidateEvents(ctx, in.EventID)
		}
		return res, nil
	}

	order, err := s.orders.CreateOrder(ctx, in.EventID, actor.ID, deduped, nowUTC)
	if err != nil {
		return nil, err
	}
	if s.cache != nil {
		s.cache.InvalidateEvents(ctx, in.EventID)
	}
	return &CreateOrderResult{Order: order, IdempotentReplay: false}, nil
}

// CancelOrder cancels an unpaid order owned by the buyer and restores quota.
func (s *Service) CancelOrder(ctx context.Context, actor shared.Actor, orderID uuid.UUID) (*Order, error) {
	if err := shared.ValidateServiceCall(ctx, "cancelling order", s != nil && s.orders != nil); err != nil {
		return nil, err
	}
	if err := shared.ValidateAuthenticatedActor(actor); err != nil {
		return nil, err
	}
	if orderID == uuid.Nil {
		return nil, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "order_id is required")
	}
	order, err := s.orders.CancelOrder(ctx, orderID, actor.ID, time.Now().UTC())
	if err != nil {
		s.invalidateOnExpiryError(ctx, orderID, err)
		return nil, err
	}
	if s.cache != nil && order != nil {
		s.cache.InvalidateEvents(ctx, order.EventID)
	}
	return order, nil
}

func (s *Service) invalidateOnExpiryError(ctx context.Context, orderID uuid.UUID, err error) {
	if s.cache == nil {
		return
	}
	if de, ok := errors.AsType[*shared.DomainError](err); ok && de.Code == shared.ErrCodeOrderExpired {
		if existing, findErr := s.orders.FindByID(ctx, orderID); findErr == nil && existing != nil {
			s.cache.InvalidateEvents(ctx, existing.EventID)
			return
		}
		s.cache.InvalidateEvents(ctx)
	}
}

// ListOrders returns order history and tickets belonging to the calling buyer.
func (s *Service) ListOrders(ctx context.Context, actor shared.Actor) ([]Order, error) {
	if err := shared.ValidateServiceCall(ctx, "listing orders", s != nil && s.orders != nil); err != nil {
		return nil, err
	}
	if err := shared.ValidateAuthenticatedActor(actor); err != nil {
		return nil, err
	}
	if err := s.sweepAndInvalidate(ctx, nil); err != nil {
		return nil, err
	}
	return s.orders.ListByBuyer(ctx, actor.ID)
}

// GetOrder returns a single order with items, logs, and tickets after enforcing buyer or event-organizer ownership.
func (s *Service) GetOrder(ctx context.Context, actor shared.Actor, orderID uuid.UUID) (*Order, error) {
	if err := shared.ValidateServiceCall(ctx, "getting order", s != nil && s.orders != nil && s.events != nil); err != nil {
		return nil, err
	}
	if err := shared.ValidateAuthenticatedActor(actor); err != nil {
		return nil, err
	}
	if orderID == uuid.Nil {
		return nil, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "order_id is required")
	}

	_ = s.sweepAndInvalidate(ctx, nil)

	o, err := s.orders.FindByID(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, shared.NewDomainError(http.StatusNotFound, shared.ErrCodeOrderNotFound, errMsgOrderNotFound)
	}
	if err := s.authorizeOrderAccess(ctx, actor, o, "cannot access this order"); err != nil {
		return nil, err
	}
	return o, nil
}

func (s *Service) authorizeOrderAccess(ctx context.Context, actor shared.Actor, order *Order, forbiddenMsg string) error {
	if order.BuyerID == actor.ID {
		return nil
	}
	if actor.Role == shared.RoleOrganizer {
		ev, err := s.events.GetEvent(ctx, order.EventID)
		if err != nil {
			return err
		}
		if ev != nil && ev.OrganizerID == actor.ID {
			return nil
		}
	}
	return shared.NewDomainError(http.StatusForbidden, shared.ErrCodeForbidden, forbiddenMsg)
}

func (s *Service) sweepAndInvalidate(ctx context.Context, eventID *uuid.UUID) error {
	nowUTC := time.Now().UTC()
	if aware, ok := s.orders.(EventAwareExpiryStore); ok {
		count, touchedEvents, err := aware.ExpireDueOrdersWithEvents(ctx, eventID, defaultExpiryBatchLimit, actorTypeLazyCheck, nowUTC)
		if err != nil {
			return err
		}
		if count > 0 && s.cache != nil {
			s.cache.InvalidateEvents(ctx, touchedEvents...)
		}
		return nil
	}
	count, err := s.orders.ExpireDueOrders(ctx, eventID, defaultExpiryBatchLimit, actorTypeLazyCheck, nowUTC)
	if err != nil {
		return err
	}
	if count > 0 && s.cache != nil {
		if eventID != nil {
			s.cache.InvalidateEvents(ctx, *eventID)
		} else {
			s.cache.InvalidateEvents(ctx)
		}
	}
	return nil
}

func normalizeOrderItems(items []CheckoutItemInput) ([]CheckoutItemInput, error) {
	if len(items) == 0 {
		return nil, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeInvalidQuantity, "at least one ticket item is required")
	}

	merged := make(map[uuid.UUID]int32, len(items))
	var totalQty int32
	for _, it := range items {
		if it.TicketTypeID == uuid.Nil {
			return nil, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "ticket_type_id is required")
		}
		if it.Quantity <= 0 || it.Quantity > MaxTicketsPerBuyerPerEvent {
			return nil, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeInvalidQuantity, errMsgInvalidOrderQty)
		}
		if totalQty > MaxTicketsPerBuyerPerEvent-it.Quantity {
			return nil, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeInvalidQuantity, errMsgInvalidOrderQty)
		}
		merged[it.TicketTypeID] += it.Quantity
		totalQty += it.Quantity
	}
	if totalQty < 1 || totalQty > MaxTicketsPerBuyerPerEvent {
		return nil, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeInvalidQuantity, errMsgInvalidOrderQty)
	}

	deduped := make([]CheckoutItemInput, 0, len(merged))
	for tid, qty := range merged {
		deduped = append(deduped, CheckoutItemInput{TicketTypeID: tid, Quantity: qty})
	}
	slices.SortFunc(deduped, func(a, b CheckoutItemInput) int {
		return bytes.Compare(a.TicketTypeID[:], b.TicketTypeID[:])
	})
	return deduped, nil
}
