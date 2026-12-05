package security_test

import (
	"testing"

	"github.com/torikh42/treean/internal/platform/security"
)

func TestSHA512Signature_RoundTripAndFailClosed(t *testing.T) {
	t.Parallel()

	const (
		orderID     = "550e8400-e29b-41d4-a716-446655440000"
		statusCode  = "200"
		grossAmount = int64(300000)
		secret      = "webhook-secret-key"
	)

	sig := security.ComputeSHA512Signature(orderID, statusCode, grossAmount, secret)
	if !security.VerifySHA512Signature(orderID, statusCode, grossAmount, secret, sig) {
		t.Fatal("expected valid SHA-512 signature to verify")
	}
	if !security.VerifySHA512Signature(orderID, statusCode, grossAmount, secret, "  "+sig+" ") {
		t.Fatal("expected trimmed signature to verify")
	}
	if security.VerifySHA512Signature(orderID, statusCode, grossAmount, "", sig) {
		t.Fatal("expected empty secret to fail closed")
	}
	if security.VerifySHA512Signature(orderID, statusCode, grossAmount, secret, "") {
		t.Fatal("expected empty signature to fail closed")
	}
	if security.VerifySHA512Signature(orderID, statusCode, grossAmount+1, secret, sig) {
		t.Fatal("expected tampered gross amount to fail verification")
	}
}
