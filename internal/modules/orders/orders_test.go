package orders

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/torikh42/treean/internal/contracts"
	"github.com/torikh42/treean/internal/platform/middleware"
	"github.com/torikh42/treean/internal/platform/server"
	"github.com/torikh42/treean/internal/shared"
)

func assertDomainErr(t *testing.T, err error, wantStatus int, wantCode string) {
	t.Helper()
	de, ok := errors.AsType[*shared.DomainError](err)
	if !ok {
		t.Fatalf("expected *shared.DomainError, got %T (%v)", err, err)
	}
	if de.HTTPStatus != wantStatus || de.Code != wantCode {
		t.Fatalf("got (%d, %q), want (%d, %q)", de.HTTPStatus, de.Code, wantStatus, wantCode)
	}
}

func TestOrder_CanPayAndCanCancel(t *testing.T) {
	t.Parallel()

	baseNow := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

	payCases := []struct {
		name     string
		order    *Order
		now      time.Time
		wantCode string
	}{
		{"waiting before deadline", &Order{ID: uuid.New(), Status: OrderStatusWaitingPayment, ExpiresAt: baseNow.Add(time.Minute)}, baseNow, ""},
		{"waiting exact boundary", &Order{ID: uuid.New(), Status: OrderStatusWaitingPayment, ExpiresAt: baseNow}, baseNow, ""},
		{"already paid replay", &Order{ID: uuid.New(), Status: OrderStatusPaid, ExpiresAt: baseNow.Add(-time.Minute)}, baseNow, ""},
		{"zero now", &Order{ID: uuid.New(), Status: OrderStatusWaitingPayment, ExpiresAt: baseNow}, time.Time{}, shared.ErrCodeInvalidOrderState},
		{"zero expires_at", &Order{ID: uuid.New(), Status: OrderStatusWaitingPayment}, baseNow, shared.ErrCodeInvalidOrderState},
		{"past expires_at", &Order{ID: uuid.New(), Status: OrderStatusWaitingPayment, ExpiresAt: baseNow.Add(-time.Second)}, baseNow, shared.ErrCodeOrderExpired},
		{"already expired", &Order{ID: uuid.New(), Status: OrderStatusExpired, ExpiresAt: baseNow.Add(-time.Minute)}, baseNow, shared.ErrCodeOrderExpired},
		{"cancelled", &Order{ID: uuid.New(), Status: OrderStatusCancelled, ExpiresAt: baseNow.Add(time.Minute)}, baseNow, shared.ErrCodeInvalidOrderState},
		{"nil order", nil, baseNow, shared.ErrCodeInvalidOrderState},
	}
	for _, tc := range payCases {
		t.Run("pay_"+tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.order.CanPay(tc.now)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			assertDomainErr(t, err, http.StatusConflict, tc.wantCode)
		})
	}

	cancelCases := []struct {
		name     string
		order    *Order
		now      time.Time
		wantCode string
	}{
		{"waiting before deadline", &Order{ID: uuid.New(), Status: OrderStatusWaitingPayment, ExpiresAt: baseNow.Add(time.Minute)}, baseNow, ""},
		{"waiting exact boundary", &Order{ID: uuid.New(), Status: OrderStatusWaitingPayment, ExpiresAt: baseNow}, baseNow, ""},
		{"paid order", &Order{ID: uuid.New(), Status: OrderStatusPaid, ExpiresAt: baseNow.Add(time.Minute)}, baseNow, shared.ErrCodeInvalidOrderState},
		{"cancelled order", &Order{ID: uuid.New(), Status: OrderStatusCancelled, ExpiresAt: baseNow.Add(time.Minute)}, baseNow, shared.ErrCodeInvalidOrderState},
		{"expired order", &Order{ID: uuid.New(), Status: OrderStatusExpired, ExpiresAt: baseNow.Add(-time.Minute)}, baseNow, shared.ErrCodeOrderExpired},
		{"past deadline", &Order{ID: uuid.New(), Status: OrderStatusWaitingPayment, ExpiresAt: baseNow.Add(-time.Second)}, baseNow, shared.ErrCodeOrderExpired},
		{"nil order", nil, baseNow, shared.ErrCodeInvalidOrderState},
	}
	for _, tc := range cancelCases {
		t.Run("cancel_"+tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.order.CanCancel(tc.now)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			assertDomainErr(t, err, http.StatusConflict, tc.wantCode)
		})
	}
}

