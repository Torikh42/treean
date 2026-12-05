package orders

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/torikh42/treean/internal/platform/postgres"
	"github.com/torikh42/treean/internal/shared"
)

// CreateOrder executes dual-locked multi-item ticket reservation with 15-minute expiry.
func (r *OrderRepo) CreateOrder(ctx context.Context, eventID, buyerID uuid.UUID, items []CheckoutItemInput, now time.Time) (*Order, error) {
	res, err := r.CreateOrderIdempotent(ctx, eventID, buyerID, items, "", now)
	if err != nil {
		return nil, err
	}
	return res.Order, nil
}

// CreateOrderIdempotent reserves tickets atomically and replays an existing order if idempotencyKey matches.
func (r *OrderRepo) CreateOrderIdempotent(
	ctx context.Context,
	eventID, buyerID uuid.UUID,
	items []CheckoutItemInput,
	idempotencyKey string,
	now time.Time,
) (*CreateOrderResult, error) {
	cleanKey, err := normalizeIdempotencyKey(idempotencyKey)
	if err != nil {
		return nil, err
	}
	cleanItems, requestedQty, nowUTC, err := r.prepareCreateOrder(ctx, eventID, buyerID, items, now)
	if err != nil {
		return nil, err
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("beginning create order tx: %w", err)
	}
	defer postgres.RollbackTx(tx)

	res, err := createOrderInTx(ctx, tx, eventID, buyerID, cleanItems, requestedQty, cleanKey, nowUTC)
	if err != nil {
		return r.resolveOrderCreateConflict(ctx, tx, buyerID, cleanKey, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing create order tx: %w", err)
	}
	return res, nil
}

func (r *OrderRepo) resolveOrderCreateConflict(
	ctx context.Context,
	tx pgx.Tx,
	buyerID uuid.UUID,
	cleanKey string,
	createErr error,
) (*CreateOrderResult, error) {
	if cleanKey == "" || !isIdempotencyKeyConflict(createErr) {
		return nil, createErr
	}
	postgres.RollbackTx(tx)
	existing, lookupErr := r.findOrderByIdempotencyKey(ctx, buyerID, cleanKey)
	if lookupErr != nil {
		return nil, lookupErr
	}
	if existing == nil {
		return nil, createErr
	}
	return &CreateOrderResult{Order: existing, IdempotentReplay: true}, nil
}

func (r *OrderRepo) prepareCreateOrder(
	ctx context.Context,
	eventID, buyerID uuid.UUID,
	items []CheckoutItemInput,
	now time.Time,
) ([]CheckoutItemInput, int32, time.Time, error) {
	if err := validateRepoCall(ctx, r, "creating order"); err != nil {
		return nil, 0, time.Time{}, err
	}
	if err := requireTimestamp("creating order", now); err != nil {
		return nil, 0, time.Time{}, err
	}
	if err := validateCreateOrderIDs(eventID, buyerID); err != nil {
		return nil, 0, time.Time{}, err
	}
	cleanItems, requestedQty, err := aggregateCheckoutItems(items)
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	if err := requireRepoPool(r, "creating order"); err != nil {
		return nil, 0, time.Time{}, err
	}

	nowUTC := now.UTC()
	// Run overdue sweeps outside the checkout tx so ticket_types rows are locked once in canonical ASC order.
	swept, err := r.ExpireDueOrders(ctx, &eventID, defaultExpiryBatchLimit, actorTypeLazyCheck, nowUTC)
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	if swept == defaultExpiryBatchLimit {
		if err := r.expireBuyerDueOrdersForEvent(ctx, eventID, buyerID, nowUTC); err != nil {
			return nil, 0, time.Time{}, err
		}
	}
	return cleanItems, requestedQty, nowUTC, nil
}

func createOrderInTx(
	ctx context.Context,
	tx pgx.Tx,
	eventID, buyerID uuid.UUID,
	cleanItems []CheckoutItemInput,
	requestedQty int32,
	cleanKey string,
	nowUTC time.Time,
) (*CreateOrderResult, error) {
	if err := ensureEventExists(ctx, tx, eventID); err != nil {
		return nil, err
	}
	if err := acquireBuyerEventLock(ctx, tx, eventID, buyerID); err != nil {
		return nil, err
	}
	if cleanKey != "" {
		existing, err := findOrderByIdempotencyKeyInTx(ctx, tx, buyerID, cleanKey)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return &CreateOrderResult{Order: existing, IdempotentReplay: true}, nil
		}
	}
	if err := checkBuyerAllowance(ctx, tx, eventID, buyerID, requestedQty, nowUTC); err != nil {
		return nil, err
	}

	tiersMap, err := lockTicketTypesForCheckout(ctx, tx, eventID, cleanItems)
	if err != nil {
		return nil, err
	}
	orderItems, totalAmount, err := computeCheckoutTotals(cleanItems, tiersMap)
	if err != nil {
		return nil, err
	}
	if err := decrementTicketQuotas(ctx, tx, cleanItems); err != nil {
		return nil, err
	}
	order, err := persistCreatedOrder(ctx, tx, eventID, buyerID, cleanKey, requestedQty, totalAmount, orderItems, nowUTC)
	if err != nil {
		return nil, err
	}
	return &CreateOrderResult{Order: order, IdempotentReplay: false}, nil
}

