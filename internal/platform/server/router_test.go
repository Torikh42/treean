package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/torikh42/treean/internal/platform/middleware"
	"github.com/torikh42/treean/internal/platform/server"
	"github.com/torikh42/treean/internal/shared"
)

type fakePinger struct {
	err         error
	hasDeadline bool
}

func (f *fakePinger) Ping(ctx context.Context) error {
	_, f.hasDeadline = ctx.Deadline()
	return f.err
}

type fakeAuthenticator struct {
	actor shared.Actor
	err   error
}

func (f fakeAuthenticator) ParseJWT(context.Context, string) (shared.Actor, error) {
	return f.actor, f.err
}

type stubRegistrar struct{}

func (stubRegistrar) RegisterRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "ping-protected",
		Method:      http.MethodGet,
		Path:        "/api/v1/protected-ping",
		Security:    server.BearerSecurity(),
	}, func(ctx context.Context, _ *struct{}) (*struct {
		Body struct {
			ActorID string `json:"actor_id"`
		}
	}, error) {
		actor, err := server.RequireActor(ctx)
		if err != nil {
			return nil, server.MapServiceError(ctx, nil, err)
		}
		out := &struct {
			Body struct {
				ActorID string `json:"actor_id"`
			}
		}{}
		out.Body.ActorID = actor.ID.String()
		return out, nil
	})
}

func TestRouter_HealthOpenAPIAndModuleAuth(t *testing.T) {
	t.Parallel()

	pinger := &fakePinger{}
	uid := uuid.New()
	h := server.NewRouter(server.RouterDeps{
		System:        server.NewSystemHandler(pinger, nil),
		Authenticator: fakeAuthenticator{actor: shared.Actor{ID: uid, Role: shared.RoleBuyer}},
		Modules:       []server.RouteRegistrar{nil, stubRegistrar{}},
	})

	healthRec := httptest.NewRecorder()
	h.ServeHTTP(healthRec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/health", nil))
	if healthRec.Code != http.StatusOK || !pinger.hasDeadline {
		t.Fatalf("healthy probe = (%d, deadline=%v), want (200, true)", healthRec.Code, pinger.hasDeadline)
	}

	unhealthy := server.NewRouter(server.RouterDeps{
		System: server.NewSystemHandler(&fakePinger{err: errors.New("db down")}, nil),
	})
	downRec := httptest.NewRecorder()
	unhealthy.ServeHTTP(downRec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/health", nil))
	if downRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unhealthy status = %d, want 503", downRec.Code)
	}

	specRec := httptest.NewRecorder()
	h.ServeHTTP(specRec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/openapi.json", nil))
	if specRec.Code != http.StatusOK || !strings.Contains(specRec.Body.String(), "/api/v1/protected-ping") {
		t.Fatalf("openapi spec missing mounted module path: status=%d", specRec.Code)
	}

	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/protected-ping", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", unauthRec.Code)
	}

	authReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/protected-ping", nil)
	authReq.Header.Set("Authorization", "Bearer valid")
	authRec := httptest.NewRecorder()
	h.ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK {
		t.Fatalf("authenticated status = %d, want 200 (%s)", authRec.Code, authRec.Body.String())
	}
	var payload map[string]string
	if err := json.Unmarshal(authRec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["actor_id"] != uid.String() {
		t.Fatalf("actor_id = %q, want %q", payload["actor_id"], uid.String())
	}
	_ = middleware.ClientIPFromContext(context.Background())
}
