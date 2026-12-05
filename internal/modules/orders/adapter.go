package orders

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/torikh42/treean/internal/contracts"
)

// ContractAdapter implements contracts.OrderPaymentClient and contracts.OrderExpiryClient over OrderRepository.
type ContractAdapter struct {
	repo OrderRepository
}

// NewContractAdapter constructs a ContractAdapter.
func NewContractAdapter(repo OrderRepository) *ContractAdapter {
	return &ContractAdapter{repo: repo}
}

// GetOrder fetches an order and maps it into a transport-neutral OrderSummary DTO.
func (a *ContractAdapter) GetOrder(ctx context.Context, orderID uuid.UUID) (*contracts.OrderSummary, error) {
	if a == nil || a.repo == nil {
		return nil, errors.New("getting order: adapter or repository is nil")
	}
	o, err := a.repo.FindByID(ctx, orderID)
	if err != nil {
		return nil, err
	}
	return toOrderSummary(o), nil
}

// ConfirmPayment delegates payment confirmation to OrderRepository and maps the resulting order summary.
func (a *ContractAdapter) ConfirmPayment(ctx context.Context, req contracts.ConfirmPaymentRequest) (*contracts.ConfirmPaymentResponse, error) {
	if a == nil || a.repo == nil {
		return nil, errors.New("confirming payment: adapter or repository is nil")
	}
	res, err := a.repo.ConfirmPayment(ctx, req.OrderID, req.GrossAmount, req.Now)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, nil
	}
	return &contracts.ConfirmPaymentResponse{
		Order:            toOrderSummary(res.Order),
		IdempotentReplay: res.IdempotentReplay,
	}, nil
}

// FailPayment delegates failed payment transitions and surfaces the affected event ID for cache invalidation.
func (a *ContractAdapter) FailPayment(ctx context.Context, req contracts.FailPaymentRequest) (*contracts.FailPaymentResponse, error) {
	if a == nil || a.repo == nil {
		return nil, errors.New("failing payment: adapter or repository is nil")
	}
	if aware, ok := a.repo.(EventAwareFailureRepository); ok {
		outcome, eventID, err := aware.FailPaymentWithEvent(ctx, req.OrderID, req.Reason, req.Now)
		if err != nil {
			return nil, err
		}
		return &contracts.FailPaymentResponse{Outcome: outcome, EventID: eventID}, nil
	}
	outcome, err := a.repo.FailPayment(ctx, req.OrderID, req.Reason, req.Now)
	if err != nil {
		return nil, err
	}
	return &contracts.FailPaymentResponse{Outcome: outcome}, nil
}

// ExpireDueOrders sweeps overdue unpaid orders and reports the count and touched event IDs.
func (a *ContractAdapter) ExpireDueOrders(ctx context.Context, req contracts.ExpireDueOrdersRequest) (*contracts.ExpireDueOrdersResponse, error) {
	if a == nil || a.repo == nil {
		return nil, errors.New("expiring due orders: adapter or repository is nil")
	}
	if aware, ok := a.repo.(EventAwareExpiryStore); ok {
		count, touched, err := aware.ExpireDueOrdersWithEvents(ctx, req.EventID, req.Limit, req.ActorType, req.Now)
		if err != nil {
			return nil, err
		}
		return &contracts.ExpireDueOrdersResponse{ExpiredCount: count, TouchedEventIDs: touched}, nil
	}
	count, err := a.repo.ExpireDueOrders(ctx, req.EventID, req.Limit, req.ActorType, req.Now)
	if err != nil {
		return nil, err
	}
	return &contracts.ExpireDueOrdersResponse{ExpiredCount: count}, nil
}

func toOrderSummary(o *Order) *contracts.OrderSummary {
	if o == nil {
		return nil
	}
	var items []contracts.OrderItemSummary
	if o.Items != nil {
		items = make([]contracts.OrderItemSummary, len(o.Items))
		for i, it := range o.Items {
			items[i] = contracts.OrderItemSummary{
				ID:             it.ID,
				OrderID:        it.OrderID,
				TicketTypeID:   it.TicketTypeID,
				TicketTypeName: it.TicketTypeName,
				Quantity:       it.Quantity,
				UnitPriceIDR:   it.UnitPriceIDR,
				SubtotalIDR:    it.SubtotalIDR,
			}
		}
	}
	var tickets []contracts.OrderTicketSummary
	if o.Tickets != nil {
		tickets = make([]contracts.OrderTicketSummary, len(o.Tickets))
		for i, tk := range o.Tickets {
			tickets[i] = contracts.OrderTicketSummary{
				ID:           tk.ID,
				TicketCode:   tk.TicketCode,
				OrderID:      tk.OrderID,
				OrderItemID:  tk.OrderItemID,
				EventID:      tk.EventID,
				TicketTypeID: tk.TicketTypeID,
				OwnerID:      tk.OwnerID,
				SeatSequence: tk.SeatSequence,
				IssuedAt:     tk.IssuedAt,
			}
		}
	}
	var logs []contracts.OrderLogSummary
	if o.Logs != nil {
		logs = make([]contracts.OrderLogSummary, len(o.Logs))
		for i, lg := range o.Logs {
			logs[i] = contracts.OrderLogSummary{
				ID:         lg.ID,
				OrderID:    lg.OrderID,
				FromStatus: lg.FromStatus,
				ToStatus:   lg.ToStatus,
				ActorID:    lg.ActorID,
				ActorType:  lg.ActorType,
				Note:       lg.Note,
				CreatedAt:  lg.CreatedAt,
			}
		}
	}
	return &contracts.OrderSummary{
		ID:              o.ID,
		InvoiceNumber:   o.InvoiceNumber,
		EventID:         o.EventID,
		BuyerID:         o.BuyerID,
		IdempotencyKey:  o.IdempotencyKey,
		TotalTickets:    o.TotalTickets,
		TotalAmountIDR:  o.TotalAmountIDR,
		Status:          string(o.Status),
		ExpiresAt:       o.ExpiresAt,
		PaidAt:          o.PaidAt,
		CancelledAt:     o.CancelledAt,
		ExpiredAt:       o.ExpiredAt,
		CancelledReason: o.CancelledReason,
		CreatedAt:       o.CreatedAt,
		Items:           items,
		Tickets:         tickets,
		Logs:            logs,
	}
}
