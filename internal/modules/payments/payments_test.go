package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/torikh42/treean/internal/contracts"
	"github.com/torikh42/treean/internal/platform/middleware"
	"github.com/torikh42/treean/internal/platform/security"
	"github.com/torikh42/treean/internal/platform/server"
	"github.com/torikh42/treean/internal/shared"
)

type mockWebhookRepo struct {
	mu     sync.Mutex
	logged []*PaymentWebhook
	logErr error
}

func (m *mockWebhookRepo) LogDelivery(_ context.Context, w *PaymentWebhook) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.logErr != nil {
		return m.logErr
	}
	cp := *w
	m.logged = append(m.logged, &cp)
	return nil
}

type mockOrderPaymentClient struct {
	order      *contracts.OrderSummary
	getErr     error
	confirmRes *contracts.ConfirmPaymentResponse
	confirmErr error
	failRes    *contracts.FailPaymentResponse
	failErr    error
	lastFail   contracts.FailPaymentRequest
}

func (m *mockOrderPaymentClient) GetOrder(context.Context, uuid.UUID) (*contracts.OrderSummary, error) {
	return m.order, m.getErr
}

func (m *mockOrderPaymentClient) ConfirmPayment(context.Context, contracts.ConfirmPaymentRequest) (*contracts.ConfirmPaymentResponse, error) {
	if m.confirmErr != nil {
		return nil, m.confirmErr
	}
	return m.confirmRes, nil
}

func (m *mockOrderPaymentClient) FailPayment(_ context.Context, req contracts.FailPaymentRequest) (*contracts.FailPaymentResponse, error) {
	m.lastFail = req
	if m.failErr != nil {
		return nil, m.failErr
	}
	return m.failRes, nil
}

type mockEventLookup struct {
	ev  *contracts.EventSummary
	err error
}

func (m *mockEventLookup) GetEvent(context.Context, uuid.UUID) (*contracts.EventSummary, error) {
	return m.ev, m.err
}

type spyCacheInvalidator struct {
	mu    sync.Mutex
	calls int
	ids   []uuid.UUID
}