func TestRepoHelpers_CheckoutAggregationTotalsAndOverflow(t *testing.T) {
	t.Parallel()

	idLow := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	idHigh := uuid.MustParse("ffffffff-ffff-ffff-ffff-ffffffffffff")

	if _, _, err := aggregateCheckoutItems(nil); err == nil {
		t.Fatal("expected error for empty items")
	}
	if _, _, err := aggregateCheckoutItems([]CheckoutItemInput{{TicketTypeID: idLow, Quantity: 3}, {TicketTypeID: idHigh, Quantity: 2}}); err == nil {
		t.Fatal("expected error for combined qty > 4")
	}

	items, totalQty, err := aggregateCheckoutItems([]CheckoutItemInput{
		{TicketTypeID: idHigh, Quantity: 1},
		{TicketTypeID: idLow, Quantity: 2},
		{TicketTypeID: idHigh, Quantity: 1},
	})
	if err != nil || totalQty != 4 || len(items) != 2 || items[0].TicketTypeID != idLow || items[1].Quantity != 2 {
		t.Fatalf("aggregateCheckoutItems = (%+v, %d, %v)", items, totalQty, err)
	}

	tiers := map[uuid.UUID]lockedTier{
		idLow:  {id: idLow, name: "Reguler", priceIDR: 150000, remaining: 5},
		idHigh: {id: idHigh, name: "VIP", priceIDR: 300000, remaining: 1},
	}
	_, _, err = computeCheckoutTotals(items, tiers)
	assertDomainErr(t, err, http.StatusConflict, shared.ErrCodeQuotaExhausted)

	tiers[idHigh] = lockedTier{id: idHigh, name: "VIP", priceIDR: 300000, remaining: 2}
	orderItems, totalAmount, err := computeCheckoutTotals(items, tiers)
	if err != nil || totalAmount != 900000 || len(orderItems) != 2 {
		t.Fatalf("computeCheckoutTotals = (%+v, %d, %v)", orderItems, totalAmount, err)
	}

	// Overflow guard check.
	if _, _, err := computeCheckoutTotals([]CheckoutItemInput{{TicketTypeID: idLow, Quantity: 2}}, map[uuid.UUID]lockedTier{
		idLow: {id: idLow, name: "Max", priceIDR: math.MaxInt64, remaining: 2},
	}); err == nil {
		t.Fatal("expected int64 overflow error")
	}
}

func TestRepoHelpers_IdempotencyInvoicesCodesAndFailureClassification(t *testing.T) {
	t.Parallel()

	if inv := formatInvoiceNumber(time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), 42); inv != "INV-2026-000042" {
		t.Fatalf("formatInvoiceNumber = %q, want INV-2026-000042", inv)
	}

	code, err := generateTicketCode(time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC))
	if err != nil || !regexp.MustCompile(`^TKT-261205-[0-9A-F]{10}$`).MatchString(code) {
		t.Fatalf("generateTicketCode = (%q, %v)", code, err)
	}

	if _, err := normalizeIdempotencyKey(strings.Repeat("x", 129)); err == nil {
		t.Fatal("expected validation error for >128 idempotency key")
	}
	if got, err := normalizeIdempotencyKey("  key-1  "); err != nil || got != "key-1" {
		t.Fatalf("normalizeIdempotencyKey = (%q, %v)", got, err)
	}
	if !isIdempotencyKeyConflict(&pgconn.PgError{Code: pgUniqueViolationSQLCode, ConstraintName: idempotencyIndexName}) {
		t.Fatal("expected idempotency index violation to match")
	}
	if clean := normalizeFailureReason("  gateway\x00 status: deny  "); clean != "gateway status: deny" {
		t.Fatalf("normalizeFailureReason = %q", clean)
	}
	now := time.Now().UTC()
	status, err := classifyFailureTransition(&Order{Status: OrderStatusWaitingPayment, ExpiresAt: now.Add(time.Minute)}, "gateway status: expire", now)
	if err != nil || status != OrderStatusExpired {
		t.Fatalf("classifyFailureTransition = (%q, %v), want EXPIRED", status, err)
	}
}

