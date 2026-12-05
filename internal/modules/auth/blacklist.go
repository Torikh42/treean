package auth

import (
	"context"
	"strings"
	"time"
)

const blacklistKeyPrefix = "auth:blacklist:"

// FlagStore defines minimal Redis flag primitives needed for fail-open JWT revocation.
type FlagStore interface {
	SetFlag(ctx context.Context, key string, ttl time.Duration)
	HasKey(ctx context.Context, key string) bool
}

// TokenBlacklist revokes and checks JWT token identifiers (jti) until natural token expiry.
type TokenBlacklist interface {
	Revoke(ctx context.Context, jti string, ttl time.Duration)
	IsRevoked(ctx context.Context, jti string) bool
}

// RedisTokenBlacklist stores revoked JWT jti entries in Redis with remaining-lifetime TTLs.
type RedisTokenBlacklist struct {
	store FlagStore
}

// NewRedisTokenBlacklist constructs a TokenBlacklist backed by store.
func NewRedisTokenBlacklist(store FlagStore) *RedisTokenBlacklist {
	if store == nil {
		return nil
	}
	return &RedisTokenBlacklist{store: store}
}

// Revoke records jti as revoked for ttl. Blank identifiers or non-positive TTLs are ignored cleanly.
func (b *RedisTokenBlacklist) Revoke(ctx context.Context, jti string, ttl time.Duration) {
	trimmed := strings.TrimSpace(jti)
	if b == nil || b.store == nil || trimmed == "" || ttl <= 0 {
		return
	}
	b.store.SetFlag(ctx, blacklistKeyPrefix+trimmed, ttl)
}

// IsRevoked reports whether jti has been explicitly revoked before natural expiration.
func (b *RedisTokenBlacklist) IsRevoked(ctx context.Context, jti string) bool {
	trimmed := strings.TrimSpace(jti)
	if b == nil || b.store == nil || trimmed == "" {
		return false
	}
	return b.store.HasKey(ctx, blacklistKeyPrefix+trimmed)
}
