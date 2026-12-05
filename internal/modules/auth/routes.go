package auth

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/torikh42/treean/internal/platform/server"
)

const authTag = "Auth"

func registerRoutes(api huma.API, h *Handler) {
	if h == nil {
		return
	}

	huma.Register(api, huma.Operation{
		OperationID:   "register-user",
		Method:        http.MethodPost,
		Path:          "/api/v1/auth/register",
		Summary:       "Register an organizer or buyer account",
		Tags:          []string{authTag},
		DefaultStatus: http.StatusCreated,
	}, h.Register)

	huma.Register(api, huma.Operation{
		OperationID: "login-user",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/login",
		Summary:     "Login with email and password to receive a Bearer JWT",
		Tags:        []string{authTag},
	}, h.Login)

	huma.Register(api, huma.Operation{
		OperationID: "get-me",
		Method:      http.MethodGet,
		Path:        "/api/v1/auth/me",
		Summary:     "Get authenticated user profile",
		Tags:        []string{authTag},
		Security:    server.BearerSecurity(),
	}, h.Me)

	huma.Register(api, huma.Operation{
		OperationID: "logout-user",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/logout",
		Summary:     "Revoke the current Bearer JWT until its natural expiration",
		Tags:        []string{authTag},
		Security:    server.BearerSecurity(),
	}, h.Logout)
}