type mockOrderRepo struct {
	mu              sync.Mutex
	lastItems       []CheckoutItemInput
	lastKey         string
	lastCancelOrder uuid.UUID
	lastCancelBuyer uuid.UUID
	foundOrder      *Order
	buyerOrders     []Order
	replayResult    *CreateOrderResult
	confirmResult   *PaymentConfirmResult
	confirmErr      error
	failOutcome     string
	failEventID     uuid.UUID
	failErr         error
	expireCount     int
	touchedEvents   []uuid.UUID
	expireErr       error
	expireCalls     int
}

func (m *mockOrderRepo) CreateOrder(_ context.Context, eventID, buyerID uuid.UUID, items []CheckoutItemInput, _ time.Time) (*Order, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastItems = slices.Clone(items)
	return &Order{ID: uuid.New(), EventID: eventID, BuyerID: buyerID, Status: OrderStatusWaitingPayment}, nil
}

func (m *mockOrderRepo) CreateOrderIdempotent(_ context.Context, eventID, buyerID uuid.UUID, items []CheckoutItemInput, key string, _ time.Time) (*CreateOrderResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastItems = slices.Clone(items)
	m.lastKey = key
	if m.replayResult != nil {
		return m.replayResult, nil
	}
	return &CreateOrderResult{
		Order: &Order{ID: uuid.New(), EventID: eventID, BuyerID: buyerID, Status: OrderStatusWaitingPayment},
	}, nil
}

func (m *mockOrderRepo) CancelOrder(_ context.Context, orderID, buyerID uuid.UUID, _ time.Time) (*Order, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastCancelOrder = orderID
	m.lastCancelBuyer = buyerID
	return &Order{ID: orderID, EventID: uuid.New(), BuyerID: buyerID, Status: OrderStatusCancelled}, nil
}

func (m *mockOrderRepo) ConfirmPayment(_ context.Context, _ uuid.UUID, _ int64, _ time.Time) (*PaymentConfirmResult, error) {
	if m.confirmErr != nil {
		return nil, m.confirmErr
	}
	return m.confirmResult, nil
}

func (m *mockOrderRepo) FailPayment(ctx context.Context, orderID uuid.UUID, reason string, now time.Time) (string, error) {
	out, _, err := m.FailPaymentWithEvent(ctx, orderID, reason, now)
	return out, err
}

func (m *mockOrderRepo) FailPaymentWithEvent(_ context.Context, _ uuid.UUID, _ string, _ time.Time) (string, uuid.UUID, error) {
	return m.failOutcome, m.failEventID, m.failErr
}

func (m *mockOrderRepo) ExpireDueOrders(ctx context.Context, eventID *uuid.UUID, limit int, actorType string, now time.Time) (int, error) {
	c, _, err := m.ExpireDueOrdersWithEvents(ctx, eventID, limit, actorType, now)
	return c, err
}

func (m *mockOrderRepo) ExpireDueOrdersWithEvents(_ context.Context, _ *uuid.UUID, _ int, _ string, _ time.Time) (int, []uuid.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireCalls++
	return m.expireCount, m.touchedEvents, m.expireErr
}

func (m *mockOrderRepo) FindByID(context.Context, uuid.UUID) (*Order, error) {
	return m.foundOrder, nil
}

func (m *mockOrderRepo) ListByBuyer(context.Context, uuid.UUID) ([]Order, error) {
	return m.buyerOrders, nil
}

type stubEventLookup struct {
	ev  *contracts.EventSummary
	err error
}

func (s *stubEventLookup) GetEvent(context.Context, uuid.UUID) (*contracts.EventSummary, error) {
	return s.ev, s.err
}

type stubCacheInvalidator struct {
	mu    sync.Mutex
	calls int
	ids   []uuid.UUID
}

func (s *stubCacheInvalidator) InvalidateEvents(_ context.Context, eventIDs ...uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.ids = append(s.ids, eventIDs...)
}

