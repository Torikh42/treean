package contracts

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// OrderItemSummary captures one ticket tier line inside a cross-module OrderSummary.
type OrderItemSummary struct {
	ID             uuid.UUID `json:"id"`
	OrderID        uuid.UUID `json:"order_id"`
	TicketTypeID   uuid.UUID `json:"ticket_type_id"`
	TicketTypeName string    `json:"ticket_type_name,omitempty"`
	Quantity       int32     `json:"quantity"`
	UnitPriceIDR   int64     `json:"unit_price_idr"`
	SubtotalIDR    int64     `json:"subtotal_idr"`
}

// OrderTicketSummary represents one issued ticket exposed across module boundaries.
type OrderTicketSummary struct {
	ID           uuid.UUID `json:"id"`
	TicketCode   string    `json:"ticket_code"`
	OrderID      uuid.UUID `json:"order_id"`
	OrderItemID  uuid.UUID `json:"order_item_id"`
	EventID      uuid.UUID `json:"event_id"`
	TicketTypeID uuid.UUID `json:"ticket_type_id"`
	OwnerID      uuid.UUID `json:"owner_id"`
	SeatSequence int32     `json:"seat_sequence"`
	IssuedAt     time.Time `json:"issued_at"`
}

// OrderLogSummary records an order state transition entry across module boundaries.
type OrderLogSummary struct {
	ID         uuid.UUID  `json:"id"`
	OrderID    uuid.UUID  `json:"order_id"`
	FromStatus *string    `json:"from_status,omitempty"`
	ToStatus   string     `json:"to_status"`
	ActorID    *uuid.UUID `json:"actor_id,omitempty"`
	ActorType  string     `json:"actor_type"`
	Note       string     `json:"note"`
	CreatedAt  time.Time  `json:"created_at"`
}

// OrderSummary represents an order snapshot with identical JSON tags to domain order DTOs.
type OrderSummary struct {
	ID              uuid.UUID            `json:"id"`
	InvoiceNumber   string               `json:"invoice_number"`
	EventID         uuid.UUID            `json:"event_id"`
	BuyerID         uuid.UUID            `json:"buyer_id"`
	IdempotencyKey  *string              `json:"idempotency_key,omitempty"`
	TotalTickets    int32                `json:"total_tickets"`
	TotalAmountIDR  int64                `json:"total_amount_idr"`
	Status          string               `json:"status"`
	ExpiresAt       time.Time            `json:"expires_at"`
	PaidAt          *time.Time           `json:"paid_at,omitempty"`
	CancelledAt     *time.Time           `json:"cancelled_at,omitempty"`
	ExpiredAt       *time.Time           `json:"expired_at,omitempty"`
	CancelledReason *string              `json:"cancelled_reason,omitempty"`
	CreatedAt       time.Time            `json:"created_at"`
	Items           []OrderItemSummary   `json:"items,omitempty"`
	Tickets         []OrderTicketSummary `json:"tickets,omitempty"`
	Logs            []OrderLogSummary    `json:"logs,omitempty"`
}

// ConfirmPaymentRequest carries settlement confirmation parameters to the orders module.
type ConfirmPaymentRequest struct {
	OrderID     uuid.UUID `json:"order_id"`
	GrossAmount int64     `json:"gross_amount"`
	Now         time.Time `json:"now"`
}

// ConfirmPaymentResponse returns the confirmed order and whether it was an idempotent replay.
type ConfirmPaymentResponse struct {
	Order            *OrderSummary `json:"order,omitempty"`
	IdempotentReplay bool          `json:"idempotent_replay"`
}

// FailPaymentRequest carries failed payment transition parameters to the orders module.
type FailPaymentRequest struct {
	OrderID uuid.UUID `json:"order_id"`
	Reason  string    `json:"reason"`
	Now     time.Time `json:"now"`
}

// FailPaymentResponse reports the resulting webhook outcome string and affected event ID.
type FailPaymentResponse struct {
	Outcome string    `json:"outcome"`
	EventID uuid.UUID `json:"event_id"`
}

// ExpireDueOrdersRequest carries bounded lazy/scheduled order expiry parameters.
type ExpireDueOrdersRequest struct {
	EventID   *uuid.UUID `json:"event_id,omitempty"`
	Limit     int        `json:"limit"`
	ActorType string     `json:"actor_type"`
	Now       time.Time  `json:"now"`
}

// ExpireDueOrdersResponse reports how many orders expired and which events had quota restored.
type ExpireDueOrdersResponse struct {
	ExpiredCount    int         `json:"expired_count"`
	TouchedEventIDs []uuid.UUID `json:"touched_event_ids,omitempty"`
}

// OrderPaymentClient exposes order payment transitions to the payments module.
type OrderPaymentClient interface {
	GetOrder(ctx context.Context, orderID uuid.UUID) (*OrderSummary, error)
	ConfirmPayment(ctx context.Context, req ConfirmPaymentRequest) (*ConfirmPaymentResponse, error)
	FailPayment(ctx context.Context, req FailPaymentRequest) (*FailPaymentResponse, error)
}

// OrderExpiryClient exposes lazy expiry sweeps to sibling modules without direct repository imports.
type OrderExpiryClient interface {
	ExpireDueOrders(ctx context.Context, req ExpireDueOrdersRequest) (*ExpireDueOrdersResponse, error)
}
