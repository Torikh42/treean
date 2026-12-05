package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/torikh42/treean/internal/shared"
)

const (
	pgUniqueViolationCode = "23505"
	usersEmailConstraint  = "users_email_key"
)

// UserRepository defines persistence operations required by the auth service.
type UserRepository interface {
	Create(ctx context.Context, u *User) error
	FindByEmail(ctx context.Context, email string) (*User, error)
	FindByID(ctx context.Context, id uuid.UUID) (*User, error)
}

// UserRepo implements PostgreSQL user persistence.
type UserRepo struct {
	pool *pgxpool.Pool
}

// NewUserRepo constructs a UserRepo.
func NewUserRepo(pool *pgxpool.Pool) *UserRepo {
	return &UserRepo{pool: pool}
}

// Create inserts a new registered user and translates unique email violations to EMAIL_ALREADY_EXISTS.
func (r *UserRepo) Create(ctx context.Context, u *User) error {
	if u == nil {
		return errors.New("inserting user: nil user")
	}

	u.Email = normalizeEmail(u.Email)
	if u.ID == uuid.Nil {
		u.ID = uuid.New()
	}

	const query = `
		INSERT INTO users (id, email, name, password_hash, role)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING created_at`

	err := r.pool.QueryRow(ctx, query, u.ID, u.Email, u.Name, u.PasswordHash, string(u.Role)).Scan(&u.CreatedAt)
	if err != nil {
		return mapUserCreateError(err)
	}
	return nil
}

// FindByEmail retrieves a user by normalized email address.
func (r *UserRepo) FindByEmail(ctx context.Context, email string) (*User, error) {
	const query = `SELECT id, email, name, password_hash, role, created_at FROM users WHERE email = $1`
	return r.findOne(
		ctx,
		query,
		normalizeEmail(email),
		shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeInvalidCredentials, "invalid email or password"),
		"querying user by email",
	)
}

// FindByID retrieves a user by UUID.
func (r *UserRepo) FindByID(ctx context.Context, id uuid.UUID) (*User, error) {
	const query = `SELECT id, email, name, password_hash, role, created_at FROM users WHERE id = $1`
	return r.findOne(
		ctx,
		query,
		id,
		shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, "user not found"),
		"querying user by id",
	)
}

func (r *UserRepo) findOne(ctx context.Context, query string, arg any, notFoundErr error, op string) (*User, error) {
	var u User
	var role string
	err := r.pool.QueryRow(ctx, query, arg).Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &role, &u.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, notFoundErr
		}
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	u.Role = shared.Role(role)
	return &u, nil
}

// normalizeEmail trims whitespace and lowercases email addresses for case-insensitive matching.
func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// mapUserCreateError translates unique email violations into EMAIL_ALREADY_EXISTS domain errors.
func mapUserCreateError(err error) error {
	if err == nil {
		return nil
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok &&
		pgErr.Code == pgUniqueViolationCode &&
		pgErr.ConstraintName == usersEmailConstraint {
		return shared.NewDomainError(http.StatusConflict, shared.ErrCodeEmailAlreadyExists, "email is already registered")
	}
	return fmt.Errorf("inserting user: %w", err)
}