func (s *spyCacheInvalidator) InvalidateEvents(_ context.Context, eventIDs ...uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.ids = append(s.ids, eventIDs...)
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

func TestNormalizeWebhookPayload_JSONBProtection(t *testing.T) {
	t.Parallel()

	if got := string(normalizeWebhookPayload([]byte("  \t "))); got != "{}" {
		t.Fatalf("empty payload = %q, want {}", got)
	}
	valid := []byte(`{"order_id":"123","gross_amount":1000}`)
	if got := string(normalizeWebhookPayload(valid)); got != string(valid) {
		t.Fatalf("valid JSON altered: %s", got)
	}

	dirty := []byte("bad-\x00-\xff-\\u0000-payload")
	normalized := normalizeWebhookPayload(dirty)
	if !json.Valid(normalized) || !utf8.Valid(normalized) || strings.Contains(string(normalized), `\u0000`) {
		t.Fatalf("normalized payload unsafe for Postgres JSONB: %s", normalized)
	}
}

func TestPaymentService_WebhookAuthAndOrderValidation(t *testing.T) {
	t.Parallel()

	const secret = "webhook-test-secret"
	var nilSvc *Service
	if _, err := nilSvc.ProcessWebhook(t.Context(), WebhookInput{}); err == nil {
		t.Fatal("expected nil receiver error")
	}

	noSecretSvc := NewService(&mockOrderPaymentClient{}, &mockWebhookRepo{}, &mockEventLookup{}, "")
	_, err := noSecretSvc.ProcessWebhook(t.Context(), WebhookInput{
		OrderID: uuid.NewString(), StatusCode: "200", GrossAmount: 1000, SignatureKey: "abc",
	})
	assertDomainErr(t, err, http.StatusUnauthorized, shared.ErrCodeUnauthorizedWebhook)

	whRepo := &mockWebhookRepo{}
	svc := NewService(&mockOrderPaymentClient{}, whRepo, &mockEventLookup{}, secret)

	_, err = svc.ProcessWebhook(t.Context(), WebhookInput{
		OrderID: uuid.NewString(), StatusCode: "200", GrossAmount: 1000, SignatureKey: "wrong",
	})
	assertDomainErr(t, err, http.StatusUnauthorized, shared.ErrCodeUnauthorizedWebhook)
	if len(whRepo.logged) != 1 || whRepo.logged[0].Outcome != OutcomeSignatureInvalid {
		t.Fatalf("unexpected invalid sig log: %+v", whRepo.logged)
	}

	for _, badOrderID := range []string{"not-a-uuid", uuid.Nil.String()} {
		sig := security.ComputeSHA512Signature(badOrderID, "200", 1000, secret)
		_, badErr := svc.ProcessWebhook(t.Context(), WebhookInput{
			OrderID: badOrderID, StatusCode: "200", GrossAmount: 1000, TransactionStatus: "settlement", SignatureKey: sig, RawPayload: []byte(" "),
		})
		assertDomainErr(t, badErr, http.StatusNotFound, shared.ErrCodeOrderNotFound)
	}
	if whRepo.logged[1].Outcome != OutcomeOrderNotFound || whRepo.logged[2].Outcome != OutcomeOrderNotFound || whRepo.logged[2].ParsedOrderID != nil {
		t.Fatalf("unexpected bad order_id logs: %+v", whRepo.logged)
	}
}

func TestPaymentService_SettlementOutcomesAndCacheInvalidation(t *testing.T) {
	t.Parallel()

	const secret = "webhook-settlement-secret"
	orderID := uuid.New()
	eventID := uuid.New()

	cases := []struct {
		name           string
		confirmRes     *contracts.ConfirmPaymentResponse
		confirmErr     error
		grossAmount    int64
		wantErrCode    string
		wantHTTPStatus int
		wantOutcome    WebhookOutcome
		wantRefund     bool
		wantCacheInv   int
	}{
		{
			name:         "paid success invalidates cache",
			confirmRes:   &contracts.ConfirmPaymentResponse{Order: &contracts.OrderSummary{ID: orderID, EventID: eventID, Status: "PAID"}},
			grossAmount:  300000,
			wantOutcome:  OutcomeProcessedPaid,
			wantCacheInv: 1,
		},
		{
			name:         "duplicate replay skips cache invalidation",
			confirmRes:   &contracts.ConfirmPaymentResponse{Order: &contracts.OrderSummary{ID: orderID, EventID: eventID, Status: "PAID"}, IdempotentReplay: true},
			grossAmount:  300000,
			wantOutcome:  OutcomeIgnoredDuplicate,
			wantCacheInv: 0,
		},
		{
			name:           "negative gross amount rejected before ConfirmPayment",
			grossAmount:    -100,
			wantErrCode:    shared.ErrCodePaymentAmountMismatch,
			wantHTTPStatus: http.StatusBadRequest,
			wantOutcome:    OutcomeAmountMismatch,
		},
		{
			name:           "expired order logs refund flag and invalidates cache",
			confirmErr:     shared.NewOrderExpiredError("expired"),
			grossAmount:    300000,
			wantErrCode:    shared.ErrCodeOrderExpired,
			wantHTTPStatus: http.StatusConflict,
			wantOutcome:    OutcomeRejectedLateExpired,
			wantRefund:     true,
			wantCacheInv:   1,
		},
		{
			name:           "cancelled order capture logs refund flag",
			confirmErr:     shared.NewInvalidOrderStateError("order was cancelled"),
			grossAmount:    300000,
			wantErrCode:    shared.ErrCodeInvalidOrderState,
			wantHTTPStatus: http.StatusConflict,
			wantOutcome:    OutcomeRejectedLateExpired,
			wantRefund:     true,
		},
		{
			name:           "amount mismatch error",
			confirmErr:     shared.NewPaymentAmountMismatchError("mismatch"),
			grossAmount:    300000,
			wantErrCode:    shared.ErrCodePaymentAmountMismatch,
			wantHTTPStatus: http.StatusBadRequest,
			wantOutcome:    OutcomeAmountMismatch,
		},
		{
			name:           "order not found error",
			confirmErr:     shared.NewDomainError(http.StatusNotFound, shared.ErrCodeOrderNotFound, "missing"),
			grossAmount:    300000,
			wantErrCode:    shared.ErrCodeOrderNotFound,
			wantHTTPStatus: http.StatusNotFound,
			wantOutcome:    OutcomeOrderNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			whRepo := &mockWebhookRepo{}
			ordClient := &mockOrderPaymentClient{
				order:      &contracts.OrderSummary{ID: orderID, EventID: eventID},
				confirmRes: tc.confirmRes,
				confirmErr: tc.confirmErr,
			}
			cache := &spyCacheInvalidator{}
			svc := NewService(ordClient, whRepo, &mockEventLookup{}, secret).WithCache(cache)
			sig := security.ComputeSHA512Signature(orderID.String(), "200", tc.grossAmount, secret)

			res, err := svc.ProcessWebhook(t.Context(), WebhookInput{
				TransactionID: "tx-1", OrderID: orderID.String(), StatusCode: "200",
				GrossAmount: tc.grossAmount, TransactionStatus: "capture", SignatureKey: sig,
			})
			if tc.wantErrCode != "" {
				assertDomainErr(t, err, tc.wantHTTPStatus, tc.wantErrCode)
			} else if err != nil || res.Outcome != tc.wantOutcome {
				t.Fatalf("got res=%+v err=%v, want outcome=%s", res, err, tc.wantOutcome)
			}
			if len(whRepo.logged) != 1 || whRepo.logged[0].Outcome != tc.wantOutcome || whRepo.logged[0].RequiresRefund != tc.wantRefund {
				t.Fatalf("logged = %+v, want outcome=%s refund=%v", whRepo.logged, tc.wantOutcome, tc.wantRefund)
			}
			if cache.calls != tc.wantCacheInv {
				t.Fatalf("cache invalidation calls = %d, want %d", cache.calls, tc.wantCacheInv)
			}
		})
	}
}

