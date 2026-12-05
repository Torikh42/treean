package orders

import (
	"context"
	"log/slog"

	"github.com/torikh42/treean/internal/platform/server"
)

const fieldOrder = "order"

// OrderItemBody specifies one ticket tier and quantity inside an order creation payload.
type OrderItemBody struct {
	TicketTypeID string `json:"ticket_type_id" format:"uuid"`
	Quantity     int32  `json:"quantity" minimum:"1" maximum:"4"`
}

// CreateOrderBody defines the JSON request body for creating a ticket reservation.
type CreateOrderBody struct {
	EventID string          `json:"event_id" format:"uuid"`
	Items   []OrderItemBody `json:"items" minItems:"1" maxItems:"4" doc:"1 to 4 total tickets across tiers"`
}

// CreateOrderInputBody captures checkout body plus optional Idempotency-Key header.
type CreateOrderInputBody struct {
	IdempotencyKey string `header:"Idempotency-Key" maxLength:"128" doc:"Optional unique key preventing duplicate order creation on retries"`
	Body           CreateOrderBody
}

// CreateOrderOutput wraps the reserved order response with optional replay indicator header.
type CreateOrderOutput struct {
	IdempotentReplay string `header:"Idempotent-Replay" doc:"Set to true when returning a previously created order for a matching Idempotency-Key"`
	Body             *Order
}

// Handler handles ticket reservation, cancellation, and order lookup endpoints.
type Handler struct {
	svc    *Service
	logger *slog.Logger
}

// NewHandler constructs an orders Handler.
func NewHandler(svc *Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: server.SafeLogger(logger)}
}

// Create reserves 1 to 4 tickets for 15 minutes in WAITING_PAYMENT status.
func (h *Handler) Create(ctx context.Context, in *CreateOrderInputBody) (*CreateOrderOutput, error) {
	actor, err := server.RequireActor(ctx)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	eventID, err := server.ParseNonNilUUID(in.Body.EventID, "event_id")
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}

	items := make([]CheckoutItemInput, len(in.Body.Items))
	for i, it := range in.Body.Items {
		tid, parseErr := server.ParseNonNilUUID(it.TicketTypeID, "ticket_type_id")
		if parseErr != nil {
			return nil, server.MapServiceError(ctx, h.logger, parseErr)
		}
		items[i] = CheckoutItemInput{TicketTypeID: tid, Quantity: it.Quantity}
	}

	res, err := h.svc.CreateOrderWithResult(ctx, actor, CreateOrderInput{
		EventID:        eventID,
		Items:          items,
		IdempotencyKey: in.IdempotencyKey,
	})
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	out := &CreateOrderOutput{Body: res.Order}
	if res.IdempotentReplay {
		out.IdempotentReplay = "true"
	}
	return out, nil
}

// Cancel cancels an unpaid order and immediately restores reserved ticket quota.
func (h *Handler) Cancel(ctx context.Context, in *struct {
	ID string `path:"id" format:"uuid"`
}) (*struct{ Body *Order }, error) {
	actor, err := server.RequireActor(ctx)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	oid, err := server.ParseNonNilUUID(in.ID, fieldOrder)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	order, err := h.svc.CancelOrder(ctx, actor, oid)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	return &struct{ Body *Order }{Body: order}, nil
}

// List returns the authenticated buyer's order history and issued tickets.
func (h *Handler) List(ctx context.Context, _ *struct{}) (*struct{ Body []Order }, error) {
	actor, err := server.RequireActor(ctx)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	orders, err := h.svc.ListOrders(ctx, actor)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	return &struct{ Body []Order }{Body: orders}, nil
}

// Get returns a single order with items, state transition logs, and issued ticket codes.
func (h *Handler) Get(ctx context.Context, in *struct {
	ID string `path:"id" format:"uuid"`
}) (*struct{ Body *Order }, error) {
	actor, err := server.RequireActor(ctx)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	oid, err := server.ParseNonNilUUID(in.ID, fieldOrder)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	order, err := h.svc.GetOrder(ctx, actor, oid)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	return &struct{ Body *Order }{Body: order}, nil
}
