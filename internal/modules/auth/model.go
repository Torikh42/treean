// Package auth implements user registration, credential login, JWT authentication, and user persistence.
package auth

import (
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/torikh42/treean/internal/shared"
)

const redactedValue = "[REDACTED]"

// User represents a persisted organizer or ticket buyer account.
type User struct {
	ID           uuid.UUID   `json:"id"`
	Email        string      `json:"email"`
	Name         string      `json:"name"`
	PasswordHash string      `json:"-"`
	Role         shared.Role `json:"role"`
	CreatedAt    time.Time   `json:"created_at"`
}

// LogValue implements slog.LogValuer and redacts PasswordHash from structured logs.
func (u User) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("id", u.ID.String()),
		slog.String("email", u.Email),
		slog.String("name", u.Name),
		slog.String("password_hash", redactedValue),
		slog.String("role", string(u.Role)),
		slog.Time("created_at", u.CreatedAt),
	)
}
