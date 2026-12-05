package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/torikh42/treean/internal/platform/middleware"
	"github.com/torikh42/treean/internal/platform/server"
	"github.com/torikh42/treean/internal/shared"
	"golang.org/x/crypto/bcrypt"
)

var _ middleware.Authenticator = (*Service)(nil)

type mockUserRepo struct {
	mu           sync.Mutex
	usersByEmail map[string]*User
	usersByID    map[uuid.UUID]*User
	createErr    error
	findEmailErr error
	findIDErr    error
	findCalls    int
}

func newMockUserRepo() *mockUserRepo {
	return &mockUserRepo{
		usersByEmail: make(map[string]*User),
		usersByID:    make(map[uuid.UUID]*User),
	}
}

func (m *mockUserRepo) Create(_ context.Context, u *User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.createErr != nil {
		return m.createErr
	}
	u.Email = normalizeEmail(u.Email)
	if _, exists := m.usersByEmail[u.Email]; exists {
		return shared.NewDomainError(http.StatusConflict, shared.ErrCodeEmailAlreadyExists, "email already registered")
	}
	clone := *u
	m.usersByEmail[u.Email] = &clone
	m.usersByID[u.ID] = &clone
	return nil
}

func (m *mockUserRepo) FindByEmail(_ context.Context, email string) (*User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.findCalls++
	if m.findEmailErr != nil {
		return nil, m.findEmailErr
	}
	u, ok := m.usersByEmail[normalizeEmail(email)]
	if !ok {
		return nil, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeInvalidCredentials, "invalid email or password")
	}
	clone := *u
	return &clone, nil
}

func (m *mockUserRepo) FindByID(_ context.Context, id uuid.UUID) (*User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.findIDErr != nil {
		return nil, m.findIDErr
	}
	u, ok := m.usersByID[id]
	if !ok {
		return nil, shared.NewDomainError(http.StatusUnauthorized, shared.ErrCodeUnauthorized, "user not found")
	}
	clone := *u
	return &clone, nil
}

type memoryStatefulRateLimiter struct {
	mu       sync.Mutex
	counts   map[string]int
	resets   []string
	keys     []string
	allowErr error
	peekErr  error
	resetErr error
	forceNo  bool
	wait     time.Duration
}

func newMemoryStatefulRateLimiter() *memoryStatefulRateLimiter {
	return &memoryStatefulRateLimiter{counts: make(map[string]int)}
}

func (m *memoryStatefulRateLimiter) Allow(_ context.Context, key string, limit int, window time.Duration) (bool, time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys = append(m.keys, key)
	if m.allowErr != nil {
		return false, 0, m.allowErr
	}
	if m.forceNo {
		return false, m.wait, nil
	}
	m.counts[key]++
	if m.counts[key] > limit {
		return false, window, nil
	}
	return true, 0, nil
}

func (m *memoryStatefulRateLimiter) Peek(_ context.Context, key string, limit int) (bool, time.Duration, error) {
	if m.peekErr != nil {
		return false, 0, m.peekErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.counts[key] >= limit {
		return false, 15 * time.Minute, nil
	}
	return true, 0, nil
}

func (m *memoryStatefulRateLimiter) Reset(_ context.Context, key string) error {
	if m.resetErr != nil {
		return m.resetErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.counts, key)
	m.resets = append(m.resets, key)
	return nil
}

func assertDomainErr(t *testing.T, err error, wantStatus int, wantCode string) {
	t.Helper()
	de, ok := errors.AsType[*shared.DomainError](err)
	if !ok {
		t.Fatalf("expected *shared.DomainError, got %T (%v)", err, err)
	}
	if de.HTTPStatus != wantStatus || de.Code != wantCode {
		t.Fatalf("got (%d, %q), want (%d, %q)", de.HTTPStatus, de.Code, wantStatus, wantCode)
	}
}

func captureClientIPContext(t *testing.T, remoteAddr string) context.Context {
	t.Helper()
	ctxCh := make(chan context.Context, 1)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/login", nil)
	req.RemoteAddr = remoteAddr
	middleware.WithClientIP(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ctxCh <- r.Context()
	})).ServeHTTP(httptest.NewRecorder(), req)
	return <-ctxCh
}

func emailHashForTest(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return hex.EncodeToString(sum[:8])
}

