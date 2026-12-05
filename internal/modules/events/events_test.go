package events

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/torikh42/treean/internal/contracts"
	"github.com/torikh42/treean/internal/platform/middleware"
	platformredis "github.com/torikh42/treean/internal/platform/redis"
	"github.com/torikh42/treean/internal/platform/server"
	"github.com/torikh42/treean/internal/shared"
)

type mockEventRepo struct {
	mu             sync.Mutex
	events         map[uuid.UUID]*Event
	tiers          map[uuid.UUID]*TicketType
	tierHasOrders  map[uuid.UUID]bool
	eventHasOrders map[uuid.UUID]bool
	createErr      error
	listErr        error
	findErr        error
	updateErr      error
	deleteErr      error
}

func newMockEventRepo() *mockEventRepo {
	return &mockEventRepo{
		events:         make(map[uuid.UUID]*Event),
		tiers:          make(map[uuid.UUID]*TicketType),
		tierHasOrders:  make(map[uuid.UUID]bool),
		eventHasOrders: make(map[uuid.UUID]bool),
	}
}

func (m *mockEventRepo) CreateWithTiers(_ context.Context, ev *Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.createErr != nil {
		return m.createErr
	}
	clone := *ev
	clone.TicketTypes = slices.Clone(ev.TicketTypes)
	for i := range clone.TicketTypes {
		tt := clone.TicketTypes[i]
		m.tiers[tt.ID] = &tt
	}
	m.events[ev.ID] = &clone
	return nil
}

func (m *mockEventRepo) ListAll(_ context.Context) ([]Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listErr != nil {
		return nil, m.listErr
	}
	out := make([]Event, 0, len(m.events))
	for _, ev := range m.events {
		out = append(out, m.snapshotLocked(ev))
	}
	return out, nil
}

func (m *mockEventRepo) ListByOrganizer(_ context.Context, organizerID uuid.UUID) ([]Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listErr != nil {
		return nil, m.listErr
	}
	out := make([]Event, 0)
	for _, ev := range m.events {
		if ev.OrganizerID == organizerID {
			out = append(out, m.snapshotLocked(ev))
		}
	}
	return out, nil
}

func (m *mockEventRepo) FindByID(_ context.Context, id uuid.UUID) (*Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.findErr != nil {
		return nil, m.findErr
	}
	ev, ok := m.events[id]
	if !ok {
		return nil, shared.NewDomainError(http.StatusNotFound, shared.ErrCodeEventNotFound, "event not found")
	}
	snap := m.snapshotLocked(ev)
	return &snap, nil
}

func (m *mockEventRepo) UpdateWithTiers(_ context.Context, organizerID uuid.UUID, ev *Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.updateErr != nil {
		return m.updateErr
	}
	stored, ok := m.events[ev.ID]
	if !ok {
		return shared.NewDomainError(http.StatusNotFound, shared.ErrCodeEventNotFound, "event not found")
	}
	if stored.OrganizerID != organizerID {
		return shared.NewDomainError(http.StatusForbidden, shared.ErrCodeForbidden, "cannot modify another organizer's event")
	}

	existing := make(map[uuid.UUID]TicketType, len(stored.TicketTypes))
	for _, tt := range stored.TicketTypes {
		if live, ok := m.tiers[tt.ID]; ok {
			existing[tt.ID] = *live
		} else {
			existing[tt.ID] = tt
		}
	}

	kept := make(map[uuid.UUID]struct{}, len(ev.TicketTypes))
	updated := make([]TicketType, len(ev.TicketTypes))
	for i, tt := range ev.TicketTypes {
		if tt.ID == uuid.Nil {
			tt.ID = uuid.New()
			tt.EventID = stored.ID
			tt.RemainingQuota = tt.TotalQuota
			updated[i] = tt
			continue
		}
		prev, exists := existing[tt.ID]
		if !exists {
			return shared.NewDomainError(http.StatusNotFound, shared.ErrCodeTicketTypeNotFound, "ticket type not found for event")
		}
		soldOrHeld := prev.TotalQuota - prev.RemainingQuota
		if tt.TotalQuota < soldOrHeld {
			return shared.NewDomainError(http.StatusConflict, shared.ErrCodeQuotaConflict, "total_quota below sold/held")
		}
		tt.EventID = stored.ID
		tt.RemainingQuota = tt.TotalQuota - soldOrHeld
		kept[tt.ID] = struct{}{}
		updated[i] = tt
	}

	for id := range existing {
		if _, ok := kept[id]; !ok {
			if m.tierHasOrders[id] {
				return shared.NewDomainError(http.StatusConflict, shared.ErrCodeTierHasOrders, "cannot remove tier with orders")
			}
			delete(m.tiers, id)
		}
	}
	for i := range updated {
		tt := updated[i]
		m.tiers[tt.ID] = &tt
	}
	stored.Title = ev.Title
	stored.Description = ev.Description
	stored.Venue = ev.Venue
	stored.EventDate = ev.EventDate
	stored.TicketTypes = updated
	*ev = m.snapshotLocked(stored)
	return nil
}

