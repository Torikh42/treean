package orders

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/torikh42/treean/internal/platform/postgres"
	"github.com/torikh42/treean/internal/shared"
)

// ConfirmPayment validates order state inside row lock, transitions WAITING_PAYMENT to PAID, and issues unique tickets once.
func (r *OrderRepo) ConfirmPayment(ctx context.Context, orderID uuid.UUID, grossAmount int64, now time.Time) (*PaymentConfirmResult, error) {
	if err := validateRepoCall(ctx, r, "confirming payment"); err != nil {
		return nil, err
	}
	if err := requireTimestamp("confirming payment", now); err != nil {
		return nil, err
	}
	if orderID == uuid.Nil {
		return nil, shared.NewDomainError(http.StatusNotFound, shared.ErrCodeOrderNotFound, errMsgOrderNotFound)
	}
	if err := requireRepoPool(r, "confirming payment"); err != nil {
		return nil, err
	}

	nowUTC := now.UTC()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("beginning confirm payment tx: %w", err)
	}
	defer postgres.RollbackTx(tx)

	order, err := lockOrderForUpdate(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	if order.TotalAmountIDR != grossAmount {
		return nil, shared.NewPaymentAmountMismatchError(
			fmt.Sprintf("gross_amount %d does not match order total %d", grossAmount, order.TotalAmountIDR),
		)
	}
	if err := order.CanPay(nowUTC); err != nil {
		return nil, persistLazyExpiryIfNeeded(ctx, tx, order, err, "committing lazy expiry on late webhook", nowUTC)
	}
	if order.Status == OrderStatusPaid {
		return replayConfirmedPayment(ctx, tx, order)
	}

	if err := markOrderPaidAndIssueTickets(ctx, tx, order, nowUTC); err != nil {
		return nil, err
	}
	if err := loadOrderDetailsInTx(ctx, tx, order); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing confirm payment tx: %w", err)
	}
	return &PaymentConfirmResult{Order: order, IdempotentReplay: false}, nil
}

// FailPayment transitions a WAITING_PAYMENT order to EXPIRED or CANCELLED and releases quota on gateway failure notification.
func (r *OrderRepo) FailPayment(ctx context.Context, orderID uuid.UUID, reason string, now time.Time) (string, error) {
	outcome, _, err := r.FailPaymentWithEvent(ctx, orderID, reason, now)
	return outcome, err
}

// FailPaymentWithEvent transitions an unpaid order on gateway failure and returns the affected event ID when transitioned.
func (r *OrderRepo) FailPaymentWithEvent(ctx context.Context, orderID uuid.UUID, reason string, now time.Time) (string, uuid.UUID, error) {
	if err := validateRepoCall(ctx, r, "failing payment"); err != nil {
		return "", uuid.Nil, err
	}
	if err := requireTimestamp("failing payment", now); err != nil {
		return "", uuid.Nil, err
	}
	if orderID == uuid.Nil {
		return "", uuid.Nil, shared.NewDomainError(http.StatusNotFound, shared.ErrCodeOrderNotFound, errMsgOrderNotFound)
	}
	if err := requireRepoPool(r, "failing payment"); err != nil {
		return "", uuid.Nil, err
	}

	nowUTC := now.UTC()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", uuid.Nil, fmt.Errorf("beginning fail payment tx: %w", err)
	}
	defer postgres.RollbackTx(tx)

	order, err := lockOrderForUpdate(ctx, tx, orderID)
	if err != nil {
		return "", uuid.Nil, err
	}

	switch order.Status {
	case OrderStatusPaid, OrderStatusExpired, OrderStatusCancelled:
		if err := tx.Commit(ctx); err != nil {
			return "", uuid.Nil, fmt.Errorf("committing terminal fail payment check: %w", err)
		}
		return outcomeIgnoredDuplicate, uuid.Nil, nil
	case OrderStatusWaitingPayment:
		// Waiting payment order can transition below.
	default:
		return "", uuid.Nil, fmt.Errorf("failing payment: unexpected order status %q", order.Status)
	}

	cleanReason := normalizeFailureReason(reason)
	targetStatus, err := classifyFailureTransition(order, cleanReason, nowUTC)
	if err != nil {
		return "", uuid.Nil, err
	}
	if err := restockAndTransitionOrder(ctx, tx, order, targetStatus, nil, actorTypeWebhook, cleanReason, nowUTC); err != nil {
		return "", uuid.Nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", uuid.Nil, fmt.Errorf("committing fail payment tx: %w", err)
	}
	return outcomeProcessedFailed, order.EventID, nil
}

