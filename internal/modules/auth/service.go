package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/torikh42/treean/internal/platform/middleware"
	"github.com/torikh42/treean/internal/shared"
	"golang.org/x/crypto/bcrypt"
)

const (
	bcryptCost             = 10
	minNameRunes           = 2
	maxNameRunes           = 100
	minPasswordRunes       = 6
	maxBcryptPasswordBytes = 72
	maxEmailLength         = 254
	loginFailMax           = 5
	loginFailWindow        = 15 * time.Minute
	loginAcctKeyPrefix     = "rl:login:acct:"
	loginFailKeyPrefix     = "rl:login:fail:"
	unknownLoginClientIP   = "unknown"
	errMsgInvalidCreds     = "invalid email or password"
)

var dummyBcryptHash = mustDummyBcryptHash()

func mustDummyBcryptHash() []byte {
	hash, err := bcrypt.GenerateFromPassword([]byte("dummy-timing-parity-password"), bcryptCost)
	if err != nil {
		// Static valid cost-10 fallback if random entropy is unavailable at init.
		return []byte("$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy")
	}
	return hash
}

// RateLimiter checks per-key fixed-window rate limits in a fail-open store.
type RateLimiter interface {
	Allow(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, retryAfter time.Duration, err error)
}

// RateLimitPeeker reads a fixed-window counter without incrementing it.
type RateLimitPeeker interface {
	Peek(ctx context.Context, key string, limit int) (allowed bool, retryAfter time.Duration, err error)
}

// RateLimitResetter deletes a rate-limit counter key best-effort.
type RateLimitResetter interface {
	Reset(ctx context.Context, key string) error
}

// Service manages registration, login, and JWT issuance/verification.
type Service struct {
	users        UserRepository
	jwtSecret    []byte
	limiter      RateLimiter
	loginAcctMax int
	blacklist    TokenBlacklist
}

// NewService constructs an auth Service.
func NewService(users UserRepository, jwtSecret string) *Service {
	return &Service{
		users:     users,
		jwtSecret: []byte(jwtSecret),
	}
}

// WithLoginRateLimiter enables fail-open email-keyed throttling and failed-attempt lockout before bcrypt runs.
func (s *Service) WithLoginRateLimiter(limiter RateLimiter, maxPerMinute int) *Service {
	if s != nil {
		s.limiter = limiter
		s.loginAcctMax = maxPerMinute
	}
	return s
}

// WithTokenBlacklist attaches a fail-open JWT blacklist used to revoke logged-out tokens until expiry.
func (s *Service) WithTokenBlacklist(bl TokenBlacklist) *Service {
	if s != nil {
		s.blacklist = bl
	}
	return s
}

// RegisterInput carries registration fields.
type RegisterInput struct {
	Email    string
	Name     string
	Password string
	Role     shared.Role
}

// AuthResult holds user details alongside a signed JWT token.
type AuthResult struct { //nolint:revive // Preserves public OpenAPI schema name AuthResult.
	User        *User  `json:"user"`
	AccessToken string `json:"access_token"`
}

// Register creates a user with hashed credentials and issues a JWT token.
func (s *Service) Register(ctx context.Context, in RegisterInput) (*AuthResult, error) {
	if err := shared.ValidateServiceCall(ctx, "registering user", s != nil && s.users != nil); err != nil {
		return nil, err
	}
	if !s.hasJWTSecret() {
		return nil, errors.New("registering user: jwt secret is not configured")
	}

	email, name, err := validateRegisterInput(in)
	if err != nil {
		return nil, err
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcryptCost)
	if err != nil {
		return nil, fmt.Errorf("hashing password: %w", err)
	}

	u := &User{
		ID:           uuid.New(),
		Email:        email,
		Name:         name,
		PasswordHash: string(hash),
		Role:         in.Role,
	}
	if err := s.users.Create(ctx, u); err != nil {
		return nil, err
	}

	tok, err := IssueJWT(s.jwtSecret, u, jwtTokenTTL)
	if err != nil {
		return nil, err
	}
	return &AuthResult{User: u, AccessToken: tok}, nil
}

// Login authenticates an existing user and returns a signed JWT token.
func (s *Service) Login(ctx context.Context, email, password string) (*AuthResult, error) {
	if err := shared.ValidateServiceCall(ctx, "logging in user", s != nil && s.users != nil); err != nil {
		return nil, err
	}
	if !s.hasJWTSecret() {
		return nil, errors.New("logging in user: jwt secret is not configured")
	}

	normalizedEmail := strings.ToLower(strings.TrimSpace(email))
	if normalizedEmail == "" || strings.TrimSpace(password) == "" {
		return nil, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeInvalidCredentials, errMsgInvalidCreds)
	}
	emailHash := loginEmailHash(normalizedEmail)
	if err := s.enforceLoginRateLimit(ctx, emailHash); err != nil {
		return nil, err
	}

	u, err := s.users.FindByEmail(ctx, normalizedEmail)
	if err != nil {
		if de, ok := errors.AsType[*shared.DomainError](err); ok && de.Code == shared.ErrCodeInvalidCredentials {
			_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password))
			s.recordFailedLogin(ctx, emailHash)
			return nil, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeInvalidCredentials, errMsgInvalidCreds)
		}
		return nil, err
	}
	if u == nil || u.PasswordHash == "" {
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password))
		s.recordFailedLogin(ctx, emailHash)
		return nil, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeInvalidCredentials, errMsgInvalidCreds)
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		s.recordFailedLogin(ctx, emailHash)
		return nil, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeInvalidCredentials, errMsgInvalidCreds)
	}
	s.resetFailedLogin(ctx, emailHash)

	tok, err := IssueJWT(s.jwtSecret, u, jwtTokenTTL)
	if err != nil {
		return nil, err
	}
	return &AuthResult{User: u, AccessToken: tok}, nil
}