func TestUser_LogValueRedactsPasswordHash(t *testing.T) {
	t.Parallel()

	u := User{
		ID:           uuid.New(),
		Email:        "alice@event.local",
		Name:         "Alice",
		PasswordHash: "super-secret-bcrypt-hash",
		Role:         shared.RoleOrganizer,
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("user loaded", slog.Any("user", u))
	if strings.Contains(buf.String(), u.PasswordHash) || !strings.Contains(buf.String(), redactedValue) {
		t.Fatalf("user LogValue did not redact password hash: %s", buf.String())
	}
}

func TestNormalizeEmailAndMapUserCreateError(t *testing.T) {
	t.Parallel()

	if got := normalizeEmail("  Buyer1@Event.LOCAL "); got != "buyer1@event.local" {
		t.Fatalf("normalizeEmail = %q", got)
	}
	if err := mapUserCreateError(nil); err != nil {
		t.Fatalf("mapUserCreateError(nil) = %v, want nil", err)
	}
	dupErr := mapUserCreateError(fmt.Errorf("tx: %w", &pgconn.PgError{Code: "23505", ConstraintName: "users_email_key"}))
	assertDomainErr(t, dupErr, http.StatusConflict, shared.ErrCodeEmailAlreadyExists)

	otherUnique := mapUserCreateError(&pgconn.PgError{Code: "23505", ConstraintName: "users_pkey"})
	if _, ok := errors.AsType[*shared.DomainError](otherUnique); ok {
		t.Fatalf("expected non-email unique constraint not to map to DomainError: %v", otherUnique)
	}
}

func TestAuthService_GuardsAndValidation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	validIn := RegisterInput{Email: "user@event.local", Name: "Alice", Password: "password1", Role: shared.RoleBuyer}

	var nilSvc *Service
	if _, err := nilSvc.Register(ctx, validIn); err == nil {
		t.Fatal("expected nil Register error")
	}
	if _, err := nilSvc.Login(ctx, "a@b.com", "password1"); err == nil {
		t.Fatal("expected nil Login error")
	}
	if _, err := nilSvc.GetProfile(ctx, uuid.New()); err == nil {
		t.Fatal("expected nil GetProfile error")
	}
	if _, err := nilSvc.ParseJWT(ctx, "tok"); err == nil {
		t.Fatal("expected nil ParseJWT error")
	}

	repo := newMockUserRepo()
	for _, secret := range []string{"", "   "} {
		noSecret := NewService(repo, secret)
		if _, err := noSecret.Register(ctx, validIn); err == nil {
			t.Fatal("expected missing secret Register error")
		}
		if _, err := noSecret.Login(ctx, "a@b.com", "password1"); err == nil {
			t.Fatal("expected missing secret Login error")
		}
		_, parseErr := noSecret.ParseJWT(ctx, "tok")
		assertDomainErr(t, parseErr, http.StatusUnauthorized, shared.ErrCodeUnauthorized)
	}

	invalidCases := []struct {
		name string
		in   RegisterInput
	}{
		{"invalid role", RegisterInput{Email: "u@event.local", Name: "Alice", Password: "password1", Role: shared.Role("ADMIN")}},
		{"empty email", RegisterInput{Email: "   ", Name: "Alice", Password: "password1", Role: shared.RoleBuyer}},
		{"display name email", RegisterInput{Email: "Alice <alice@event.local>", Name: "Alice", Password: "password1", Role: shared.RoleBuyer}},
		{"malformed email", RegisterInput{Email: "not-an-email", Name: "Alice", Password: "password1", Role: shared.RoleBuyer}},
		{"name too short", RegisterInput{Email: "a@event.local", Name: " A ", Password: "password1", Role: shared.RoleBuyer}},
		{"name too long", RegisterInput{Email: "a@event.local", Name: strings.Repeat("a", 101), Password: "password1", Role: shared.RoleBuyer}},
		{"password short", RegisterInput{Email: "a@event.local", Name: "Alice", Password: "12345", Role: shared.RoleBuyer}},
		{"password spaces", RegisterInput{Email: "a@event.local", Name: "Alice", Password: "      ", Role: shared.RoleBuyer}},
		{"password >72 bytes", RegisterInput{Email: "a@event.local", Name: "Alice", Password: strings.Repeat("p", 73), Role: shared.RoleBuyer}},
	}
	svc := NewService(repo, "test-secret")
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := svc.Register(ctx, tc.in)
			assertDomainErr(t, err, http.StatusUnprocessableEntity, shared.ErrCodeValidation)
		})
	}
}