func (m *mockEventRepo) DeleteUnused(_ context.Context, organizerID, eventID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.deleteErr != nil {
		return m.deleteErr
	}
	stored, ok := m.events[eventID]
	if !ok {
		return shared.NewDomainError(http.StatusNotFound, shared.ErrCodeEventNotFound, "event not found")
	}
	if stored.OrganizerID != organizerID {
		return shared.NewDomainError(http.StatusForbidden, shared.ErrCodeForbidden, "cannot delete another organizer's event")
	}
	if m.eventHasOrders[eventID] {
		return shared.NewDomainError(http.StatusConflict, shared.ErrCodeEventHasOrders, "cannot delete event with existing orders")
	}
	delete(m.events, eventID)
	return nil
}

func (m *mockEventRepo) snapshotLocked(ev *Event) Event {
	snap := *ev
	snap.TicketTypes = make([]TicketType, len(ev.TicketTypes))
	for i, tt := range ev.TicketTypes {
		if live, ok := m.tiers[tt.ID]; ok {
			snap.TicketTypes[i] = *live
		} else {
			snap.TicketTypes[i] = tt
		}
	}
	return snap
}

type stubExpiryClient struct {
	mu         sync.Mutex
	calls      []contracts.ExpireDueOrdersRequest
	expiredCnt int
	touchedIDs []uuid.UUID
	err        error
}

func (s *stubExpiryClient) ExpireDueOrders(_ context.Context, req contracts.ExpireDueOrdersRequest) (*contracts.ExpireDueOrdersResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, req)
	if s.err != nil {
		return nil, s.err
	}
	return &contracts.ExpireDueOrdersResponse{
		ExpiredCount:    s.expiredCnt,
		TouchedEventIDs: s.touchedIDs,
	}, nil
}

type stubEventCache struct {
	mu          sync.Mutex
	catalog     []Event
	hasCatalog  bool
	details     map[uuid.UUID]*Event
	invalidated []uuid.UUID
	invCalls    int
}

func (c *stubEventCache) GetEventsCatalog(context.Context) ([]Event, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasCatalog {
		return nil, false
	}
	return c.catalog, true
}

func (c *stubEventCache) SetEventsCatalog(_ context.Context, events []Event, _ time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.catalog = events
	c.hasCatalog = true
}

func (c *stubEventCache) GetEventDetail(_ context.Context, eventID uuid.UUID) (*Event, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.details == nil {
		return nil, false
	}
	ev, ok := c.details[eventID]
	return ev, ok
}

func (c *stubEventCache) SetEventDetail(_ context.Context, ev *Event, _ time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.details == nil {
		c.details = make(map[uuid.UUID]*Event)
	}
	c.details[ev.ID] = ev
}

func (c *stubEventCache) InvalidateEvents(_ context.Context, eventIDs ...uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.invCalls++
	c.hasCatalog = false
	for _, id := range eventIDs {
		delete(c.details, id)
		c.invalidated = append(c.invalidated, id)
	}
}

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

func TestTicketType_ValidateAndRepoErrorMappers(t *testing.T) {
	t.Parallel()

	invalidTiers := []TicketType{
		{Name: " ", PriceIDR: 100, TotalQuota: 10, RemainingQuota: 10},
		{Name: "VIP", PriceIDR: -1, TotalQuota: 10, RemainingQuota: 10},
		{Name: "VIP", PriceIDR: maxSafeTicketPriceIDR + 1, TotalQuota: 10, RemainingQuota: 10},
		{Name: "VIP", PriceIDR: 100, TotalQuota: 0, RemainingQuota: 0},
		{Name: "VIP", PriceIDR: 100, TotalQuota: 10, RemainingQuota: -1},
		{Name: "VIP", PriceIDR: 100, TotalQuota: 10, RemainingQuota: 11},
	}
	for _, tt := range invalidTiers {
		assertDomainErr(t, tt.Validate(), http.StatusUnprocessableEntity, shared.ErrCodeValidation)
	}

	valid := TicketType{Name: "VIP", PriceIDR: 150000, TotalQuota: 10, RemainingQuota: 10}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid.Validate() error = %v", err)
	}

	fkErr := mapEventCreateError(fmt.Errorf("tx: %w", &pgconn.PgError{Code: "23503", ConstraintName: eventsOrganizerFKConstraint}))
	assertDomainErr(t, fkErr, http.StatusUnauthorized, shared.ErrCodeUnauthorized)

	dupTierErr := mapTicketTypeCreateError(&pgconn.PgError{Code: "23505", ConstraintName: ticketTypesLowerNameIndex})
	assertDomainErr(t, dupTierErr, http.StatusUnprocessableEntity, shared.ErrCodeValidation)
}

