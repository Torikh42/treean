// Package payments implements signed payment webhook verification, audit logging, and simulated payment endpoints.
package payments

import (
	"time"

	"github.com/google/uuid"
)

// WebhookOutcome classifies how a payment webhook delivery was handled.
type WebhookOutcome string

// OutcomeProcessedPaid and related constants classify inbound payment webhook results.
const (
	OutcomeProcessedPaid       WebhookOutcome = "PROCESSED_PAID"
	OutcomeIgnoredDuplicate    WebhookOutcome = "IGNORED_DUPLICATE"
	OutcomeRejectedLateExpired WebhookOutcome = "REJECTED_LATE_EXPIRED"
	OutcomeProcessedFailed     WebhookOutcome = "PROCESSED_FAILED"
	OutcomeAmountMismatch      WebhookOutcome = "AMOUNT_MISMATCH"
	OutcomeSignatureInvalid    WebhookOutcome = "SIGNATURE_INVALID"
	OutcomeOrderNotFound       WebhookOutcome = "ORDER_NOT_FOUND"
	OutcomeIgnoredUnknownEvent WebhookOutcome = "IGNORED_UNKNOWN_EVENT"
)

// PaymentWebhook records every webhook attempt outside transaction rollbacks.
type PaymentWebhook struct {
	ID                uuid.UUID      `json:"id"`
	TransactionID     string         `json:"transaction_id"`
	RawOrderID        string         `json:"raw_order_id"`
	ParsedOrderID     *uuid.UUID     `json:"parsed_order_id,omitempty"`
	StatusCode        string         `json:"status_code"`
	GrossAmount       int64          `json:"gross_amount"`
	TransactionStatus string         `json:"transaction_status"`
	Outcome           WebhookOutcome `json:"outcome"`
	RequiresRefund    bool           `json:"requires_refund"`
	RawPayload        []byte         `json:"raw_payload"`
	ReceivedAt        time.Time      `json:"received_at"`
}