func TestPaymentService_FailUnknownAndPayOrderForDemo(t *testing.T) {
	t.Parallel()

	const secret = "demo-pay-secret"
	orderID := uuid.New()
	eventID := uuid.New()
	buyerID := uuid.New()
	orgOwnerID := uuid.New()
	otherOrgID := uuid.New()

	whRepo := &mockWebhookRepo{}
	cache := &spyCacheInvalidator{}
	ordClient := &mockOrderPaymentClient{
		order:      &contracts.OrderSummary{ID: orderID, EventID: eventID, BuyerID: buyerID, TotalAmountIDR: 350000, Status: "WAITING_PAYMENT"},
		confirmRes: &contracts.ConfirmPaymentResponse{Order: &contracts.OrderSummary{ID: orderID, EventID: eventID, BuyerID: buyerID, Status: "PAID"}},
		failRes:    &contracts.FailPaymentResponse{Outcome: string(OutcomeProcessedFailed), EventID: eventID},
	}
	evLookup := &mockEventLookup{ev: &contracts.EventSummary{ID: eventID, OrganizerID: orgOwnerID}}
	svc := NewService(ordClient, whRepo, evLookup, secret).WithCache(cache)

	sig := security.ComputeSHA512Signature(orderID.String(), "200", 350000, secret)
	failRes, err := svc.ProcessWebhook(t.Context(), WebhookInput{
		OrderID: orderID.String(), StatusCode: "200", GrossAmount: 350000, TransactionStatus: " EXPIRE ", SignatureKey: sig,
	})
	if err != nil || failRes.Outcome != OutcomeProcessedFailed || ordClient.lastFail.Reason != "gateway status: expire" || cache.calls != 1 {
		t.Fatalf("unexpected fail result: res=%+v err=%v reason=%q cache=%d", failRes, err, ordClient.lastFail.Reason, cache.calls)
	}

	unkRes, err := svc.ProcessWebhook(t.Context(), WebhookInput{
		OrderID: orderID.String(), StatusCode: "200", GrossAmount: 350000, TransactionStatus: "pending", SignatureKey: sig,
	})
	if err != nil || unkRes.Outcome != OutcomeIgnoredUnknownEvent {
		t.Fatalf("unexpected unknown status result: res=%+v err=%v", unkRes, err)
	}

	_, err = svc.PayOrderForDemo(t.Context(), shared.Actor{ID: uuid.New(), Role: shared.RoleBuyer}, orderID)
	assertDomainErr(t, err, http.StatusForbidden, shared.ErrCodeForbidden)
	_, err = svc.PayOrderForDemo(t.Context(), shared.Actor{ID: otherOrgID, Role: shared.RoleOrganizer}, orderID)
	assertDomainErr(t, err, http.StatusForbidden, shared.ErrCodeForbidden)

	orgRes, err := svc.PayOrderForDemo(t.Context(), shared.Actor{ID: orgOwnerID, Role: shared.RoleOrganizer}, orderID)
	if err != nil || orgRes.Outcome != OutcomeProcessedPaid {
		t.Fatalf("organizer PayOrderForDemo failed: res=%+v err=%v", orgRes, err)
	}
}