func replayConfirmedPayment(ctx context.Context, tx pgx.Tx, order *Order) (*PaymentConfirmResult, error) {
	if err := loadOrderDetailsInTx(ctx, tx, order); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing idempotent payment check: %w", err)
	}
	return &PaymentConfirmResult{Order: order, IdempotentReplay: true}, nil
}

func markOrderPaidAndIssueTickets(ctx context.Context, tx pgx.Tx, order *Order, paidAt time.Time) error {
	if _, err := tx.Exec(ctx, "UPDATE orders SET status = 'PAID', paid_at = $2 WHERE id = $1", order.ID, paidAt); err != nil {
		return fmt.Errorf("updating order to PAID: %w", err)
	}
	paidAtCopy := paidAt
	order.Status = OrderStatusPaid
	order.PaidAt = &paidAtCopy

	itemsMap, err := loadOrderItemsByOrderIDs(ctx, tx, []uuid.UUID{order.ID})
	if err != nil {
		return err
	}
	items := itemsMap[order.ID]

	const insertTicketSQL = `
		INSERT INTO tickets (id, ticket_code, order_id, order_item_id, event_id, ticket_type_id, owner_id, seat_sequence, issued_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`
	for _, it := range items {
		for idx := range it.Quantity {
			seat := idx + 1
			code, genErr := generateTicketCode(paidAt)
			if genErr != nil {
				return genErr
			}
			if _, err := tx.Exec(ctx, insertTicketSQL,
				uuid.New(), code, order.ID, it.ID, order.EventID, it.TicketTypeID, order.BuyerID, seat, paidAt,
			); err != nil {
				return fmt.Errorf("inserting ticket: %w", err)
			}
		}
	}

	prev := string(OrderStatusWaitingPayment)
	return insertOrderLog(ctx, tx, order.ID, &prev, string(OrderStatusPaid), nil, actorTypeWebhook, "payment confirmed and tickets issued", paidAt)
}

func normalizeFailureReason(reason string) string {
	clean := strings.ReplaceAll(reason, "\x00", "")
	clean = strings.ToValidUTF8(clean, "")
	clean = strings.TrimSpace(clean)
	if clean == "" {
		return defaultFailureReason
	}
	runes := 0
	for idx := range clean {
		if runes == maxFailureReasonRunes {
			return clean[:idx]
		}
		runes++
	}
	return clean
}

func classifyFailureTransition(order *Order, reason string, nowUTC time.Time) (OrderStatus, error) {
	if order == nil || nowUTC.IsZero() || order.ExpiresAt.IsZero() || order.Status != OrderStatusWaitingPayment {
		return "", shared.NewInvalidOrderStateError("order cannot be marked failed in its current state")
	}
	if nowUTC.After(order.ExpiresAt) || isGatewayExpireReason(reason) {
		return OrderStatusExpired, nil
	}
	return OrderStatusCancelled, nil
}

func isGatewayExpireReason(reason string) bool {
	trimmed := strings.TrimSpace(reason)
	return strings.EqualFold(trimmed, "gateway status: expire") || strings.EqualFold(trimmed, "expire")
}

func generateTicketCode(now time.Time) (string, error) {
	buf := make([]byte, 5)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generating ticket code randomness: %w", err)
	}
	return "TKT-" + now.UTC().Format("060102") + "-" + strings.ToUpper(hex.EncodeToString(buf)), nil
}
