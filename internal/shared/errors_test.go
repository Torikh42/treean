package shared

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDomainError_ErrorAndRetryAfter(t *testing.T) {
	t.Parallel()

	var nilErr *DomainError
	if nilErr.Error() != "" {
		t.Fatalf("nil DomainError.Error() = %q, want empty", nilErr.Error())
	}
	if nilErr.WithRetryAfter(time.Second) != nil {
		t.Fatal("nil DomainError.WithRetryAfter() must return nil")
	}

	codeOnly := &DomainError{Code: ErrCodeConflictTest()}
	if codeOnly.Error() != ErrCodeQuotaExhausted {
		t.Fatalf("codeOnly.Error() = %q, want %q", codeOnly.Error(), ErrCodeQuotaExhausted)
	}

	emptyErr := &DomainError{}
	if emptyErr.Error() != "domain error" {
		t.Fatalf("emptyErr.Error() = %q, want %q", emptyErr.Error(), "domain error")
	}

	rateErr := NewRateLimitedError("slow down").WithRetryAfter(1500 * time.Millisecond)
	if rateErr.HTTPStatus != http.StatusTooManyRequests || rateErr.Code != ErrCodeRateLimited {
		t.Fatalf("unexpected rateErr = %+v", rateErr)
	}
	if rateErr.RetryAfterSeconds != 2 {
		t.Fatalf("RetryAfterSeconds = %d, want 2", rateErr.RetryAfterSeconds)
	}

	subSecond := NewRateLimitedError("slow down").WithRetryAfter(0)
	if subSecond.RetryAfterSeconds != 1 {
		t.Fatalf("RetryAfterSeconds = %d, want minimum 1", subSecond.RetryAfterSeconds)
	}
}

func ErrCodeConflictTest() string {
	return ErrCodeQuotaExhausted
}

func TestDomainError_Constructors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		err        *DomainError
		wantStatus int
		wantCode   string
	}{
		{"quota", NewQuotaExhaustedError("out"), http.StatusConflict, ErrCodeQuotaExhausted},
		{"buyer_limit", NewBuyerLimitExceededError("cap"), http.StatusConflict, ErrCodeBuyerLimitExceeded},
		{"expired", NewOrderExpiredError("exp"), http.StatusConflict, ErrCodeOrderExpired},
		{"state", NewInvalidOrderStateError("bad"), http.StatusConflict, ErrCodeInvalidOrderState},
		{"amount", NewPaymentAmountMismatchError("amt"), http.StatusBadRequest, ErrCodePaymentAmountMismatch},
		{"webhook", NewUnauthorizedWebhookError("sig"), http.StatusUnauthorized, ErrCodeUnauthorizedWebhook},
		{"challenge", NewChallengeRequiredError("pow"), http.StatusForbidden, ErrCodeChallengeRequired},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.err.HTTPStatus != tc.wantStatus || tc.err.Code != tc.wantCode {
				t.Fatalf("got (%d, %q), want (%d, %q)", tc.err.HTTPStatus, tc.err.Code, tc.wantStatus, tc.wantCode)
			}
		})
	}
}

func TestActorAndServiceValidators(t *testing.T) {
	t.Parallel()

	if err := ValidateServiceCall(context.Background(), "op", false); err == nil {
		t.Fatal("expected error when service is not ready")
	}
	//nolint:staticcheck // SA1012 intentionally tests nil context guard.
	if err := ValidateServiceCall(nil, "op", true); err == nil {
		t.Fatal("expected error when context is nil")
	}
	if err := ValidateServiceCall(context.Background(), "op", true); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	uid := uuid.New()
	if err := ValidateAuthenticatedActor(Actor{ID: uuid.Nil, Role: RoleBuyer}); !isDomainCode(err, http.StatusUnauthorized, ErrCodeUnauthorized) {
		t.Fatalf("expected 401 UNAUTHORIZED for nil actor ID, got %v", err)
	}
	if err := ValidateAuthenticatedActor(Actor{ID: uid, Role: ""}); !isDomainCode(err, http.StatusUnauthorized, ErrCodeUnauthorized) {
		t.Fatalf("expected 401 UNAUTHORIZED for empty role, got %v", err)
	}
	if err := ValidateAuthenticatedActor(Actor{ID: uid, Role: "ADMIN"}); !isDomainCode(err, http.StatusForbidden, ErrCodeForbidden) {
		t.Fatalf("expected 403 FORBIDDEN for unknown role, got %v", err)
	}
	if err := ValidateAuthenticatedActor(Actor{ID: uid, Role: RoleBuyer}); err != nil {
		t.Fatalf("unexpected error for valid buyer: %v", err)
	}

	if err := ValidateUserRole("ADMIN"); !isDomainCode(err, http.StatusUnprocessableEntity, ErrCodeValidation) {
		t.Fatalf("expected 422 VALIDATION_ERROR for invalid role, got %v", err)
	}
	if err := ValidateUserRole(RoleOrganizer); err != nil {
		t.Fatalf("unexpected error for organizer role: %v", err)
	}

	if err := RequireOrganizer(Actor{ID: uid, Role: RoleBuyer}, "org only"); !isDomainCode(err, http.StatusForbidden, ErrCodeForbidden) {
		t.Fatalf("expected 403 FORBIDDEN for buyer calling organizer route, got %v", err)
	}
	if err := RequireOrganizer(Actor{ID: uid, Role: RoleOrganizer}, "org only"); err != nil {
		t.Fatalf("unexpected error for valid organizer: %v", err)
	}
}

func isDomainCode(err error, status int, code string) bool {
	de, ok := errors.AsType[*DomainError](err)
	return ok && de.HTTPStatus == status && de.Code == code
}
