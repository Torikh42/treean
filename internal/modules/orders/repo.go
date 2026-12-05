package orders

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/torikh42/treean/internal/shared"
)

const (
	defaultExpiryBatchLimit  = 50
	maxIdempotencyKeyRunes   = 128
	pgUniqueViolationSQLCode = "23505"
	idempotencyIndexName     = "uidx_orders_buyer_idempotency_key"
	actorTypeBuyer           = "buyer"
	actorTypeWebhook         = "webhook"
	actorTypeScheduler       = "scheduler"
	actorTypeLazyCheck       = "lazy-check"
	errMsgOrderNotFound      = "order not found"
	errMsgBuyerIDRequired    = "buyer_id is required"
	buyerCancelReason        = "cancelled by buyer before payment"
	expiryReasonScheduler    = "payment deadline (15m) expired automatically"
	expiryReasonLazy         = "payment deadline (15m) expired"
	defaultFailureReason     = "payment failed by gateway"
	maxFailureReasonRunes    = 255
	outcomeIgnoredDuplicate  = "IGNORED_DUPLICATE"
	outcomeProcessedFailed   = "PROCESSED_FAILED"
	orderSelectColumns       = "id, invoice_number, event_id, buyer_id, idempotency_key, total_tickets, total_amount_idr, status, expires_at, paid_at, cancelled_at, expired_at, cancelled_reason, created_at"
)

// OrderRepository defines core persistence operations for orders, expiry, and payment transitions.
type OrderRepository interface {
	CreateOrder(ctx context.Context, eventID, buyerID uuid.UUID, items []CheckoutItemInput, now time.Time) (*Order, error)
	CancelOrder(ctx context.Context, orderID, buyerID uuid.UUID, now time.Time) (*Order, error)
	ConfirmPayment(ctx context.Context, orderID uuid.UUID, grossAmount int64, now time.Time) (*PaymentConfirmResult, error)
	FailPayment(ctx context.Context, orderID uuid.UUID, reason string, now time.Time) (string, error)
	ExpireDueOrders(ctx context.Context, eventID *uuid.UUID, limit int, actorType string, now time.Time) (int, error)
	FindByID(ctx context.Context, orderID uuid.UUID) (*Order, error)
	ListByBuyer(ctx context.Context, buyerID uuid.UUID) ([]Order, error)
}

// IdempotentOrderCreator extends OrderRepository with explicit Idempotency-Key deduplication.
type IdempotentOrderCreator interface {
	CreateOrderIdempotent(ctx context.Context, eventID, buyerID uuid.UUID, items []CheckoutItemInput, idempotencyKey string, now time.Time) (*CreateOrderResult, error)
}

// EventAwareExpiryStore extends expiry sweeps by returning affected event IDs for cache invalidation.
type EventAwareExpiryStore interface {
	ExpireDueOrdersWithEvents(ctx context.Context, eventID *uuid.UUID, limit int, actorType string, now time.Time) (int, []uuid.UUID, error)
}

// EventAwareFailureRepository extends FailPayment by returning the affected event ID.
type EventAwareFailureRepository interface {
	FailPaymentWithEvent(ctx context.Context, orderID uuid.UUID, reason string, now time.Time) (string, uuid.UUID, error)
}

// OrderRepo implements high-concurrency order, quota locking, expiry, and ticket persistence.
type OrderRepo struct {
	pool *pgxpool.Pool
}

// NewOrderRepo constructs an OrderRepo.
func NewOrderRepo(pool *pgxpool.Pool) *OrderRepo {
	return &OrderRepo{pool: pool}
}

type lockedTier struct {
	id        uuid.UUID
	name      string
	priceIDR  int64
	remaining int32
}

type queryRunner interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func validateRepoCall(ctx context.Context, r *OrderRepo, op string) error {
	if ctx == nil {
		return fmt.Errorf("%s: context is required", op)
	}
	if r == nil {
		return fmt.Errorf("%s: repository is nil", op)
	}
	return nil
}

func requireRepoPool(r *OrderRepo, op string) error {
	if r.pool == nil {
		return fmt.Errorf("%s: database pool is not initialized", op)
	}
	return nil
}

func requireTimestamp(op string, now time.Time) error {
	if now.IsZero() {
		return fmt.Errorf("%s: timestamp is required", op)
	}
	return nil
}

func lockOrderForUpdate(ctx context.Context, tx pgx.Tx, orderID uuid.UUID) (*Order, error) {
	const query = "SELECT " + orderSelectColumns + " FROM orders WHERE id = $1 FOR UPDATE"
	o, err := scanOrder(tx.QueryRow(ctx, query, orderID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, shared.NewDomainError(http.StatusNotFound, shared.ErrCodeOrderNotFound, errMsgOrderNotFound)
		}
		return nil, fmt.Errorf("locking order for update: %w", err)
	}
	return &o, nil
}

