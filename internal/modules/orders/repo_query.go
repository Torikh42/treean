package orders

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/torikh42/treean/internal/platform/postgres"
	"github.com/torikh42/treean/internal/shared"
)

// FindByID loads a full order including items, tickets, and transition logs in a repeatable-read snapshot.
func (r *OrderRepo) FindByID(ctx context.Context, orderID uuid.UUID) (*Order, error) {
	if err := validateRepoCall(ctx, r, "finding order"); err != nil {
		return nil, err
	}
	if orderID == uuid.Nil {
		return nil, shared.NewDomainError(http.StatusNotFound, shared.ErrCodeOrderNotFound, errMsgOrderNotFound)
	}
	if err := requireRepoPool(r, "finding order"); err != nil {
		return nil, err
	}

	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("beginning find order tx: %w", err)
	}
	defer postgres.RollbackTx(tx)

	const queryOrder = "SELECT " + orderSelectColumns + " FROM orders WHERE id = $1"
	o, err := scanOrder(tx.QueryRow(ctx, queryOrder, orderID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, shared.NewDomainError(http.StatusNotFound, shared.ErrCodeOrderNotFound, errMsgOrderNotFound)
		}
		return nil, fmt.Errorf("querying order: %w", err)
	}
	if err := loadOrderDetailsInTx(ctx, tx, &o); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing find order tx: %w", err)
	}
	return &o, nil
}

// ListByBuyer loads all orders belonging to a specific buyer, most recent first, without N+1 queries.
func (r *OrderRepo) ListByBuyer(ctx context.Context, buyerID uuid.UUID) ([]Order, error) {
	if err := validateRepoCall(ctx, r, "listing buyer orders"); err != nil {
		return nil, err
	}
	if buyerID == uuid.Nil {
		return nil, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, errMsgBuyerIDRequired)
	}
	if err := requireRepoPool(r, "listing buyer orders"); err != nil {
		return nil, err
	}

	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("beginning list buyer orders tx: %w", err)
	}
	defer postgres.RollbackTx(tx)

	orders, orderIDs, orderIdx, err := queryBuyerOrders(ctx, tx, buyerID)
	if err != nil {
		return nil, err
	}
	if len(orders) == 0 {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("committing empty list buyer orders tx: %w", err)
		}
		return []Order{}, nil
	}

	if err := populateBuyerOrderDetails(ctx, tx, orderIDs, orderIdx, orders); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing list buyer orders tx: %w", err)
	}
	return orders, nil
}

func populateBuyerOrderDetails(
	ctx context.Context,
	q queryRunner,
	orderIDs []uuid.UUID,
	orderIdx map[uuid.UUID]int,
	orders []Order,
) error {
	itemsMap, err := loadOrderItemsByOrderIDs(ctx, q, orderIDs)
	if err != nil {
		return err
	}
	ticketsMap, err := loadOrderTicketsByOrderIDs(ctx, q, orderIDs)
	if err != nil {
		return err
	}
	for id, items := range itemsMap {
		if idx, ok := orderIdx[id]; ok {
			orders[idx].Items = items
		}
	}
	for id, tickets := range ticketsMap {
		if idx, ok := orderIdx[id]; ok {
			orders[idx].Tickets = tickets
		}
	}
	return nil
}

func loadOrderDetailsInTx(ctx context.Context, q queryRunner, order *Order) error {
	itemsMap, err := loadOrderItemsByOrderIDs(ctx, q, []uuid.UUID{order.ID})
	if err != nil {
		return err
	}
	ticketsMap, err := loadOrderTicketsByOrderIDs(ctx, q, []uuid.UUID{order.ID})
	if err != nil {
		return err
	}
	logs, err := loadOrderLogs(ctx, q, order.ID)
	if err != nil {
		return err
	}

	order.Items = nonNilSlice(itemsMap[order.ID])
	order.Tickets = nonNilSlice(ticketsMap[order.ID])
	order.Logs = nonNilSlice(logs)
	return nil
}

