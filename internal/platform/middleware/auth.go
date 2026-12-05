// Package middleware provides HTTP request logging, panic recovery, body limits, CORS, rate limiting, and JWT authentication.
package middleware

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/torikh42/treean/internal/shared"
)

type ctxKey string

const actorContextKey ctxKey = "auth_actor"

const (
	bearerPrefix        = "bearer "
	headerContentType   = "Content-Type"
	mimeApplicationJSON = "application/json"
)

// Authenticator verifies bearer JWT tokens.
type Authenticator interface {
	ParseJWT(ctx context.Context, tokenStr string) (shared.Actor, error)
}

// ActorFromContext extracts the authenticated Actor stored by NewHumaAuthMiddleware.
func ActorFromContext(ctx context.Context) (shared.Actor, bool) {
	if ctx == nil {
		return shared.Actor{}, false
	}
	actor, ok := ctx.Value(actorContextKey).(shared.Actor)
	return actor, ok
}

// NewHumaAuthMiddleware validates Bearer JWT tokens on protected Huma operations.
func NewHumaAuthMiddleware(
	api huma.API,
	auth Authenticator,
	logger *slog.Logger,
) func(ctx huma.Context, next func(huma.Context)) {
	_ = safeLogger(logger)
	return func(ctx huma.Context, next func(huma.Context)) {
		if ctx == nil || next == nil {
			return
		}
		op := ctx.Operation()
		if op == nil || len(op.Security) == 0 {
			next(ctx)
			return
		}
		if auth == nil {
			writeAuthErr(api, ctx, http.StatusUnauthorized, "unauthorized: auth verifier unavailable")
			return
		}

		tokenStr, hasBearer := parseBearerToken(ctx.Header("Authorization"))
		if !hasBearer {
			writeAuthErr(api, ctx, http.StatusUnauthorized, "missing authentication credentials")
			return
		}
		if tokenStr == "" {
			writeAuthErr(api, ctx, http.StatusUnauthorized, "unauthorized: empty bearer token")
			return
		}
		actor, err := auth.ParseJWT(ctx.Context(), tokenStr)
		if err != nil {
			writeAuthErr(api, ctx, http.StatusUnauthorized, "unauthorized: invalid or expired bearer token")
			return
		}
		next(huma.WithValue(ctx, actorContextKey, actor))
	}
}

func parseBearerToken(header string) (string, bool) {
	trimmed := strings.TrimSpace(header)
	if strings.EqualFold(trimmed, "bearer") {
		return "", true
	}
	if len(trimmed) > len(bearerPrefix) && strings.EqualFold(trimmed[:len(bearerPrefix)], bearerPrefix) {
		return strings.TrimSpace(trimmed[len(bearerPrefix):]), true
	}
	return "", false
}

func writeAuthErr(api huma.API, ctx huma.Context, status int, msg string) {
	if api != nil {
		// Huma logs marshaling/write failures internally when writing error responses.
		_ = huma.WriteErr(api, ctx, status, msg)
		return
	}
	ctx.SetHeader(headerContentType, mimeApplicationJSON)
	ctx.SetStatus(status)
	payload, err := json.Marshal(huma.NewError(status, msg))
	if err == nil {
		_, _ = ctx.BodyWriter().Write(payload)
	}
}