func TestOrderService_GuardsIdempotencyAndOwnership(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	buyerID := uuid.New()
	otherBuyer := uuid.New()
	orgID := uuid.New()
	otherOrg := uuid.New()
	evID := uuid.New()
	tierLow := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	tierHigh := uuid.MustParse("ffffffff-ffff-ffff-ffff-ffffffffffff")

	var nilSvc *Service
	if _, err := nilSvc.CreateOrder(ctx, shared.Actor{ID: buyerID, Role: shared.RoleBuyer}, CreateOrderInput{}); err == nil {
		t.Fatal("expected nil CreateOrder error")
	}

	ordRepo := &mockOrderRepo{
		foundOrder:  &Order{ID: uuid.New(), EventID: evID, BuyerID: buyerID, Status: OrderStatusWaitingPayment},
		buyerOrders: []Order{{ID: uuid.New(), EventID: evID, BuyerID: buyerID}},
	}
	cache := &stubCacheInvalidator{}
	evLookup := &stubEventLookup{ev: &contracts.EventSummary{ID: evID, OrganizerID: orgID}}
	svc := NewService(ordRepo, evLookup).WithCache(cache)

	buyerActor := shared.Actor{ID: buyerID, Role: shared.RoleBuyer}
	_, err := svc.CreateOrderWithResult(ctx, buyerActor, CreateOrderInput{
		EventID:        evID,
		IdempotencyKey: strings.Repeat("k", 129),
		Items:          []CheckoutItemInput{{TicketTypeID: tierLow, Quantity: 1}},
	})
	assertDomainErr(t, err, http.StatusUnprocessableEntity, shared.ErrCodeValidation)

	res, err := svc.CreateOrderWithResult(ctx, buyerActor, CreateOrderInput{
		EventID:        evID,
		IdempotencyKey: "  key-1  ",
		Items: []CheckoutItemInput{
			{TicketTypeID: tierHigh, Quantity: 1},
			{TicketTypeID: tierLow, Quantity: 2},
			{TicketTypeID: tierHigh, Quantity: 1},
		},
	})
	if err != nil || res.IdempotentReplay || ordRepo.lastKey != "key-1" || cache.calls != 1 {
		t.Fatalf("unexpected CreateOrderWithResult: res=%+v err=%v lastKey=%q cacheCalls=%d", res, err, ordRepo.lastKey, cache.calls)
	}
	if len(ordRepo.lastItems) != 2 || ordRepo.lastItems[0].TicketTypeID != tierLow || ordRepo.lastItems[1].Quantity != 2 {
		t.Fatalf("items not normalized/sorted: %+v", ordRepo.lastItems)
	}

	// Idempotent replay skips cache invalidation.
	ordRepo.replayResult = &CreateOrderResult{Order: res.Order, IdempotentReplay: true}
	res2, err := svc.CreateOrderWithResult(ctx, buyerActor, CreateOrderInput{
		EventID: evID, IdempotencyKey: "key-1", Items: []CheckoutItemInput{{TicketTypeID: tierLow, Quantity: 1}},
	})
	if err != nil || !res2.IdempotentReplay || cache.calls != 1 {
		t.Fatalf("expected replay without extra cache invalidation: res2=%+v cacheCalls=%d", res2, cache.calls)
	}

	// Ownership checks for buyer and organizer.
	_, err = svc.GetOrder(ctx, shared.Actor{ID: otherBuyer, Role: shared.RoleBuyer}, ordRepo.foundOrder.ID)
	assertDomainErr(t, err, http.StatusForbidden, shared.ErrCodeForbidden)
	_, err = svc.GetOrder(ctx, shared.Actor{ID: otherOrg, Role: shared.RoleOrganizer}, ordRepo.foundOrder.ID)
	assertDomainErr(t, err, http.StatusForbidden, shared.ErrCodeForbidden)
	gotOrg, err := svc.GetOrder(ctx, shared.Actor{ID: orgID, Role: shared.RoleOrganizer}, ordRepo.foundOrder.ID)
	if err != nil || gotOrg.ID != ordRepo.foundOrder.ID {
		t.Fatalf("organizer GetOrder = (%+v, %v)", gotOrg, err)
	}
}

