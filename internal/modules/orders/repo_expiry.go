package orders

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/torikh42/treean/internal/platform/postgres"
	"github.com/torikh42/treean/internal/shared"
)

// CancelOrder cancels an unpaid order, restores quota atomically, and rejects expired or paid orders.
func (r *OrderRepo) CancelOrder(ctx context.Context, orderID, buyerID uuid.UUID, now time.Time) (*Order, error) {
	if err := validateRepoCall(ctx, r, "cancelling order"); err != nil {
		return nil, err
	}
	if err := requireTimestamp("cancelling order", now); err != nil {
		return nil, err
	}
	if orderID == uuid.Nil {
		return nil, shared.NewDomainError(http.StatusNotFound, shared.ErrCodeOrderNotFound, errMsgOrderNotFound)
	}
	if buyerID == uuid.Nil {
		return nil, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, errMsgBuyerIDRequired)
	}
	if err := requireRepoPool(r, "cancelling order"); err != nil {
		return nil, err
	}

	nowUTC := now.UTC()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("beginning cancel order tx: %w", err)
	}
	defer postgres.RollbackTx(tx)

	order, err := lockOrderForUpdate(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	if order.BuyerID != buyerID {
		return nil, shared.NewDomainError(http.StatusForbidden, shared.ErrCodeForbidden, "cannot cancel another buyer's order")
	}
	if err := order.CanCancel(nowUTC); err != nil {
		return nil, persistLazyExpiryIfNeeded(ctx, tx, order, err, "committing lazy expiry on cancel", nowUTC)
	}

	if err := restockAndTransitionOrder(ctx, tx, order, OrderStatusCancelled, &buyerID, actorTypeBuyer, buyerCancelReason, nowUTC); err != nil {
		return nil, err
	}
	if err := loadOrderDetailsInTx(ctx, tx, order); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing cancel order tx: %w", err)
	}
	return order, nil
}

// ExpireDueOrders sweeps up to limit overdue WAITING_PAYMENT orders, optionally scoped to one event.
func (r *OrderRepo) ExpireDueOrders(ctx context.Context, eventID *uuid.UUID, limit int, actorType string, now time.Time) (int, error) {
	count, _, err := r.ExpireDueOrdersWithEvents(ctx, eventID, limit, actorType, now)
	return count, err
}

// ExpireDueOrdersWithEvents sweeps overdue WAITING_PAYMENT orders and returns the count and affected event IDs.
func (r *OrderRepo) ExpireDueOrdersWithEvents(ctx context.Context, eventID *uuid.UUID, limit int, actorType string, now time.Time) (int, []uuid.UUID, error) {
	if err := validateRepoCall(ctx, r, "expiring due orders"); err != nil {
		return 0, nil, err
	}
	if err := requireTimestamp("expiring due orders", now); err != nil {
		return 0, nil, err
	}
	if err := validateExpiryActor(actorType); err != nil {
		return 0, nil, err
	}
	if eventID != nil && *eventID == uuid.Nil {
		return 0, nil, errors.New("expiring due orders: event_id cannot be nil UUID")
	}
	if err := requireRepoPool(r, "expiring due orders"); err != nil {
		return 0, nil, err
	}
	if limit <= 0 {
		limit = defaultExpiryBatchLimit
	}

	nowUTC := now.UTC()
	hasDue, err := r.hasDueOrders(ctx, eventID, nowUTC)
	if err != nil {
		return 0, nil, err
	}
	if !hasDue {
		return 0, nil, nil
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("beginning expire due orders tx: %w", err)
	}
	defer postgres.RollbackTx(tx)

	count, touchedEvents, err := expireDueOrdersInTx(ctx, tx, eventID, limit, actorType, nowUTC)
	if err != nil {
		return 0, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, fmt.Errorf("committing expire due orders tx: %w", err)
	}
	return count, touchedEvents, nil
}

func validateExpiryActor(actorType string) error {
	if actorType != actorTypeScheduler && actorType != actorTypeLazyCheck {
		return fmt.Errorf("expiring due orders: invalid actor type %q", actorType)
	}
	return nil
}

func (r *OrderRepo) hasDueOrders(ctx context.Context, eventID *uuid.UUID, nowUTC time.Time) (bool, error) {
	var hasDue bool
	var err error
	if eventID != nil {
		const sqlByEvent = `SELECT EXISTS(SELECT 1 FROM orders WHERE event_id = $1 AND status = 'WAITING_PAYMENT' AND expires_at < $2)`
		err = r.pool.QueryRow(ctx, sqlByEvent, *eventID, nowUTC).Scan(&hasDue)
	} else {
		const sqlGlobal = `SELECT EXISTS(SELECT 1 FROM orders WHERE status = 'WAITING_PAYMENT' AND expires_at < $1)`
		err = r.pool.QueryRow(ctx, sqlGlobal, nowUTC).Scan(&hasDue)
	}
	if err != nil {
		return false, fmt.Errorf("checking partial expiry index: %w", err)
	}
	return hasDue, nil
}