func TestEventCache_FailOpenWhenRedisDisabled(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	id := uuid.New()
	var nilCache *EventCache
	if _, ok := nilCache.GetEventsCatalog(ctx); ok {
		t.Fatal("expected nil cache catalog miss")
	}
	nilCache.SetEventsCatalog(ctx, []Event{{ID: id}}, time.Second)
	nilCache.SetEventDetail(ctx, &Event{ID: id}, time.Second)
	nilCache.InvalidateEvents(ctx, id)

	disabled := NewEventCache((*platformredis.Client)(nil))
	if _, ok := disabled.GetEventDetail(ctx, id); ok {
		t.Fatal("expected disabled cache detail miss")
	}
}

func seedEventForServiceTest(t *testing.T, svc *Service, org shared.Actor, future time.Time) *Event {
	t.Helper()

	ev, err := svc.CreateEvent(t.Context(), org, CreateEventInput{
		Title: "  Go Conf  ", Description: "  Annual  ", Venue: "  Jakarta  ", EventDate: future,
		TicketTypes: []CreateTierInput{
			{Name: "Reguler", PriceIDR: 100000, TotalQuota: 50},
			{Name: "VIP", PriceIDR: 250000, TotalQuota: 20},
		},
	})
	if err != nil {
		t.Fatalf("CreateEvent failed: %v", err)
	}
	return ev
}

func TestEventService_CreateValidationAndCacheInvalidation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	org1 := shared.Actor{ID: uuid.New(), Role: shared.RoleOrganizer}
	buyer := shared.Actor{ID: uuid.New(), Role: shared.RoleBuyer}
	future := time.Now().UTC().Add(48 * time.Hour)

	evRepo := newMockEventRepo()
	cache := &stubEventCache{}
	svc := NewService(evRepo, &stubExpiryClient{}).WithCache(cache, 3*time.Second)

	_, err := svc.CreateEvent(ctx, buyer, CreateEventInput{Title: "Conf", Venue: "Hall", EventDate: future})
	assertDomainErr(t, err, http.StatusForbidden, shared.ErrCodeForbidden)

	_, err = svc.CreateEvent(ctx, org1, CreateEventInput{
		Title: "Conf", Venue: "Hall", EventDate: future,
		TicketTypes: []CreateTierInput{{Name: "VIP", PriceIDR: 100, TotalQuota: 5}, {Name: " vip ", PriceIDR: 200, TotalQuota: 5}},
	})
	assertDomainErr(t, err, http.StatusUnprocessableEntity, shared.ErrCodeValidation)

	ev1 := seedEventForServiceTest(t, svc, org1, future)
	if ev1.Title != "Go Conf" || cache.invCalls != 1 {
		t.Fatalf("unexpected CreateEvent outcome: title=%q invCalls=%d", ev1.Title, cache.invCalls)
	}
}

func TestEventService_ListAndGetLazyExpiryWithCache(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	org1 := shared.Actor{ID: uuid.New(), Role: shared.RoleOrganizer}
	future := time.Now().UTC().Add(48 * time.Hour)

	evRepo := newMockEventRepo()
	expClient := &stubExpiryClient{}
	cache := &stubEventCache{}
	svc := NewService(evRepo, expClient).WithCache(cache, 3*time.Second)
	ev1 := seedEventForServiceTest(t, svc, org1, future)

	// ListEvents miss -> lazy expiry + DB + populate cache.
	list, err := svc.ListEvents(ctx)
	if err != nil || len(list) != 1 || !cache.hasCatalog {
		t.Fatalf("ListEvents = (%d, %v) hasCatalog=%v", len(list), err, cache.hasCatalog)
	}
	if len(expClient.calls) != 1 || expClient.calls[0].ActorType != lazyExpiryActorType || expClient.calls[0].Limit != lazyExpiryBatchLimit {
		t.Fatalf("unexpected lazy expiry call: %+v", expClient.calls)
	}

	// ListEvents hit serves from cache even if DB fails.
	evRepo.listErr = errors.New("db down")
	cachedList, err := svc.ListEvents(ctx)
	if err != nil || len(cachedList) != 1 {
		t.Fatalf("expected cached ListEvents hit while DB down, got (%d, %v)", len(cachedList), err)
	}
	evRepo.listErr = nil

	// GetEvent miss -> lazy expiry scoped to ev1.ID -> populate detail cache.
	gotEv, err := svc.GetEvent(ctx, ev1.ID)
	if err != nil || gotEv.ID != ev1.ID {
		t.Fatalf("GetEvent = (%v, %v)", gotEv, err)
	}
	if len(expClient.calls) != 2 || expClient.calls[1].EventID == nil || *expClient.calls[1].EventID != ev1.ID {
		t.Fatalf("unexpected scoped expiry call: %+v", expClient.calls)
	}
}