func TestContractAdapter_PreservesDomainErrorsAndSummary(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	evID := uuid.New()
	oid := uuid.New()
	repo := &mockOrderRepo{
		foundOrder: &Order{
			ID:             oid,
			InvoiceNumber:  "INV-2026-000001",
			EventID:        evID,
			BuyerID:        uuid.New(),
			TotalTickets:   2,
			TotalAmountIDR: 300000,
			Status:         OrderStatusPaid,
			Tickets:        []Ticket{{ID: uuid.New(), TicketCode: "TKT-261205-AABBCCDD11", SeatSequence: 1}},
		},
		confirmErr:  shared.NewOrderExpiredError("expired"),
		failOutcome: outcomeProcessedFailed,
		failEventID: evID,
		expireCount: 3,
		touchedEvents: []uuid.UUID{
			evID,
		},
	}
	adapter := NewContractAdapter(repo)

	summary, err := adapter.GetOrder(ctx, oid)
	if err != nil || summary == nil || summary.Status != "PAID" || len(summary.Tickets) != 1 {
		t.Fatalf("GetOrder = (%+v, %v)", summary, err)
	}
	_, err = adapter.ConfirmPayment(ctx, contracts.ConfirmPaymentRequest{OrderID: oid, GrossAmount: 300000, Now: time.Now().UTC()})
	assertDomainErr(t, err, http.StatusConflict, shared.ErrCodeOrderExpired)

	failRes, err := adapter.FailPayment(ctx, contracts.FailPaymentRequest{OrderID: oid, Reason: "deny", Now: time.Now().UTC()})
	if err != nil || failRes.Outcome != outcomeProcessedFailed || failRes.EventID != evID {
		t.Fatalf("FailPayment = (%+v, %v)", failRes, err)
	}

	expRes, err := adapter.ExpireDueOrders(ctx, contracts.ExpireDueOrdersRequest{Limit: 50, ActorType: actorTypeLazyCheck, Now: time.Now().UTC()})
	if err != nil || expRes.ExpiredCount != 3 || len(expRes.TouchedEventIDs) != 1 {
		t.Fatalf("ExpireDueOrders = (%+v, %v)", expRes, err)
	}
}

func TestOrdersModule_HTTPRoutesAndIdempotentReplayHeader(t *testing.T) {
	t.Parallel()

	buyerID := uuid.New()
	evID := uuid.New()
	tierID := uuid.New()
	repo := &mockOrderRepo{}
	svc := NewService(repo, &stubEventLookup{ev: &contracts.EventSummary{ID: evID}})
	mod := &Module{
		repo:    nil,
		service: svc,
		handler: NewHandler(svc, nil),
		adapter: NewContractAdapter(repo),
	}

	r := server.NewRouter(server.RouterDeps{
		Authenticator: staticAuth{actor: shared.Actor{ID: buyerID, Role: shared.RoleBuyer}},
		Modules:       []server.RouteRegistrar{mod},
	})

	payload := `{"event_id":"` + evID.String() + `","items":[{"ticket_type_id":"` + tierID.String() + `","quantity":2}]}`
	req1 := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/orders", strings.NewReader(payload))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Authorization", "Bearer tok")
	req1.Header.Set("Idempotency-Key", "idem-1")
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusCreated || rec1.Header().Get("Idempotent-Replay") != "" {
		t.Fatalf("first create = (%d, replay=%q, body=%s)", rec1.Code, rec1.Header().Get("Idempotent-Replay"), rec1.Body.String())
	}

	var created Order
	if err := json.Unmarshal(rec1.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created order: %v", err)
	}
	repo.replayResult = &CreateOrderResult{Order: &created, IdempotentReplay: true}

	req2 := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/orders", strings.NewReader(payload))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer tok")
	req2.Header.Set("Idempotency-Key", "idem-1")
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusCreated || rec2.Header().Get("Idempotent-Replay") != "true" {
		t.Fatalf("replayed create = (%d, replay=%q)", rec2.Code, rec2.Header().Get("Idempotent-Replay"))
	}
}

type staticAuth struct {
	actor shared.Actor
}

func (s staticAuth) ParseJWT(context.Context, string) (shared.Actor, error) {
	return s.actor, nil
}

var _ middleware.Authenticator = staticAuth{}
