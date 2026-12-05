package auth

import (
	"context"
	"log/slog"

	"github.com/torikh42/treean/internal/platform/server"
	"github.com/torikh42/treean/internal/shared"
)

// RegisterBody defines the JSON request body for user account registration.
type RegisterBody struct {
	Email    string `json:"email" format:"email" doc:"Unique email address"`
	Name     string `json:"name" minLength:"2" maxLength:"100" doc:"Full name"`
	Password string `json:"password" minLength:"6" maxLength:"72" doc:"Account password"`
	Role     string `json:"role" enum:"ORGANIZER,BUYER" doc:"User role"`
}

// RegisterOutput wraps the registration response payload.
type RegisterOutput struct {
	Body *AuthResult
}

// LoginBody defines the JSON request body for credential login.
type LoginBody struct {
	Email    string `json:"email" format:"email" doc:"Registered email"`
	Password string `json:"password" minLength:"1" doc:"Account password"`
}

// LoginOutput wraps the login response payload.
type LoginOutput struct {
	Body *AuthResult
}

// MeOutput wraps the authenticated user profile response payload.
type MeOutput struct {
	Body *User
}

// LogoutOutput wraps the logout revocation acknowledgement payload.
type LogoutOutput struct {
	Body struct {
		Revoked bool `json:"revoked" doc:"Indicates whether the caller token was accepted for revocation"`
	}
}

// Handler handles registration, credential login, and profile endpoints.
type Handler struct {
	svc    *Service
	logger *slog.Logger
}

// NewHandler constructs an auth Handler.
func NewHandler(svc *Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: server.SafeLogger(logger)}
}

// Register creates an organizer or buyer user and issues a signed Bearer JWT.
func (h *Handler) Register(ctx context.Context, in *struct{ Body RegisterBody }) (*RegisterOutput, error) {
	res, err := h.svc.Register(ctx, RegisterInput{
		Email:    in.Body.Email,
		Name:     in.Body.Name,
		Password: in.Body.Password,
		Role:     shared.Role(in.Body.Role),
	})
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	return &RegisterOutput{Body: res}, nil
}

// Login verifies user credentials and issues a signed Bearer JWT.
func (h *Handler) Login(ctx context.Context, in *struct{ Body LoginBody }) (*LoginOutput, error) {
	res, err := h.svc.Login(ctx, in.Body.Email, in.Body.Password)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	return &LoginOutput{Body: res}, nil
}

// Me returns the profile of the authenticated caller.
func (h *Handler) Me(ctx context.Context, _ *struct{}) (*MeOutput, error) {
	actor, err := server.RequireActor(ctx)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	user, err := h.svc.GetProfile(ctx, actor.ID)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	return &MeOutput{Body: user}, nil
}

// Logout revokes the authenticated caller's current Bearer JWT until its natural expiration.
func (h *Handler) Logout(ctx context.Context, _ *struct{}) (*LogoutOutput, error) {
	actor, err := server.RequireActor(ctx)
	if err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	if err := h.svc.Logout(ctx, actor); err != nil {
		return nil, server.MapServiceError(ctx, h.logger, err)
	}
	out := &LogoutOutput{}
	out.Body.Revoked = true
	return out, nil
}
