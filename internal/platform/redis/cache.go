package redis

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// GetJSON reads a JSON-encoded value from key into dst, failing open (returning false) on misses or errors.
func (c *Client) GetJSON(ctx context.Context, key string, dst any) bool {
	if !c.Enabled() || strings.TrimSpace(key) == "" || dst == nil {
		return false
	}

	opCtx, cancel := c.withTimeout(ctx)
	defer cancel()

	raw, err := c.rdb.Get(opCtx, key).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			c.logDegraded(opCtx, "redis cache get failed open", key, err)
		}
		return false
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		c.logDegraded(opCtx, "redis cache decode failed", key, err)
		return false
	}
	return true
}

// SetJSON marshals val as JSON and writes it to key best-effort with ttl.
func (c *Client) SetJSON(ctx context.Context, key string, val any, ttl time.Duration) {
	if !c.Enabled() || strings.TrimSpace(key) == "" || ttl <= 0 {
		return
	}

	payload, err := json.Marshal(val)
	if err != nil {
		return
	}

	opCtx, cancel := c.withTimeout(ctx)
	defer cancel()
	if err := c.rdb.Set(opCtx, key, payload, ttl).Err(); err != nil {
		c.logDegraded(opCtx, "redis cache set failed", key, err)
	}
}

// DelKeys removes one or more Redis keys best-effort without failing requests when Redis errors.
func (c *Client) DelKeys(ctx context.Context, keys ...string) {
	if !c.Enabled() || len(keys) == 0 {
		return
	}

	clean := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		trimmed := strings.TrimSpace(k)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		clean = append(clean, trimmed)
	}
	if len(clean) == 0 {
		return
	}

	opCtx, cancel := c.withTimeout(ctx)
	defer cancel()
	if err := c.rdb.Del(opCtx, clean...).Err(); err != nil {
		c.logDegraded(opCtx, "redis cache invalidation failed", clean[0], err)
	}
}
