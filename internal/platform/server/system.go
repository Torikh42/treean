package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/torikh42/treean/internal/platform/postgres"
)

const (
	healthPingTimeout   = 2 * time.Second
	mimeApplicationJSON = "application/json"
)

// SystemHandler serves infrastructure health probes.
type SystemHandler struct {
	db     postgres.DBPinger
	logger *slog.Logger
}

// NewSystemHandler constructs a SystemHandler for /health checks.
func NewSystemHandler(db postgres.DBPinger, logger *slog.Logger) *SystemHandler {
	return &SystemHandler{
		db:     db,
		logger: SafeLogger(logger),
	}
}

// Health verifies PostgreSQL reachability and responds 200 ok or 503 unhealthy.
func (h *SystemHandler) Health(w http.ResponseWriter, req *http.Request) {
	if h == nil || h.db == nil {
		WriteRawResponse(w, http.StatusServiceUnavailable, mimeApplicationJSON, []byte(`{"status":"unhealthy"}`))
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), healthPingTimeout)
	defer cancel()
	if err := h.db.Ping(ctx); err != nil {
		h.logger.WarnContext(ctx, "health check ping failed", slog.String("error", err.Error()))
		WriteRawResponse(w, http.StatusServiceUnavailable, mimeApplicationJSON, []byte(`{"status":"unhealthy"}`))
		return
	}
	WriteRawResponse(w, http.StatusOK, mimeApplicationJSON, []byte(`{"status":"ok"}`))
}
