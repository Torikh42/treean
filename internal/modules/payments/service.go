package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/torikh42/treean/internal/contracts"
	"github.com/torikh42/treean/internal/platform/security"
	"github.com/torikh42/treean/internal/shared"
)

const (
	txStatusSettlement = "settlement"
	txStatusCapture    = "capture"
	demoStatusCodeOK   = "200"
)

// WebhookInput captures a Midtrans-style signed webhook payload.
type WebhookInput struct {
	TransactionID     string
	OrderID           string
	StatusCode        string
	GrossAmount       int64
	TransactionStatus string
	SignatureKey      string
	RawPayload        []byte
}

// WebhookResult describes the outcome returned to HTTP callers.
type WebhookResult struct {
	Outcome          WebhookOutcome          `json:"outcome"`
	IdempotentReplay bool                    `json:"idempotent_replay"`
	Order            *contracts.OrderSummary `json:"order,omitempty"`
}

// Service handles signed payment webhooks and simulated demo checkout settlement.
type Service struct {
	orders        contracts.OrderPaymentClient
	webhooks      WebhookRepository
	events        contracts.EventLookupClient
	webhookSecret string
	cache         contracts.EventCacheInvalidator
}

// NewService constructs a payments Service.
func NewService(
	orders contracts.OrderPaymentClient,
	webhooks WebhookRepository,
	events contracts.EventLookupClient,
	webhookSecret string,
) *Service {
	return &Service{
		orders:        orders,
		webhooks:      webhooks,
		events:        events,
		webhookSecret: webhookSecret,
	}
}

// WithCache attaches an optional EventCacheInvalidator cleared on quota transitions.
func (s *Service) WithCache(cache contracts.EventCacheInvalidator) *Service {
	if s != nil {
		s.cache = cache
	}
	return s
}

// ProcessWebhook verifies signatures fail-closed, preserves audit logs outside rollbacks, and updates order state idempotently.
func (s *Service) ProcessWebhook(ctx context.Context, in WebhookInput) (*WebhookResult, error) {
	if err := shared.ValidateServiceCall(ctx, "processing webhook", s != nil && s.orders != nil && s.webhooks != nil); err != nil {
		return nil, err
	}

	audit, parsedOrderID, validUUID := buildWebhookAudit(in)
	if strings.TrimSpace(s.webhookSecret) == "" ||
		!security.VerifySHA512Signature(in.OrderID, in.StatusCode, in.GrossAmount, s.webhookSecret, in.SignatureKey) {
		audit.Outcome = OutcomeSignatureInvalid
		_ = s.webhooks.LogDelivery(ctx, audit)
		return nil, shared.NewUnauthorizedWebhookError("invalid or missing webhook signature")
	}

	if !validUUID {
		audit.Outcome = OutcomeOrderNotFound
		_ = s.webhooks.LogDelivery(ctx, audit)
		return nil, shared.NewDomainError(http.StatusNotFound, shared.ErrCodeOrderNotFound, "order_id is not a valid UUID")
	}

	status := strings.ToLower(strings.TrimSpace(in.TransactionStatus))
	switch status {
	case txStatusSettlement, txStatusCapture:
		return s.handleSettlement(ctx, audit, parsedOrderID, in.GrossAmount)
	case "deny", "cancel", "expire":
		return s.handleFailureStatus(ctx, audit, parsedOrderID, status)
	default:
		audit.Outcome = OutcomeIgnoredUnknownEvent
		if err := s.webhooks.LogDelivery(ctx, audit); err != nil {
			return nil, err
		}
		return &WebhookResult{Outcome: OutcomeIgnoredUnknownEvent}, nil
	}
}

// PayOrderForDemo generates a valid signed payload for an unpaid order owned by actor and invokes ProcessWebhook.
func (s *Service) PayOrderForDemo(ctx context.Context, actor shared.Actor, orderID uuid.UUID) (*WebhookResult, error) {
	order, err := s.loadAuthorizedDemoOrder(ctx, actor, orderID)
	if err != nil {
		return nil, err
	}

	in, err := buildDemoWebhookInput(order, s.webhookSecret)
	if err != nil {
		return nil, err
	}
	return s.ProcessWebhook(ctx, in)
}