func (r *OrderRepo) expireBuyerDueOrdersForEvent(ctx context.Context, eventID, buyerID uuid.UUID, nowUTC time.Time) error {
	const existsBuyerDueSQL = `
		SELECT EXISTS(
			SELECT 1 FROM orders
			WHERE event_id = $1 AND buyer_id = $2 AND status = 'WAITING_PAYMENT' AND expires_at < $3
		)`
	var hasDue bool
	if err := r.pool.QueryRow(ctx, existsBuyerDueSQL, eventID, buyerID, nowUTC).Scan(&hasDue); err != nil {
		return fmt.Errorf("checking buyer overdue orders: %w", err)
	}
	if !hasDue {
		return nil
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("beginning buyer overdue sweep tx: %w", err)
	}
	defer postgres.RollbackTx(tx)

	const selectBuyerDueSQL = `
		SELECT id
		FROM orders
		WHERE event_id = $1 AND buyer_id = $2 AND status = 'WAITING_PAYMENT' AND expires_at < $3
		ORDER BY id ASC
		FOR UPDATE SKIP LOCKED`
	rows, err := tx.Query(ctx, selectBuyerDueSQL, eventID, buyerID, nowUTC)
	if err != nil {
		return fmt.Errorf("selecting buyer overdue orders: %w", err)
	}
	dueIDs, err := scanUUIDRows(rows, "buyer overdue order id")
	if err != nil {
		return err
	}
	if err := expireOrderIDsInTx(ctx, tx, dueIDs, actorTypeLazyCheck, expiryReasonLazy, nowUTC); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing buyer overdue sweep tx: %w", err)
	}
	return nil
}

func persistLazyExpiryIfNeeded(
	ctx context.Context,
	tx pgx.Tx,
	order *Order,
	stateErr error,
	commitOp string,
	nowUTC time.Time,
) error {
	if de, ok := errors.AsType[*shared.DomainError](stateErr); ok &&
		de.Code == shared.ErrCodeOrderExpired &&
		order.Status == OrderStatusWaitingPayment {
		if expErr := markOrderExpiredAndRestock(ctx, tx, order, actorTypeLazyCheck, nowUTC); expErr != nil {
			return expErr
		}
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return fmt.Errorf("%s: %w", commitOp, commitErr)
		}
	}
	return stateErr
}

func markOrderExpiredAndRestock(ctx context.Context, tx pgx.Tx, order *Order, actorType string, nowUTC time.Time) error {
	return restockAndTransitionOrder(ctx, tx, order, OrderStatusExpired, nil, actorType, expiryReasonLazy, nowUTC)
}

func expireDueOrdersInTx(ctx context.Context, tx pgx.Tx, eventID *uuid.UUID, limit int, actorType string, nowUTC time.Time) (int, []uuid.UUID, error) {
	dueIDs, touchedEvents, err := selectDueOrderIDsForUpdate(ctx, tx, eventID, limit, nowUTC)
	if err != nil {
		return 0, nil, err
	}
	if err := expireOrderIDsInTx(ctx, tx, dueIDs, actorType, expiryReasonScheduler, nowUTC); err != nil {
		return 0, nil, err
	}
	return len(dueIDs), touchedEvents, nil
}

func expireOrderIDsInTx(ctx context.Context, tx pgx.Tx, orderIDs []uuid.UUID, actorType, reason string, nowUTC time.Time) error {
	if len(orderIDs) == 0 {
		return nil
	}
	if err := restockOrderQuota(ctx, tx, orderIDs); err != nil {
		return err
	}

	const expireSQL = `
		UPDATE orders
		SET status = 'EXPIRED', expired_at = $2, cancelled_reason = $3
		WHERE id = ANY($1)`
	if _, err := tx.Exec(ctx, expireSQL, orderIDs, nowUTC, reason); err != nil {
		return fmt.Errorf("marking orders expired: %w", err)
	}

	prev := string(OrderStatusWaitingPayment)
	for _, id := range orderIDs {
		if err := insertOrderLog(ctx, tx, id, &prev, string(OrderStatusExpired), nil, actorType, reason, nowUTC); err != nil {
			return err
		}
	}
	return nil
}

func selectDueOrderIDsForUpdate(ctx context.Context, tx pgx.Tx, eventID *uuid.UUID, limit int, nowUTC time.Time) ([]uuid.UUID, []uuid.UUID, error) {
	var rows pgx.Rows
	var err error
	if eventID != nil {
		const sqlByEvent = `
			SELECT id, event_id FROM orders
			WHERE event_id = $1 AND status = 'WAITING_PAYMENT' AND expires_at < $2
			ORDER BY id ASC
			FOR UPDATE SKIP LOCKED
			LIMIT $3`
		rows, err = tx.Query(ctx, sqlByEvent, *eventID, nowUTC, limit)
	} else {
		const sqlGlobal = `
			SELECT id, event_id FROM orders
			WHERE status = 'WAITING_PAYMENT' AND expires_at < $1
			ORDER BY id ASC
			FOR UPDATE SKIP LOCKED
			LIMIT $2`
		rows, err = tx.Query(ctx, sqlGlobal, nowUTC, limit)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("selecting overdue orders: %w", err)
	}
	return scanDueOrderAndEventRows(rows)
}

func scanDueOrderAndEventRows(rows pgx.Rows) ([]uuid.UUID, []uuid.UUID, error) {
	defer rows.Close()
	var orderIDs []uuid.UUID
	var eventIDs []uuid.UUID
	seenEvents := make(map[uuid.UUID]struct{})
	for rows.Next() {
		var oid, eid uuid.UUID
		if err := rows.Scan(&oid, &eid); err != nil {
			return nil, nil, fmt.Errorf("scanning overdue order row: %w", err)
		}
		orderIDs = append(orderIDs, oid)
		if _, dup := seenEvents[eid]; !dup && eid != uuid.Nil {
			seenEvents[eid] = struct{}{}
			eventIDs = append(eventIDs, eid)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterating overdue order rows: %w", err)
	}
	rows.Close()
	return orderIDs, eventIDs, nil
}

func scanUUIDRows(rows pgx.Rows, label string) ([]uuid.UUID, error) {
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scanning %s: %w", label, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating %s: %w", label, err)
	}
	rows.Close()
	return ids, nil
}