func TestEventService_UpdateDeleteAndLookupAdapter(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	org1 := shared.Actor{ID: uuid.New(), Role: shared.RoleOrganizer}
	org2 := shared.Actor{ID: uuid.New(), Role: shared.RoleOrganizer}
	future := time.Now().UTC().Add(48 * time.Hour)

	evRepo := newMockEventRepo()
	svc := NewService(evRepo, &stubExpiryClient{}).WithCache(&stubEventCache{}, 3*time.Second)
	ev1 := seedEventForServiceTest(t, svc, org1, future)

	regID := ev1.TicketTypes[0].ID
	vipID := ev1.TicketTypes[1].ID
	evRepo.mu.Lock()
	evRepo.tiers[regID].RemainingQuota = 45
	evRepo.tierHasOrders[regID] = true
	evRepo.eventHasOrders[ev1.ID] = true
	evRepo.mu.Unlock()

	_, err := svc.UpdateEvent(ctx, org1, ev1.ID, UpdateEventInput{
		Title: "Org1 Updated", Venue: "Hall B", EventDate: future,
		TicketTypes: []UpdateTierInput{
			{ID: &regID, Name: "Reguler", PriceIDR: 100000, TotalQuota: 4},
			{ID: &vipID, Name: "VIP", PriceIDR: 250000, TotalQuota: 20},
		},
	})
	assertDomainErr(t, err, http.StatusConflict, shared.ErrCodeQuotaConflict)

	_, err = svc.UpdateEvent(ctx, org2, ev1.ID, UpdateEventInput{
		Title: "Hijack", Venue: "Hall", EventDate: future,
		TicketTypes: []UpdateTierInput{
			{ID: &regID, Name: "Reguler", PriceIDR: 100, TotalQuota: 60},
			{ID: &vipID, Name: "VIP", PriceIDR: 200, TotalQuota: 20},
		},
	})
	assertDomainErr(t, err, http.StatusForbidden, shared.ErrCodeForbidden)

	updated, err := svc.UpdateEvent(ctx, org1, ev1.ID, UpdateEventInput{
		Title: "Org1 Updated", Venue: "Hall B", EventDate: future,
		TicketTypes: []UpdateTierInput{
			{ID: &regID, Name: "Reguler Plus", PriceIDR: 120000, TotalQuota: 60},
			{Name: "VVIP", PriceIDR: 500000, TotalQuota: 10},
		},
	})
	if err != nil || updated.TicketTypes[0].RemainingQuota != 55 {
		t.Fatalf("UpdateEvent failed: (%+v, %v)", updated, err)
	}

	// LookupAdapter translates event into contracts.EventSummary.
	lookup := NewLookupAdapter(evRepo)
	summary, err := lookup.GetEvent(ctx, ev1.ID)
	if err != nil || summary == nil || summary.OrganizerID != org1.ID || len(summary.TicketTypes) != 2 {
		t.Fatalf("LookupAdapter.GetEvent = (%+v, %v)", summary, err)
	}

	// DeleteEvent rejects events with existing orders.
	assertDomainErr(t, svc.DeleteEvent(ctx, org1, ev1.ID), http.StatusConflict, shared.ErrCodeEventHasOrders)
}

func TestEventsModule_HTTPRoutes(t *testing.T) {
	t.Parallel()

	repo := newMockEventRepo()
	svc := NewService(repo, &stubExpiryClient{})
	orgID := uuid.New()
	mod := &Module{
		repo:    nil,
		service: svc,
		handler: NewHandler(svc, nil),
		lookup:  NewLookupAdapter(repo),
	}

	r := server.NewRouter(server.RouterDeps{
		Authenticator: staticAuth{actor: shared.Actor{ID: orgID, Role: shared.RoleOrganizer}},
		Modules:       []server.RouteRegistrar{mod},
	})

	createPayload := `{"title":"Rock Fest","venue":"Stadium","event_date":"2026-12-20T12:00:00Z","ticket_types":[{"name":"Reg","price_idr":100000,"total_quota":50},{"name":"VIP","price_idr":250000,"total_quota":20}]}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/events", strings.NewReader(createPayload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer ok")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/events status = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}

	listRec := httptest.NewRecorder()
	r.ServeHTTP(listRec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/events", nil))
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), "Rock Fest") {
		t.Fatalf("GET /api/v1/events = (%d, %s)", listRec.Code, listRec.Body.String())
	}
}

type staticAuth struct {
	actor shared.Actor
}

func (s staticAuth) ParseJWT(context.Context, string) (shared.Actor, error) {
	return s.actor, nil
}

var _ middleware.Authenticator = staticAuth{}