// GetProfile retrieves the authenticated user's profile by ID.
func (s *Service) GetProfile(ctx context.Context, userID uuid.UUID) (*User, error) {
	if err := shared.ValidateServiceCall(ctx, "getting user profile", s != nil && s.users != nil); err != nil {
		return nil, err
	}
	if userID == uuid.Nil {
		return nil, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, "authentication is required")
	}
	return s.users.FindByID(ctx, userID)
}

// Logout revokes the caller's active JWT in the configured blacklist until its natural expiration.
func (s *Service) Logout(ctx context.Context, actor shared.Actor) error {
	if err := shared.ValidateServiceCall(ctx, "logging out user", s != nil); err != nil {
		return err
	}
	if err := shared.ValidateAuthenticatedActor(actor); err != nil {
		return err
	}
	if s.blacklist != nil && actor.TokenID != "" {
		if ttl := time.Until(actor.TokenExpiresAt); ttl > 0 {
			s.blacklist.Revoke(ctx, actor.TokenID, ttl)
		}
	}
	return nil
}

// ParseJWT validates a bearer token and extracts the authenticated Actor.
func (s *Service) ParseJWT(ctx context.Context, tokenStr string) (shared.Actor, error) {
	if s == nil {
		return shared.Actor{}, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, errMsgInvalidAuth)
	}
	actor, err := ParseJWT(s.jwtSecret, tokenStr)
	if err != nil {
		return shared.Actor{}, err
	}
	if s.blacklist != nil && actor.TokenID != "" && s.blacklist.IsRevoked(ctx, actor.TokenID) {
		return shared.Actor{}, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, errMsgInvalidAuth)
	}
	return actor, nil
}

func (s *Service) hasJWTSecret() bool {
	return s != nil && len(bytes.TrimSpace(s.jwtSecret)) > 0
}

func loginEmailHash(normalizedEmail string) string {
	sum := sha256.Sum256([]byte(normalizedEmail))
	return hex.EncodeToString(sum[:8])
}

func loginFailKey(ctx context.Context, emailHash string) string {
	ip := strings.TrimSpace(middleware.ClientIPFromContext(ctx))
	if ip == "" {
		ip = unknownLoginClientIP
	}
	return loginFailKeyPrefix + ip + ":" + emailHash
}

func (s *Service) enforceLoginRateLimit(ctx context.Context, emailHash string) error {
	if s.limiter == nil {
		return nil
	}
	if peeker, ok := s.limiter.(RateLimitPeeker); ok {
		allowed, retryAfter, err := peeker.Peek(ctx, loginFailKey(ctx, emailHash), loginFailMax)
		if err == nil && !allowed {
			return shared.NewRateLimitedError("too many failed login attempts; please wait and try again").WithRetryAfter(retryAfter)
		}
	}
	if s.loginAcctMax <= 0 {
		return nil
	}
	allowed, retryAfter, err := s.limiter.Allow(ctx, loginAcctKeyPrefix+emailHash, s.loginAcctMax, time.Minute)
	if err == nil && !allowed {
		return shared.NewRateLimitedError("too many login attempts; please wait and try again").WithRetryAfter(retryAfter)
	}
	// Fail open when limiter store errors so login continues uninterrupted.
	return nil
}

func (s *Service) recordFailedLogin(ctx context.Context, emailHash string) {
	if s.limiter == nil {
		return
	}
	if _, _, err := s.limiter.Allow(ctx, loginFailKey(ctx, emailHash), loginFailMax, loginFailWindow); err != nil {
		return
	}
}

func (s *Service) resetFailedLogin(ctx context.Context, emailHash string) {
	if resetter, ok := s.limiter.(RateLimitResetter); ok {
		if err := resetter.Reset(ctx, loginFailKey(ctx, emailHash)); err != nil {
			return
		}
	}
}

func validateRegisterInput(in RegisterInput) (string, string, error) {
	if err := shared.ValidateUserRole(in.Role); err != nil {
		return "", "", err
	}

	email, err := normalizeAndValidateEmail(in.Email)
	if err != nil {
		return "", "", err
	}

	name := strings.TrimSpace(in.Name)
	nameLen := utf8.RuneCountInString(name)
	if nameLen < minNameRunes || nameLen > maxNameRunes {
		return "", "", shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "name must be between 2 and 100 characters")
	}

	if err := validatePassword(in.Password); err != nil {
		return "", "", err
	}
	return email, name, nil
}

func normalizeAndValidateEmail(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	if email == "" || len(email) > maxEmailLength {
		return "", shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "valid email is required")
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Name != "" || addr.Address != email || !strings.Contains(addr.Address, "@") {
		return "", shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "valid email is required")
	}
	return email, nil
}

func validatePassword(password string) error {
	if strings.TrimSpace(password) == "" || utf8.RuneCountInString(password) < minPasswordRunes {
		return shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "password must be at least 6 characters")
	}
	if len(password) > maxBcryptPasswordBytes {
		return shared.NewDomainError(http.StatusUnprocessableEntity, shared.ErrCodeValidation, "password must not exceed 72 bytes")
	}
	return nil
}