func validateCreateOrderIDs(eventID, buyerID uuid.UUID) error {
	if eventID == uuid.Nil {
		return shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "event_id is required")
	}
	if buyerID == uuid.Nil {
		return shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, errMsgBuyerIDRequired)
	}
	return nil
}

func aggregateCheckoutItems(items []CheckoutItemInput) ([]CheckoutItemInput, int32, error) {
	if len(items) == 0 {
		return nil, 0, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeInvalidQuantity, "at least one ticket item is required")
	}

	merged := make(map[uuid.UUID]int32, len(items))
	var totalQty int32

	for _, it := range items {
		if it.TicketTypeID == uuid.Nil {
			return nil, 0, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "ticket_type_id is required")
		}
		if it.Quantity <= 0 {
			return nil, 0, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeInvalidQuantity, "ticket item quantity must be positive")
		}
		if it.Quantity > MaxTicketsPerBuyerPerEvent || totalQty > MaxTicketsPerBuyerPerEvent-it.Quantity {
			return nil, 0, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeInvalidQuantity, "order total_tickets must be between 1 and 4")
		}
		merged[it.TicketTypeID] += it.Quantity
		totalQty += it.Quantity
	}

	out := make([]CheckoutItemInput, 0, len(merged))
	for tierID, qty := range merged {
		out = append(out, CheckoutItemInput{
			TicketTypeID: tierID,
			Quantity:     qty,
		})
	}
	slices.SortFunc(out, func(a, b CheckoutItemInput) int {
		return bytes.Compare(a.TicketTypeID[:], b.TicketTypeID[:])
	})
	return out, totalQty, nil
}

func ensureEventExists(ctx context.Context, tx pgx.Tx, eventID uuid.UUID) error {
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM events WHERE id = $1)", eventID).Scan(&exists); err != nil {
		return fmt.Errorf("checking event existence: %w", err)
	}
	if !exists {
		return shared.NewDomainError(http.StatusNotFound, shared.ErrCodeEventNotFound, "event not found")
	}
	return nil
}

func acquireBuyerEventLock(ctx context.Context, tx pgx.Tx, eventID, buyerID uuid.UUID) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))", eventID.String(), buyerID.String()); err != nil {
		return fmt.Errorf("acquiring buyer-event advisory lock: %w", err)
	}
	return nil
}

func checkBuyerAllowance(ctx context.Context, tx pgx.Tx, eventID, buyerID uuid.UUID, requestedQty int32, nowUTC time.Time) error {
	const sumBuyerSQL = `
		SELECT COALESCE(SUM(total_tickets), 0)::int
		FROM orders
		WHERE event_id = $1 AND buyer_id = $2
		  AND (status = 'PAID' OR (status = 'WAITING_PAYMENT' AND expires_at >= $3))`
	var existingQty int32
	if err := tx.QueryRow(ctx, sumBuyerSQL, eventID, buyerID, nowUTC).Scan(&existingQty); err != nil {
		return fmt.Errorf("checking buyer ticket allowance: %w", err)
	}
	if int64(existingQty)+int64(requestedQty) > int64(MaxTicketsPerBuyerPerEvent) {
		return shared.NewBuyerLimitExceededError(
			fmt.Sprintf("buyer ticket limit exceeded: active/paid=%d, requested=%d, max=%d", existingQty, requestedQty, MaxTicketsPerBuyerPerEvent),
		)
	}
	return nil
}

