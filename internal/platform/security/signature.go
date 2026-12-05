package security

import (
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"strconv"
	"strings"
)

// ComputeSHA512Signature returns lowercase hex SHA-512 of orderID + statusCode + grossAmount + secret.
func ComputeSHA512Signature(orderID, statusCode string, grossAmount int64, secret string) string {
	raw := orderID + statusCode + strconv.FormatInt(grossAmount, 10) + secret
	sum := sha512.Sum512([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// VerifySHA512Signature verifies webhook authenticity in constant time and fails closed on empty secret.
func VerifySHA512Signature(orderID, statusCode string, grossAmount int64, secret, providedSig string) bool {
	normalized := strings.ToLower(strings.TrimSpace(providedSig))
	if secret == "" || normalized == "" {
		return false
	}
	expected := ComputeSHA512Signature(orderID, statusCode, grossAmount, secret)
	return hmac.Equal([]byte(expected), []byte(normalized))
}
