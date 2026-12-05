// Package shared defines universal actor, role, and domain error primitives shared across modules.
package shared

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// Role enumerates system authorization roles.
type Role string

// RoleOrganizer and RoleBuyer define valid authorization roles for system users.
const (
	RoleOrganizer Role = "ORGANIZER"
	RoleBuyer     Role = "BUYER"
)

// Actor identifies the authenticated caller attached to request context.
type Actor struct {
	ID             uuid.UUID
	Email          string
	Role           Role
	TokenID        string
	TokenExpiresAt time.Time
}

// ValidateServiceCall verifies that a service receiver/dependency is ready and ctx is non-nil.
func ValidateServiceCall(ctx context.Context, op string, ready bool) error {
	if !ready {
		return errors.New(op + ": service or dependency is nil")
	}
	if ctx == nil {
		return errors.New(op + ": context is required")
	}
	return nil
}

// ValidateAuthenticatedActor enforces non-nil actor ID and a recognized role.
func ValidateAuthenticatedActor(actor Actor) error {
	if actor.ID == uuid.Nil {
		return NewDomainError(http.StatusUnauthorized, ErrCodeUnauthorized, "authentication is required")
	}
	switch actor.Role {
	case RoleOrganizer, RoleBuyer:
		return nil
	case "":
		return NewDomainError(http.StatusUnauthorized, ErrCodeUnauthorized, "actor role is required")
	default:
		return NewDomainError(http.StatusForbidden, ErrCodeForbidden, "invalid actor role")
	}
}

// ValidateUserRole enforces that a user registration or target role is ORGANIZER or BUYER.
func ValidateUserRole(role Role) error {
	if role != RoleOrganizer && role != RoleBuyer {
		return NewDomainError(http.StatusUnprocessableEntity, ErrCodeValidation, "role must be ORGANIZER or BUYER")
	}
	return nil
}

// RequireOrganizer enforces that actor is authenticated with RoleOrganizer.
func RequireOrganizer(actor Actor, msg string) error {
	if err := ValidateAuthenticatedActor(actor); err != nil {
		return err
	}
	if actor.Role != RoleOrganizer {
		return NewDomainError(http.StatusForbidden, ErrCodeForbidden, msg)
	}
	return nil
}