func (s *Service) loadAuthorizedDemoOrder(ctx context.Context, actor shared.Actor, orderID uuid.UUID) (*contracts.OrderSummary, error) {
	if err := shared.ValidateServiceCall(ctx, "paying order for demo", s != nil && s.orders != nil && s.webhooks != nil && s.events != nil); err != nil {
		return nil, err
	}
	if strings.TrimSpace(s.webhookSecret) == "" {
		return nil, shared.NewUnauthorizedWebhookError("webhook secret is not configured")
	}
	if err := shared.ValidateAuthenticatedActor(actor); err != nil {
		return nil, err
	}
	if orderID == uuid.Nil {
		return nil, shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "order_id is required")
	}

	order, err := s.orders.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if order == nil {
		return nil, shared.NewDomainError(http.StatusNotFound, shared.ErrCodeOrderNotFound, "order not found")
	}
	if err := s.authorizeOrderAccess(ctx, actor, order, "cannot pay this order"); err != nil {
		return nil, err
	}
	return order, nil
}

func (s *Service) authorizeOrderAccess(ctx context.Context, actor shared.Actor, order *contracts.OrderSummary, forbiddenMsg string) error {
	if order.BuyerID == actor.ID {
		return nil
	}
	if actor.Role == shared.RoleOrganizer {
		ev, err := s.events.GetEvent(ctx, order.EventID)
		if err != nil {
			return err
		}
		if ev != nil && ev.OrganizerID == actor.ID {
			return nil
		}
	}
	return shared.NewDomainError(http.StatusForbidden, shared.ErrCodeForbidden, forbiddenMsg)
}

func buildDemoWebhookInput(order *contracts.OrderSummary, webhookSecret string) (WebhookInput, error) {
	txID := "demo-" + uuid.NewString()
	sig := security.ComputeSHA512Signature(order.ID.String(), demoStatusCodeOK, order.TotalAmountIDR, webhookSecret)
	rawBytes, err := json.Marshal(map[string]any{
		"transaction_id":     txID,
		"order_id":           order.ID.String(),
		"status_code":        demoStatusCodeOK,
		"gross_amount":       order.TotalAmountIDR,
		"transaction_status": txStatusSettlement,
		"signature_key":      sig,
	})
	if err != nil {
		return WebhookInput{}, err
	}
	return WebhookInput{
		TransactionID:     txID,
		OrderID:           order.ID.String(),
		StatusCode:        demoStatusCodeOK,
		GrossAmount:       order.TotalAmountIDR,
		TransactionStatus: txStatusSettlement,
		SignatureKey:      sig,
		RawPayload:        rawBytes,
	}, nil
}

func (s *Service) handleSettlement(
	ctx context.Context,
	audit *PaymentWebhook,
	parsedOrderID uuid.UUID,
	grossAmount int64,
) (*WebhookResult, error) {
	if grossAmount < 0 {
		err := shared.NewPaymentAmountMismatchError("gross_amount must be non-negative")
		s.classifyAndLogFailure(ctx, audit, err, true)
		return nil, err
	}

	res, err := s.orders.ConfirmPayment(ctx, contracts.ConfirmPaymentRequest{
		OrderID:     parsedOrderID,
		GrossAmount: grossAmount,
		Now:         time.Now().UTC(),
	})
	if err != nil {
		s.classifyAndLogFailure(ctx, audit, err, true)
		s.invalidateOnLazyExpiry(ctx, parsedOrderID, err)
		return nil, err
	}
	if res == nil {
		nilErr := errors.New("confirming payment: order client returned nil result")
		s.classifyAndLogFailure(ctx, audit, nilErr, true)
		return nil, nilErr
	}

	if res.IdempotentReplay {
		audit.Outcome = OutcomeIgnoredDuplicate
	} else {
		audit.Outcome = OutcomeProcessedPaid
		if s.cache != nil && res.Order != nil {
			s.cache.InvalidateEvents(ctx, res.Order.EventID)
		}
	}
	if err := s.webhooks.LogDelivery(ctx, audit); err != nil {
		return nil, err
	}
	return &WebhookResult{
		Outcome:          audit.Outcome,
		IdempotentReplay: res.IdempotentReplay,
		Order:            res.Order,
	}, nil
}