func TestAuthService_RegisterLoginAndProfileFlow(t *testing.T) {
	t.Parallel()

	repo := newMockUserRepo()
	svc := NewService(repo, "test-jwt-secret")

	res, err := svc.Register(t.Context(), RegisterInput{
		Email:    "  Alice@Event.LOCAL ",
		Name:     "  Alice Builder  ",
		Password: strings.Repeat("s", 72),
		Role:     shared.RoleOrganizer,
	})
	if err != nil {
		t.Fatalf("Register error: %v", err)
	}
	if res.User.Email != "alice@event.local" || res.User.Name != "Alice Builder" {
		t.Fatalf("unexpected user: %+v", res.User)
	}
	actor, err := svc.ParseJWT(t.Context(), res.AccessToken)
	if err != nil {
		t.Fatalf("ParseJWT failed: %v", err)
	}
	if actor.ID != res.User.ID || actor.Role != shared.RoleOrganizer {
		t.Fatalf("unexpected actor: %+v", actor)
	}

	_, dupErr := svc.Register(t.Context(), RegisterInput{
		Email: "alice@event.local", Name: "Alice", Password: "password1", Role: shared.RoleBuyer,
	})
	assertDomainErr(t, dupErr, http.StatusConflict, shared.ErrCodeEmailAlreadyExists)

	loginRes, err := svc.Login(t.Context(), "  ALICE@Event.Local ", strings.Repeat("s", 72))
	if err != nil || loginRes.AccessToken == "" {
		t.Fatalf("Login failed: res=%v err=%v", loginRes, err)
	}

	_, badCredErr := svc.Login(t.Context(), "alice@event.local", "wrong")
	assertDomainErr(t, badCredErr, http.StatusUnauthorized, shared.ErrCodeInvalidCredentials)

	profile, err := svc.GetProfile(t.Context(), res.User.ID)
	if err != nil || profile.ID != res.User.ID {
		t.Fatalf("GetProfile = (%+v, %v)", profile, err)
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatalf("marshal profile: %v", err)
	}
	if strings.Contains(string(raw), "password_hash") {
		t.Fatalf("GetProfile JSON leaked password hash: %s", string(raw))
	}
}

func TestAuthService_ParseJWTRejectsInvalidTokens(t *testing.T) {
	t.Parallel()

	secret := "jwt-parse-secret"
	svc := NewService(newMockUserRepo(), secret)

	signWith := func(method jwt.SigningMethod, key any, claims jwt.MapClaims) string {
		tok := jwt.NewWithClaims(method, claims)
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatalf("sign token failed: %v", err)
		}
		return s
	}

	now := time.Now().UTC()
	cases := []struct {
		name  string
		token string
	}{
		{"empty token", "   "},
		{"malformed token", "not.a.jwt"},
		{"wrong secret", signWith(jwt.SigningMethodHS256, []byte("other"), jwt.MapClaims{"sub": uuid.NewString(), "role": "BUYER", "exp": now.Add(time.Hour).Unix()})},
		{"missing exp", signWith(jwt.SigningMethodHS256, []byte(secret), jwt.MapClaims{"sub": uuid.NewString(), "role": "BUYER"})},
		{"expired token", signWith(jwt.SigningMethodHS256, []byte(secret), jwt.MapClaims{"sub": uuid.NewString(), "role": "BUYER", "exp": now.Add(-time.Minute).Unix()})},
		{"disallowed HS512", signWith(jwt.SigningMethodHS512, []byte(secret), jwt.MapClaims{"sub": uuid.NewString(), "role": "BUYER", "exp": now.Add(time.Hour).Unix()})},
		{"nil UUID sub", signWith(jwt.SigningMethodHS256, []byte(secret), jwt.MapClaims{"sub": uuid.Nil.String(), "role": "BUYER", "exp": now.Add(time.Hour).Unix()})},
		{"invalid role", signWith(jwt.SigningMethodHS256, []byte(secret), jwt.MapClaims{"sub": uuid.NewString(), "role": "SUPERADMIN", "exp": now.Add(time.Hour).Unix()})},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := svc.ParseJWT(t.Context(), tc.token)
			assertDomainErr(t, err, http.StatusUnauthorized, shared.ErrCodeUnauthorized)
		})
	}
}