func restockAndTransitionOrder(
	ctx context.Context,
	tx pgx.Tx,
	order *Order,
	targetStatus OrderStatus,
	actorID *uuid.UUID,
	actorType, reason string,
	nowUTC time.Time,
) error {
	var updateSQL string
	switch targetStatus {
	case OrderStatusExpired:
		updateSQL = `UPDATE orders SET status = 'EXPIRED', expired_at = $2, cancelled_reason = $3 WHERE id = $1`
	case OrderStatusCancelled:
		updateSQL = `UPDATE orders SET status = 'CANCELLED', cancelled_at = $2, cancelled_reason = $3 WHERE id = $1`
	case OrderStatusWaitingPayment, OrderStatusPaid:
		return fmt.Errorf("transitioning order with restock: invalid target status %q", targetStatus)
	default:
		return fmt.Errorf("transitioning order with restock: unexpected target status %q", targetStatus)
	}

	if err := restockOrderQuota(ctx, tx, []uuid.UUID{order.ID}); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, updateSQL, order.ID, nowUTC, reason); err != nil {
		return fmt.Errorf("updating order to %s: %w", targetStatus, err)
	}

	prev := string(order.Status)
	reasonCopy := reason
	tsCopy := nowUTC
	order.Status = targetStatus
	order.CancelledReason = &reasonCopy
	if targetStatus == OrderStatusExpired {
		order.ExpiredAt = &tsCopy
	} else {
		order.CancelledAt = &tsCopy
	}
	return insertOrderLog(ctx, tx, order.ID, &prev, string(targetStatus), actorID, actorType, reason, nowUTC)
}

func restockOrderQuota(ctx context.Context, tx pgx.Tx, orderIDs []uuid.UUID) error {
	// Lock ticket_types in ascending ID order before mutating balances to prevent AB-BA deadlocks.
	const lockSQL = `
		SELECT tt.id
		FROM ticket_types AS tt
		WHERE tt.id IN (
			SELECT DISTINCT oi.ticket_type_id
			FROM order_items AS oi
			WHERE oi.order_id = ANY($1)
		)
		ORDER BY tt.id ASC
		FOR UPDATE`
	if _, err := tx.Exec(ctx, lockSQL, orderIDs); err != nil {
		return fmt.Errorf("locking ticket types for restock: %w", err)
	}

	const updateSQL = `
		UPDATE ticket_types AS tt
		SET remaining_quota = tt.remaining_quota + agg.qty
		FROM (
			SELECT oi.ticket_type_id, SUM(oi.quantity)::int AS qty
			FROM order_items AS oi
			WHERE oi.order_id = ANY($1)
			GROUP BY oi.ticket_type_id
			ORDER BY oi.ticket_type_id ASC
		) AS agg
		WHERE tt.id = agg.ticket_type_id`
	if _, err := tx.Exec(ctx, updateSQL, orderIDs); err != nil {
		return fmt.Errorf("restocking ticket quota: %w", err)
	}
	return nil
}

func insertOrderLog(
	ctx context.Context,
	tx pgx.Tx,
	orderID uuid.UUID,
	fromStatus *string,
	toStatus string,
	actorID *uuid.UUID,
	actorType, note string,
	nowUTC time.Time,
) error {
	return insertOrderLogEntry(ctx, tx, OrderLog{
		ID:         uuid.New(),
		OrderID:    orderID,
		FromStatus: fromStatus,
		ToStatus:   toStatus,
		ActorID:    actorID,
		ActorType:  actorType,
		Note:       note,
		CreatedAt:  nowUTC,
	})
}

func insertOrderLogEntry(ctx context.Context, tx pgx.Tx, entry OrderLog) error {
	const sqlLog = `
		INSERT INTO order_logs (id, order_id, from_status, to_status, actor_id, actor_type, note, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`
	if _, err := tx.Exec(ctx, sqlLog,
		entry.ID, entry.OrderID, entry.FromStatus, entry.ToStatus, entry.ActorID, entry.ActorType, entry.Note, entry.CreatedAt,
	); err != nil {
		return fmt.Errorf("inserting order log: %w", err)
	}
	return nil
}

func scanOrder(row pgx.Row) (Order, error) {
	var o Order
	var status string
	err := row.Scan(
		&o.ID, &o.InvoiceNumber, &o.EventID, &o.BuyerID, &o.IdempotencyKey, &o.TotalTickets, &o.TotalAmountIDR,
		&status, &o.ExpiresAt, &o.PaidAt, &o.CancelledAt, &o.ExpiredAt, &o.CancelledReason, &o.CreatedAt,
	)
	if err != nil {
		return Order{}, err
	}
	o.Status = OrderStatus(status)
	return o, nil
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
