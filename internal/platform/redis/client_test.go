package redis

import (
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

type cachedSample struct {
	ID    uuid.UUID `json:"id"`
	Title string    `json:"title"`
}

func TestNewClient_BlankAndInvalidURL(t *testing.T) {
	t.Parallel()

	c, err := NewClient("   ", 200*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("unexpected error for blank REDIS_URL: %v", err)
	}
	if c != nil || c.Enabled() {
		t.Fatalf("expected nil disabled client for blank URL, got %+v", c)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("closing nil client failed: %v", err)
	}

	if _, err := NewClient("not-a-redis-url://bad", 200*time.Millisecond, nil); err == nil {
		t.Fatal("expected error for malformed REDIS_URL")
	}
}

func TestClient_StrictFailOpenOnNilOrUnreachableRedis(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	id := uuid.New()

	var nilClient *Client
	allowed, retryAfter, err := nilClient.Allow(ctx, "rl:test", 5, time.Minute)
	if err != nil || !allowed || retryAfter != 0 {
		t.Fatalf("nil Allow = (%v, %v, %v), want (true, 0, nil)", allowed, retryAfter, err)
	}
	var out cachedSample
	if nilClient.GetJSON(ctx, "cache:test", &out) {
		t.Fatal("expected cache miss on nil client GetJSON")
	}
	nilClient.SetJSON(ctx, "cache:test", cachedSample{ID: id}, time.Second)
	nilClient.DelKeys(ctx, "cache:test")

	rdb := redis.NewClient(&redis.Options{
		Addr:         "127.0.0.1:1",
		DialTimeout:  30 * time.Millisecond,
		ReadTimeout:  30 * time.Millisecond,
		WriteTimeout: 30 * time.Millisecond,
		MaxRetries:   0,
	})
	t.Cleanup(func() { _ = rdb.Close() })

	unreachable := NewClientFromGoRedis(rdb, 30*time.Millisecond, slog.New(slog.DiscardHandler))
	allowed, retryAfter, err = unreachable.Allow(ctx, "rl:unreachable", 1, time.Minute)
	if err != nil || !allowed || retryAfter != 0 {
		t.Fatalf("unreachable Allow = (%v, %v, %v), want fail-open (true, 0, nil)", allowed, retryAfter, err)
	}
	if unreachable.GetJSON(ctx, "cache:unreachable", &out) {
		t.Fatal("expected cache miss when Redis is unreachable")
	}
	unreachable.SetJSON(ctx, "cache:unreachable", cachedSample{ID: id}, time.Second)
	unreachable.DelKeys(ctx, "cache:unreachable", "cache:unreachable", "")
}

func TestClient_ConsumeOnceFailOpenOnNilClient(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	var nilClient *Client
	firstUse, err := nilClient.ConsumeOnce(ctx, "pow:used:nil", time.Minute)
	if err != nil || !firstUse {
		t.Fatalf("nil ConsumeOnce = (%v, %v), want fail-open (true, nil)", firstUse, err)
	}

	rdb := redis.NewClient(&redis.Options{
		Addr:         "127.0.0.1:1",
		DialTimeout:  30 * time.Millisecond,
		ReadTimeout:  30 * time.Millisecond,
		WriteTimeout: 30 * time.Millisecond,
		MaxRetries:   0,
	})
	t.Cleanup(func() { _ = rdb.Close() })

	unreachable := NewClientFromGoRedis(rdb, 30*time.Millisecond, slog.New(slog.DiscardHandler))
	firstUse, err = unreachable.ConsumeOnce(ctx, "pow:used:unreachable", time.Minute)
	if err != nil || !firstUse {
		t.Fatalf("unreachable ConsumeOnce = (%v, %v), want fail-open (true, nil)", firstUse, err)
	}
	firstUse, err = unreachable.ConsumeOnce(ctx, "   ", time.Minute)
	if err != nil || !firstUse {
		t.Fatalf("blank key ConsumeOnce = (%v, %v), want fail-open (true, nil)", firstUse, err)
	}
	firstUse, err = unreachable.ConsumeOnce(ctx, "pow:used:badttl", 0)
	if err != nil || !firstUse {
		t.Fatalf("non-positive TTL ConsumeOnce = (%v, %v), want fail-open (true, nil)", firstUse, err)
	}
	if nilClient.HasKey(ctx, "auth:blacklist:nil") {
		t.Fatal("nil HasKey returned true, want fail-open false")
	}
	nilClient.SetFlag(ctx, "auth:blacklist:nil", time.Minute)
	if unreachable.HasKey(ctx, "auth:blacklist:unreachable") || unreachable.HasKey(ctx, "   ") {
		t.Fatal("unreachable or blank HasKey returned true, want fail-open false")
	}
	unreachable.SetFlag(ctx, "auth:blacklist:unreachable", time.Minute)
	unreachable.SetFlag(ctx, "auth:blacklist:badttl", 0)
}

func TestClient_PeekAndResetFailOpenOnNilClient(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	var nilClient *Client
	allowed, retryAfter, err := nilClient.Peek(ctx, "rl:nil", 5)
	if err != nil || !allowed || retryAfter != 0 {
		t.Fatalf("nil Peek = (%v, %v, %v), want fail-open (true, 0, nil)", allowed, retryAfter, err)
	}
	if err := nilClient.Reset(ctx, "rl:nil"); err != nil {
		t.Fatalf("nil Reset = %v, want nil", err)
	}

	rdb := redis.NewClient(&redis.Options{
		Addr:         "127.0.0.1:1",
		DialTimeout:  30 * time.Millisecond,
		ReadTimeout:  30 * time.Millisecond,
		WriteTimeout: 30 * time.Millisecond,
		MaxRetries:   0,
	})
	t.Cleanup(func() { _ = rdb.Close() })

	unreachable := NewClientFromGoRedis(rdb, 30*time.Millisecond, slog.New(slog.DiscardHandler))
	allowed, retryAfter, err = unreachable.Peek(ctx, "rl:unreachable", 5)
	if err != nil || !allowed || retryAfter != 0 {
		t.Fatalf("unreachable Peek = (%v, %v, %v), want fail-open (true, 0, nil)", allowed, retryAfter, err)
	}
	if err := unreachable.Reset(ctx, "rl:unreachable"); err != nil {
		t.Fatalf("unreachable Reset = %v, want nil", err)
	}
}

func openLiveTestRedisClient(t *testing.T) *Client {
	t.Helper()
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		t.Skip("REDIS_URL not configured")
	}
	c, err := NewClient(redisURL, 500*time.Millisecond, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.rdb.FlushDB(t.Context()).Err(); err != nil {
		t.Fatalf("FlushDB: %v", err)
	}
	return c
}

func TestClient_LiveRedisRateLimit(t *testing.T) {
	ctx := t.Context()
	c := openLiveTestRedisClient(t)

	rlKey := "rl:live:" + uuid.NewString()
	for i := range 2 {
		allowed, retryAfter, err := c.Allow(ctx, rlKey, 2, 10*time.Second)
		if err != nil || !allowed || retryAfter != 0 {
			t.Fatalf("hit %d = (%v, %v, %v), want allowed", i+1, allowed, retryAfter, err)
		}
	}
	allowed3, retryAfter3, err := c.Allow(ctx, rlKey, 2, 10*time.Second)
	if err != nil || allowed3 || retryAfter3 < time.Second {
		t.Fatalf("hit 3 = (%v, %v, %v), want blocked with retryAfter >= 1s", allowed3, retryAfter3, err)
	}
}

func TestClient_LiveRedisJSONCache(t *testing.T) {
	ctx := t.Context()
	c := openLiveTestRedisClient(t)

	id := uuid.New()
	key := "cache:live:" + id.String()
	c.SetJSON(ctx, key, cachedSample{ID: id, Title: "Live Cached Sample"}, 5*time.Second)

	var got cachedSample
	if hit := c.GetJSON(ctx, key, &got); !hit || got.ID != id {
		t.Fatalf("GetJSON = (%+v, %v), want ID=%s", got, hit, id)
	}

	c.DelKeys(ctx, key)
	var after cachedSample
	if hit := c.GetJSON(ctx, key, &after); hit {
		t.Fatal("expected cache key invalidated after DelKeys")
	}
}

func TestClient_LiveRedisConsumeOnce(t *testing.T) {
	ctx := t.Context()
	c := openLiveTestRedisClient(t)

	key := "pow:used:live:" + uuid.NewString()
	first, err := c.ConsumeOnce(ctx, key, 10*time.Second)
	if err != nil || !first {
		t.Fatalf("first ConsumeOnce = (%v, %v), want (true, nil)", first, err)
	}
	second, err := c.ConsumeOnce(ctx, key, 10*time.Second)
	if err != nil || second {
		t.Fatalf("second ConsumeOnce = (%v, %v), want (false, nil)", second, err)
	}
}

func assertLivePeekState(t *testing.T, c *Client, key string, limit int, wantAllowed bool) {
	t.Helper()
	allowed, retryAfter, err := c.Peek(t.Context(), key, limit)
	if err != nil || allowed != wantAllowed || (wantAllowed && retryAfter != 0) || (!wantAllowed && retryAfter < time.Second) {
		t.Fatalf("Peek(%q) = (%v, %v, %v), wantAllowed=%v", key, allowed, retryAfter, err, wantAllowed)
	}
}

func assertLiveAllowOK(t *testing.T, c *Client, key string, limit int) {
	t.Helper()
	allowed, retryAfter, err := c.Allow(t.Context(), key, limit, 10*time.Second)
	if err != nil || !allowed || retryAfter != 0 {
		t.Fatalf("Allow(%q) = (%v, %v, %v), want allowed", key, allowed, retryAfter, err)
	}
}

func TestClient_LiveRedisPeekAndReset(t *testing.T) {
	ctx := t.Context()
	c := openLiveTestRedisClient(t)

	rlKey := "rl:live:peek:" + uuid.NewString()
	assertLivePeekState(t, c, rlKey, 2, true)
	for range 2 {
		assertLiveAllowOK(t, c, rlKey, 2)
	}
	for range 2 {
		assertLivePeekState(t, c, rlKey, 2, false)
	}
	if count, err := c.rdb.Get(ctx, rlKey).Int(); err != nil || count != 2 {
		t.Fatalf("counter after Peek = (%d, %v), want (2, nil)", count, err)
	}
	if err := c.Reset(ctx, rlKey); err != nil {
		t.Fatalf("Reset = %v, want nil", err)
	}
	assertLivePeekState(t, c, rlKey, 2, true)
	assertLiveAllowOK(t, c, rlKey, 2)
}

func TestClient_LiveRedisFlagAndHasKey(t *testing.T) {
	ctx := t.Context()
	c := openLiveTestRedisClient(t)

	key := "auth:blacklist:live:" + uuid.NewString()
	if c.HasKey(ctx, key) {
		t.Fatalf("HasKey(%q) = true before SetFlag, want false", key)
	}
	c.SetFlag(ctx, key, 10*time.Second)
	if !c.HasKey(ctx, key) {
		t.Fatalf("HasKey(%q) = false after SetFlag, want true", key)
	}
}
