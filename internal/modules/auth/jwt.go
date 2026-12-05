package auth

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/torikh42/treean/internal/shared"
)

const (
	jwtTokenTTL       = 24 * time.Hour
	errMsgInvalidAuth = "invalid or expired token"
)

// IssueJWT signs a standard HS256 JWT token for u valid for ttl (defaulting to 24h when non-positive).
func IssueJWT(secret []byte, u *User, ttl time.Duration) (string, error) {
	if len(bytes.TrimSpace(secret)) == 0 {
		return "", errors.New("signing jwt: secret is required")
	}
	if u == nil || u.ID == uuid.Nil {
		return "", errors.New("signing jwt: valid user is required")
	}
	if ttl <= 0 {
		ttl = jwtTokenTTL
	}
	now := time.Now().UTC()
	claims := jwt.MapClaims{
		"jti":   uuid.NewString(),
		"sub":   u.ID.String(),
		"email": u.Email,
		"role":  string(u.Role),
		"iat":   now.Unix(),
		"exp":   now.Add(ttl).Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(secret)
	if err != nil {
		return "", fmt.Errorf("signing jwt: %w", err)
	}
	return signed, nil
}

// ParseJWT validates an HS256 JWT string against secret and returns the authenticated Actor.
func ParseJWT(secret []byte, tokenStr string) (shared.Actor, error) {
	if len(bytes.TrimSpace(secret)) == 0 {
		return shared.Actor{}, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, errMsgInvalidAuth)
	}

	trimmed := strings.TrimSpace(tokenStr)
	if trimmed == "" {
		return shared.Actor{}, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, errMsgInvalidAuth)
	}

	token, err := jwt.Parse(trimmed, func(t *jwt.Token) (any, error) {
		if t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return secret, nil
	},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
	)
	if err != nil || token == nil || !token.Valid {
		return shared.Actor{}, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, errMsgInvalidAuth)
	}

	return extractActorFromClaims(token.Claims)
}

func extractActorFromClaims(rawClaims jwt.Claims) (shared.Actor, error) {
	claims, ok := rawClaims.(jwt.MapClaims)
	if !ok {
		return shared.Actor{}, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, "invalid token claims")
	}
	subStr, ok := claims["sub"].(string)
	if !ok {
		return shared.Actor{}, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, "invalid subject UUID")
	}
	uid, err := uuid.Parse(subStr)
	if err != nil || uid == uuid.Nil {
		return shared.Actor{}, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, "invalid subject UUID")
	}

	roleStr, ok := claims["role"].(string)
	if !ok {
		return shared.Actor{}, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, "invalid token role")
	}
	role := shared.Role(roleStr)
	if role != shared.RoleOrganizer && role != shared.RoleBuyer {
		return shared.Actor{}, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, "invalid token role")
	}

	var emailStr string
	if rawEmail, hasEmail := claims["email"].(string); hasEmail {
		emailStr = rawEmail
	}
	var jtiStr string
	if rawJTI, hasJTI := claims["jti"].(string); hasJTI {
		jtiStr = strings.TrimSpace(rawJTI)
	}
	var expTime time.Time
	if expNumeric, expErr := claims.GetExpirationTime(); expErr == nil && expNumeric != nil {
		expTime = expNumeric.UTC()
	}
	return shared.Actor{
		ID:             uid,
		Email:          emailStr,
		Role:           role,
		TokenID:        jtiStr,
		TokenExpiresAt: expTime,
	}, nil
}