func lockTicketTypesForCheckout(ctx context.Context, tx pgx.Tx, eventID uuid.UUID, items []CheckoutItemInput) (map[uuid.UUID]lockedTier, error) {
	tierIDs := make([]uuid.UUID, len(items))
	for i, it := range items {
		tierIDs[i] = it.TicketTypeID
	}

	const lockTiersSQL = `
		SELECT id, name, price_idr, remaining_quota
		FROM ticket_types
		WHERE id = ANY($1) AND event_id = $2
		ORDER BY id ASC
		FOR UPDATE`
	rows, err := tx.Query(ctx, lockTiersSQL, tierIDs, eventID)
	if err != nil {
		return nil, fmt.Errorf("locking ticket types: %w", err)
	}
	defer rows.Close()

	tiersMap := make(map[uuid.UUID]lockedTier, len(items))
	for rows.Next() {
		var lt lockedTier
		if err := rows.Scan(&lt.id, &lt.name, &lt.priceIDR, &lt.remaining); err != nil {
			return nil, fmt.Errorf("scanning locked ticket type: %w", err)
		}
		tiersMap[lt.id] = lt
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating locked ticket types: %w", err)
	}
	rows.Close()
	return tiersMap, nil
}

func computeCheckoutTotals(items []CheckoutItemInput, tiers map[uuid.UUID]lockedTier) ([]OrderItem, int64, error) {
	if len(items) == 0 {
		return nil, 0, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeInvalidQuantity, "at least one ticket item is required")
	}

	// Verify all requested tiers belong to the event before evaluating per-tier quota so order of UUIDs never changes 404 vs 409.
	for _, it := range items {
		if _, ok := tiers[it.TicketTypeID]; !ok {
			return nil, 0, shared.NewDomainError(http.StatusNotFound, shared.ErrCodeTicketTypeNotFound, "one or more ticket types do not belong to this event")
		}
	}

	orderItems := make([]OrderItem, 0, len(items))
	var totalAmount int64

	for _, it := range items {
		lt := tiers[it.TicketTypeID]
		if lt.remaining < it.Quantity {
			return nil, 0, shared.NewQuotaExhaustedError(
				fmt.Sprintf("insufficient quota for tier %q: requested=%d, remaining=%d", lt.name, it.Quantity, lt.remaining),
			)
		}
		if lt.priceIDR < 0 || it.Quantity <= 0 {
			return nil, 0, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "invalid ticket price or quantity")
		}

		qty64 := int64(it.Quantity)
		if lt.priceIDR > math.MaxInt64/qty64 {
			return nil, 0, errors.New("computing order subtotal: amount exceeds int64 range")
		}
		subtotal := lt.priceIDR * qty64
		if totalAmount > math.MaxInt64-subtotal {
			return nil, 0, errors.New("computing order total: amount exceeds int64 range")
		}
		totalAmount += subtotal

		orderItems = append(orderItems, OrderItem{
			TicketTypeID:   it.TicketTypeID,
			TicketTypeName: lt.name,
			Quantity:       it.Quantity,
			UnitPriceIDR:   lt.priceIDR,
			SubtotalIDR:    subtotal,
		})
	}
	return orderItems, totalAmount, nil
}

func decrementTicketQuotas(ctx context.Context, tx pgx.Tx, items []CheckoutItemInput) error {
	const updateSQL = `UPDATE ticket_types SET remaining_quota = remaining_quota - $1 WHERE id = $2`
	for _, it := range items {
		if _, err := tx.Exec(ctx, updateSQL, it.Quantity, it.TicketTypeID); err != nil {
			return fmt.Errorf("decrementing ticket quota: %w", err)
		}
	}
	return nil
}