func (s *Service) handleFailureStatus(
	ctx context.Context,
	audit *PaymentWebhook,
	parsedOrderID uuid.UUID,
	status string,
) (*WebhookResult, error) {
	res, err := s.orders.FailPayment(ctx, contracts.FailPaymentRequest{
		OrderID: parsedOrderID,
		Reason:  "gateway status: " + status,
		Now:     time.Now().UTC(),
	})
	if err != nil {
		s.classifyAndLogFailure(ctx, audit, err, false)
		return nil, err
	}
	if res == nil {
		nilErr := errors.New("failing payment: order client returned nil result")
		s.classifyAndLogFailure(ctx, audit, nilErr, false)
		return nil, nilErr
	}
	outcome := WebhookOutcome(res.Outcome)
	if s.cache != nil && outcome == OutcomeProcessedFailed {
		if res.EventID != uuid.Nil {
			s.cache.InvalidateEvents(ctx, res.EventID)
		} else {
			s.cache.InvalidateEvents(ctx)
		}
	}
	audit.Outcome = outcome
	if err := s.webhooks.LogDelivery(ctx, audit); err != nil {
		return nil, err
	}
	return &WebhookResult{Outcome: outcome}, nil
}

func (s *Service) invalidateOnLazyExpiry(ctx context.Context, orderID uuid.UUID, err error) {
	if s.cache == nil {
		return
	}
	if de, ok := errors.AsType[*shared.DomainError](err); ok && de.Code == shared.ErrCodeOrderExpired {
		if existing, findErr := s.orders.GetOrder(ctx, orderID); findErr == nil && existing != nil {
			s.cache.InvalidateEvents(ctx, existing.EventID)
			return
		}
		s.cache.InvalidateEvents(ctx)
	}
}

func (s *Service) classifyAndLogFailure(
	ctx context.Context,
	audit *PaymentWebhook,
	err error,
	isSettlement bool,
) {
	audit.Outcome = OutcomeProcessedFailed
	if de, ok := errors.AsType[*shared.DomainError](err); ok {
		switch de.Code {
		case shared.ErrCodeOrderExpired, shared.ErrCodeInvalidOrderState:
			if isSettlement {
				audit.Outcome = OutcomeRejectedLateExpired
				audit.RequiresRefund = true
			}
		case shared.ErrCodePaymentAmountMismatch:
			audit.Outcome = OutcomeAmountMismatch
		case shared.ErrCodeOrderNotFound:
			audit.Outcome = OutcomeOrderNotFound
		}
	}
	_ = s.webhooks.LogDelivery(ctx, audit)
}

func buildWebhookAudit(in WebhookInput) (*PaymentWebhook, uuid.UUID, bool) {
	rawPayload := in.RawPayload
	if len(bytes.TrimSpace(rawPayload)) == 0 {
		rawPayload = []byte("{}")
	}

	parsedOrderID, parseErr := uuid.Parse(strings.TrimSpace(in.OrderID))
	validUUID := parseErr == nil && parsedOrderID != uuid.Nil
	var parsedPtr *uuid.UUID
	if validUUID {
		parsedPtr = &parsedOrderID
	}

	return &PaymentWebhook{
		ID:                uuid.New(),
		TransactionID:     in.TransactionID,
		RawOrderID:        in.OrderID,
		ParsedOrderID:     parsedPtr,
		StatusCode:        in.StatusCode,
		GrossAmount:       in.GrossAmount,
		TransactionStatus: in.TransactionStatus,
		RawPayload:        rawPayload,
	}, parsedOrderID, validUUID
}