func TestPaymentService_AuditFailuresWithoutRefund(t *testing.T) {
	t.Parallel()

	const secret = "demo-pay-secret"
	orderID := uuid.New()
	eventID := uuid.New()
	evLookup := &mockEventLookup{ev: &contracts.EventSummary{ID: eventID, OrganizerID: uuid.New()}}
	sig := security.ComputeSHA512Signature(orderID.String(), "200", 350000, secret)

	// FailPayment error never sets RequiresRefund=true.
	errRepo := &mockWebhookRepo{}
	errSvc := NewService(&mockOrderPaymentClient{failErr: shared.NewOrderExpiredError("expired")}, errRepo, evLookup, secret)
	_, err := errSvc.ProcessWebhook(t.Context(), WebhookInput{
		OrderID: orderID.String(), StatusCode: "200", GrossAmount: 350000, TransactionStatus: "deny", SignatureKey: sig,
	})
	assertDomainErr(t, err, http.StatusConflict, shared.ErrCodeOrderExpired)
	if len(errRepo.logged) != 1 || errRepo.logged[0].RequiresRefund || errRepo.logged[0].Outcome != OutcomeProcessedFailed {
		t.Fatalf("expected PROCESSED_FAILED with RequiresRefund=false, got %+v", errRepo.logged)
	}

	// Nil ConfirmPaymentResponse logs failure cleanly.
	nilConfirmRepo := &mockWebhookRepo{}
	nilConfirmSvc := NewService(&mockOrderPaymentClient{}, nilConfirmRepo, evLookup, secret)
	if _, err := nilConfirmSvc.ProcessWebhook(t.Context(), WebhookInput{
		OrderID: orderID.String(), StatusCode: "200", GrossAmount: 350000, TransactionStatus: "settlement", SignatureKey: sig,
	}); err == nil {
		t.Fatal("expected error for nil ConfirmPaymentResponse")
	}
	if len(nilConfirmRepo.logged) != 1 || nilConfirmRepo.logged[0].Outcome != OutcomeProcessedFailed || nilConfirmRepo.logged[0].RequiresRefund {
		t.Fatalf("expected PROCESSED_FAILED without refund, got %+v", nilConfirmRepo.logged)
	}
}

func TestPaymentsModule_HTTPRoutes(t *testing.T) {
	t.Parallel()

	const secret = "http-webhook-secret"
	buyerID := uuid.New()
	orderID := uuid.New()
	eventID := uuid.New()

	ordClient := &mockOrderPaymentClient{
		order:      &contracts.OrderSummary{ID: orderID, EventID: eventID, BuyerID: buyerID, TotalAmountIDR: 150000, Status: "WAITING_PAYMENT"},
		confirmRes: &contracts.ConfirmPaymentResponse{Order: &contracts.OrderSummary{ID: orderID, EventID: eventID, BuyerID: buyerID, Status: "PAID"}},
	}
	svc := NewService(ordClient, &mockWebhookRepo{}, &mockEventLookup{}, secret)
	mod := &Module{
		service: svc,
		handler: NewHandler(svc, nil),
	}

	r := server.NewRouter(server.RouterDeps{
		Authenticator: staticAuth{actor: shared.Actor{ID: buyerID, Role: shared.RoleBuyer}},
		Modules:       []server.RouteRegistrar{mod},
	})

	payReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/orders/"+orderID.String()+"/pay", nil)
	payReq.Header.Set("Authorization", "Bearer tok")
	payRec := httptest.NewRecorder()
	r.ServeHTTP(payRec, payReq)
	if payRec.Code != http.StatusOK || !strings.Contains(payRec.Body.String(), `"PROCESSED_PAID"`) {
		t.Fatalf("POST /orders/{id}/pay = (%d, %s)", payRec.Code, payRec.Body.String())
	}

	whReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/webhooks/payment", strings.NewReader(`{"order_id":"`+orderID.String()+`","signature_key":"bad"}`))
	whReq.Header.Set("Content-Type", "application/json")
	whRec := httptest.NewRecorder()
	r.ServeHTTP(whRec, whReq)
	if whRec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid webhook status = %d, want 401 (%s)", whRec.Code, whRec.Body.String())
	}
}

type staticAuth struct {
	actor shared.Actor
}

func (s staticAuth) ParseJWT(context.Context, string) (shared.Actor, error) {
	return s.actor, nil
}

var _ middleware.Authenticator = staticAuth{}