func persistCreatedOrder(
	ctx context.Context,
	tx pgx.Tx,
	eventID uuid.UUID,
	buyerID uuid.UUID,
	cleanKey string,
	requestedQty int32,
	totalAmount int64,
	orderItems []OrderItem,
	nowUTC time.Time,
) (*Order, error) {
	var seq int64
	if err := tx.QueryRow(ctx, "SELECT nextval('invoice_seq')").Scan(&seq); err != nil {
		return nil, fmt.Errorf("generating invoice sequence: %w", err)
	}
	invoiceNumber := formatInvoiceNumber(nowUTC, seq)

	orderID := uuid.New()
	expiresAt := nowUTC.Add(OrderHoldDuration)
	const insertOrderSQL = `
		INSERT INTO orders (id, invoice_number, event_id, buyer_id, idempotency_key, total_tickets, total_amount_idr, status, expires_at, created_at)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, $7, $8, $9, $10)`
	if _, err := tx.Exec(ctx, insertOrderSQL,
		orderID, invoiceNumber, eventID, buyerID, cleanKey, requestedQty, totalAmount,
		string(OrderStatusWaitingPayment), expiresAt, nowUTC,
	); err != nil {
		return nil, fmt.Errorf("inserting order: %w", err)
	}

	var keyPtr *string
	if cleanKey != "" {
		k := cleanKey
		keyPtr = &k
	}

	const insertItemSQL = `
		INSERT INTO order_items (id, order_id, ticket_type_id, quantity, unit_price_idr, subtotal_idr)
		VALUES ($1, $2, $3, $4, $5, $6)`
	for i := range orderItems {
		itemID := uuid.New()
		orderItems[i].ID = itemID
		orderItems[i].OrderID = orderID
		if _, err := tx.Exec(ctx, insertItemSQL,
			itemID, orderID, orderItems[i].TicketTypeID, orderItems[i].Quantity, orderItems[i].UnitPriceIDR, orderItems[i].SubtotalIDR,
		); err != nil {
			return nil, fmt.Errorf("inserting order item: %w", err)
		}
	}

	buyerCopy := buyerID
	initialLog := OrderLog{
		ID:        uuid.New(),
		OrderID:   orderID,
		ToStatus:  string(OrderStatusWaitingPayment),
		ActorID:   &buyerCopy,
		ActorType: actorTypeBuyer,
		Note:      "order created; quota reserved for 15 minutes",
		CreatedAt: nowUTC,
	}
	if err := insertOrderLogEntry(ctx, tx, initialLog); err != nil {
		return nil, err
	}

	return &Order{
		ID:             orderID,
		InvoiceNumber:  invoiceNumber,
		EventID:        eventID,
		BuyerID:        buyerID,
		IdempotencyKey: keyPtr,
		TotalTickets:   requestedQty,
		TotalAmountIDR: totalAmount,
		Status:         OrderStatusWaitingPayment,
		ExpiresAt:      expiresAt,
		CreatedAt:      nowUTC,
		Items:          orderItems,
		Tickets:        []Ticket{},
		Logs:           []OrderLog{initialLog},
	}, nil
}

func formatInvoiceNumber(now time.Time, seq int64) string {
	return fmt.Sprintf("INV-%s-%06d", now.UTC().Format("2006"), seq)
}

func normalizeIdempotencyKey(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if utf8.RuneCountInString(trimmed) > maxIdempotencyKeyRunes {
		return "", shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "Idempotency-Key must be at most 128 characters")
	}
	return trimmed, nil
}

func isIdempotencyKeyConflict(err error) bool {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return pgErr.Code == pgUniqueViolationSQLCode && pgErr.ConstraintName == idempotencyIndexName
	}
	return false
}

func findOrderByIdempotencyKeyInTx(ctx context.Context, q queryRunner, buyerID uuid.UUID, key string) (*Order, error) {
	const sqlFind = "SELECT " + orderSelectColumns + " FROM orders WHERE buyer_id = $1 AND idempotency_key = $2"
	row := q.QueryRow(ctx, sqlFind, buyerID, key)
	o, err := scanOrder(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("looking up order by idempotency key: %w", err)
	}
	if err := loadOrderDetailsInTx(ctx, q, &o); err != nil {
		return nil, err
	}
	return &o, nil
}

func (r *OrderRepo) findOrderByIdempotencyKey(ctx context.Context, buyerID uuid.UUID, key string) (*Order, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("beginning idempotency lookup tx: %w", err)
	}
	defer postgres.RollbackTx(tx)

	existing, err := findOrderByIdempotencyKeyInTx(ctx, tx, buyerID, key)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing idempotency lookup tx: %w", err)
	}
	return existing, nil
}