func TestAuthService_LoginAccountBucketRateLimit(t *testing.T) {
	t.Parallel()

	ctx := captureClientIPContext(t, "203.0.113.10:12345")
	blockedLimiter := &memoryStatefulRateLimiter{counts: make(map[string]int), forceNo: true, wait: 15 * time.Second}
	blockedSvc := NewService(newMockUserRepo(), "jwt-secret").WithLoginRateLimiter(blockedLimiter, 5)

	_, err := blockedSvc.Login(ctx, "User@Example.com", "secret123")
	assertDomainErr(t, err, http.StatusTooManyRequests, shared.ErrCodeRateLimited)
	if de, ok := errors.AsType[*shared.DomainError](err); !ok || de.RetryAfterSeconds != 15 {
		t.Fatalf("expected RetryAfterSeconds=15, got %v", err)
	}
	if len(blockedLimiter.keys) != 1 || !strings.HasPrefix(blockedLimiter.keys[0], "rl:login:acct:") {
		t.Fatalf("expected account bucket keyed by email hash, got %v", blockedLimiter.keys)
	}
}

func TestAuthService_LoginFailLockoutResetAndIPScope(t *testing.T) {
	t.Parallel()

	repo := newMockUserRepo()
	hash, err := bcrypt.GenerateFromPassword([]byte("right-password"), bcryptCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	const targetEmail = "lockout@event.local"
	if err := repo.Create(t.Context(), &User{
		ID: uuid.New(), Email: targetEmail, Name: "Lockout User", PasswordHash: string(hash), Role: shared.RoleBuyer,
	}); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	limiter := newMemoryStatefulRateLimiter()
	svc := NewService(repo, "jwt-secret").WithLoginRateLimiter(limiter, 20)
	failCtx := captureClientIPContext(t, "103.1.2.3:9999")
	failKey := "rl:login:fail:103.1.2.3:" + emailHashForTest(targetEmail)

	for range 4 {
		_, lerr := svc.Login(failCtx, targetEmail, "wrong-password")
		assertDomainErr(t, lerr, http.StatusUnauthorized, shared.ErrCodeInvalidCredentials)
	}
	if _, lerr := svc.Login(failCtx, targetEmail, "right-password"); lerr != nil {
		t.Fatalf("expected login reset on 5th valid attempt, got %v", lerr)
	}
	if limiter.counts[failKey] != 0 || len(limiter.resets) != 1 || limiter.resets[0] != failKey {
		t.Fatalf("expected Reset(%q) on success, counts=%v resets=%v", failKey, limiter.counts, limiter.resets)
	}

	for range 5 {
		_, lerr := svc.Login(failCtx, targetEmail, "wrong-password")
		assertDomainErr(t, lerr, http.StatusUnauthorized, shared.ErrCodeInvalidCredentials)
	}
	callsBeforeLockout := repo.findCalls
	_, lockedErr := svc.Login(failCtx, targetEmail, "right-password")
	assertDomainErr(t, lockedErr, http.StatusTooManyRequests, shared.ErrCodeRateLimited)
	if repo.findCalls != callsBeforeLockout {
		t.Fatalf("FindByEmail called during pre-bcrypt lockout: before=%d after=%d", callsBeforeLockout, repo.findCalls)
	}

	// Other IP is unaffected by attacker's failed-attempt lockout.
	otherIPCtx := captureClientIPContext(t, "198.51.100.77:2222")
	if _, lerr := svc.Login(otherIPCtx, targetEmail, "right-password"); lerr != nil {
		t.Fatalf("expected other IP to log in cleanly, got %v", lerr)
	}
}

func TestAuthService_LoginDummyBcryptTimingParity(t *testing.T) {
	t.Parallel()

	svc := NewService(newMockUserRepo(), "jwt-secret")
	start := time.Now()
	_, missingErr := svc.Login(t.Context(), "missing@event.local", "any-password")
	assertDomainErr(t, missingErr, http.StatusUnauthorized, shared.ErrCodeInvalidCredentials)
	if elapsed := time.Since(start); elapsed < 5*time.Millisecond {
		t.Fatalf("expected dummy bcrypt parity latency (>=5ms), got %v", elapsed)
	}
}

func TestAuthModule_HTTPRoutesAndMeEndpoint(t *testing.T) {
	t.Parallel()

	repo := newMockUserRepo()
	svc := NewService(repo, "http-test-secret")
	mod := &Module{
		service: svc,
		handler: NewHandler(svc, nil),
	}

	r := server.NewRouter(server.RouterDeps{
		Authenticator: mod.Authenticator(),
		Modules:       []server.RouteRegistrar{mod},
	})

	regBody := `{"email":"buyer@event.local","name":"Buyer One","password":"password123","role":"BUYER"}`
	regReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/register", strings.NewReader(regBody))
	regReq.Header.Set("Content-Type", "application/json")
	regRec := httptest.NewRecorder()
	r.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register status = %d, want 201 (%s)", regRec.Code, regRec.Body.String())
	}

	var authRes AuthResult
	if err := json.Unmarshal(regRec.Body.Bytes(), &authRes); err != nil {
		t.Fatalf("decode AuthResult: %v", err)
	}
	if authRes.AccessToken == "" || authRes.User == nil {
		t.Fatalf("unexpected AuthResult: %+v", authRes)
	}

	meReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+authRes.AccessToken)
	meRec := httptest.NewRecorder()
	r.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("/auth/me status = %d, want 200 (%s)", meRec.Code, meRec.Body.String())
	}
}