func queryBuyerOrders(ctx context.Context, q queryRunner, buyerID uuid.UUID) ([]Order, []uuid.UUID, map[uuid.UUID]int, error) {
	const sqlOrders = "SELECT " + orderSelectColumns + " FROM orders WHERE buyer_id = $1 ORDER BY created_at DESC, id DESC"
	rows, err := q.Query(ctx, sqlOrders, buyerID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("listing buyer orders: %w", err)
	}
	defer rows.Close()

	orders := make([]Order, 0)
	orderIDs := make([]uuid.UUID, 0)
	orderIdx := make(map[uuid.UUID]int)
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("scanning buyer order: %w", err)
		}
		o.Items = []OrderItem{}
		o.Tickets = []Ticket{}
		o.Logs = []OrderLog{}
		orderIdx[o.ID] = len(orders)
		orderIDs = append(orderIDs, o.ID)
		orders = append(orders, o)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, fmt.Errorf("iterating buyer orders: %w", err)
	}
	rows.Close()
	return orders, orderIDs, orderIdx, nil
}

func loadOrderItemsByOrderIDs(ctx context.Context, q queryRunner, orderIDs []uuid.UUID) (map[uuid.UUID][]OrderItem, error) {
	const sqlItems = `
		SELECT oi.id, oi.order_id, oi.ticket_type_id, tt.name, oi.quantity, oi.unit_price_idr, oi.subtotal_idr
		FROM order_items AS oi
		JOIN ticket_types AS tt ON tt.id = oi.ticket_type_id
		WHERE oi.order_id = ANY($1)
		ORDER BY tt.price_idr ASC, oi.ticket_type_id ASC`
	rows, err := q.Query(ctx, sqlItems, orderIDs)
	if err != nil {
		return nil, fmt.Errorf("querying order items: %w", err)
	}
	defer rows.Close()

	grouped := make(map[uuid.UUID][]OrderItem, len(orderIDs))
	for rows.Next() {
		var it OrderItem
		if err := rows.Scan(&it.ID, &it.OrderID, &it.TicketTypeID, &it.TicketTypeName, &it.Quantity, &it.UnitPriceIDR, &it.SubtotalIDR); err != nil {
			return nil, fmt.Errorf("scanning order item: %w", err)
		}
		grouped[it.OrderID] = append(grouped[it.OrderID], it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating order items: %w", err)
	}
	rows.Close()
	return grouped, nil
}

func loadOrderTicketsByOrderIDs(ctx context.Context, q queryRunner, orderIDs []uuid.UUID) (map[uuid.UUID][]Ticket, error) {
	const sqlTickets = `
		SELECT id, ticket_code, order_id, order_item_id, event_id, ticket_type_id, owner_id, seat_sequence, issued_at
		FROM tickets
		WHERE order_id = ANY($1)
		ORDER BY issued_at ASC, order_item_id ASC, seat_sequence ASC`
	rows, err := q.Query(ctx, sqlTickets, orderIDs)
	if err != nil {
		return nil, fmt.Errorf("querying order tickets: %w", err)
	}
	defer rows.Close()

	grouped := make(map[uuid.UUID][]Ticket, len(orderIDs))
	for rows.Next() {
		var tk Ticket
		if err := rows.Scan(&tk.ID, &tk.TicketCode, &tk.OrderID, &tk.OrderItemID, &tk.EventID, &tk.TicketTypeID, &tk.OwnerID, &tk.SeatSequence, &tk.IssuedAt); err != nil {
			return nil, fmt.Errorf("scanning order ticket: %w", err)
		}
		grouped[tk.OrderID] = append(grouped[tk.OrderID], tk)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating order tickets: %w", err)
	}
	rows.Close()
	return grouped, nil
}

func loadOrderLogs(ctx context.Context, q queryRunner, orderID uuid.UUID) ([]OrderLog, error) {
	const sqlLogs = `
		SELECT id, order_id, from_status, to_status, actor_id, actor_type, note, created_at
		FROM order_logs
		WHERE order_id = $1
		ORDER BY created_at ASC, id ASC`
	rows, err := q.Query(ctx, sqlLogs, orderID)
	if err != nil {
		return nil, fmt.Errorf("querying order logs: %w", err)
	}
	defer rows.Close()

	logs := make([]OrderLog, 0)
	for rows.Next() {
		var lg OrderLog
		if err := rows.Scan(&lg.ID, &lg.OrderID, &lg.FromStatus, &lg.ToStatus, &lg.ActorID, &lg.ActorType, &lg.Note, &lg.CreatedAt); err != nil {
			return nil, fmt.Errorf("scanning order log: %w", err)
		}
		logs = append(logs, lg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating order logs: %w", err)
	}
	rows.Close()
	return logs, nil
}