type memoryFlagStore struct {
	mu    sync.Mutex
	flags map[string]time.Duration
}

func (m *memoryFlagStore) SetFlag(_ context.Context, key string, ttl time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.flags == nil {
		m.flags = make(map[string]time.Duration)
	}
	m.flags[key] = ttl
}

func (m *memoryFlagStore) HasKey(_ context.Context, key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.flags[key]
	return ok
}

func TestAuthService_JWTBlacklistAndLogout(t *testing.T) {
	t.Parallel()

	store := &memoryFlagStore{}
	bl := NewRedisTokenBlacklist(store)
	svc := NewService(newMockUserRepo(), "blacklist-secret").WithTokenBlacklist(bl)

	u := &User{ID: uuid.New(), Email: "buyer@event.local", Role: shared.RoleBuyer}
	tok, err := IssueJWT([]byte("blacklist-secret"), u, time.Hour)
	if err != nil {
		t.Fatalf("IssueJWT: %v", err)
	}

	actor, err := svc.ParseJWT(t.Context(), tok)
	if err != nil {
		t.Fatalf("ParseJWT before logout failed: %v", err)
	}
	if actor.TokenID == "" || actor.TokenExpiresAt.IsZero() {
		t.Fatalf("expected non-empty jti and exp on Actor, got %+v", actor)
	}

	if err := svc.Logout(t.Context(), actor); err != nil {
		t.Fatalf("Logout failed: %v", err)
	}
	ttl, exists := store.flags[blacklistKeyPrefix+actor.TokenID]
	if !exists || ttl <= 0 {
		t.Fatalf("expected blacklisted key with positive TTL, got exists=%v ttl=%v", exists, ttl)
	}

	_, revokedErr := svc.ParseJWT(t.Context(), tok)
	assertDomainErr(t, revokedErr, http.StatusUnauthorized, shared.ErrCodeUnauthorized)

	var nilBL *RedisTokenBlacklist
	nilBL.Revoke(t.Context(), actor.TokenID, time.Minute)
	if nilBL.IsRevoked(t.Context(), actor.TokenID) || bl.IsRevoked(t.Context(), "   ") {
		t.Fatal("nil or blank IsRevoked unexpectedly returned true")
	}
}

func TestAuthModule_LogoutEndpointRevokesToken(t *testing.T) {
	t.Parallel()

	repo := newMockUserRepo()
	store := &memoryFlagStore{}
	svc := NewService(repo, "logout-http-secret")
	mod := (&Module{
		service: svc,
		handler: NewHandler(svc, nil),
	}).WithTokenBlacklist(store)

	r := server.NewRouter(server.RouterDeps{
		Authenticator: mod.Authenticator(),
		Modules:       []server.RouteRegistrar{mod},
	})

	unauthReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/logout", nil)
	unauthRec := httptest.NewRecorder()
	r.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated logout = %d, want 401", unauthRec.Code)
	}

	regReq := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/api/v1/auth/register",
		strings.NewReader(`{"email":"logout@event.local","name":"Logout User","password":"password123","role":"BUYER"}`),
	)
	regReq.Header.Set("Content-Type", "application/json")
	regRec := httptest.NewRecorder()
	r.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register = (%d, %s)", regRec.Code, regRec.Body.String())
	}

	var authRes AuthResult
	if err := json.Unmarshal(regRec.Body.Bytes(), &authRes); err != nil {
		t.Fatalf("decode AuthResult: %v", err)
	}

	logoutReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/logout", nil)
	logoutReq.Header.Set("Authorization", "Bearer "+authRes.AccessToken)
	logoutRec := httptest.NewRecorder()
	r.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK || !strings.Contains(logoutRec.Body.String(), `"revoked":true`) {
		t.Fatalf("logout = (%d, %s), want 200 revoked=true", logoutRec.Code, logoutRec.Body.String())
	}

	meReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+authRes.AccessToken)
	meRec := httptest.NewRecorder()
	r.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusUnauthorized {
		t.Fatalf("/auth/me after logout = %d, want 401 (%s)", meRec.Code, meRec.Body.String())
	}
}
