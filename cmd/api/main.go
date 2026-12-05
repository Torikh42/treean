// Package main is the HTTP server entrypoint for the event-ticketing API.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/torikh42/treean/internal/modules/auth"
	"github.com/torikh42/treean/internal/modules/events"
	"github.com/torikh42/treean/internal/modules/orders"
	"github.com/torikh42/treean/internal/modules/payments"
	"github.com/torikh42/treean/internal/platform/config"
	"github.com/torikh42/treean/internal/platform/middleware"
	"github.com/torikh42/treean/internal/platform/postgres"
	platformredis "github.com/torikh42/treean/internal/platform/redis"
	"github.com/torikh42/treean/internal/platform/security"
	"github.com/torikh42/treean/internal/platform/server"
)

const (
	defaultReadHeaderTimeout    = 5 * time.Second
	defaultIdleTimeout          = 60 * time.Second
	defaultShutdownTimeout      = 10 * time.Second
	defaultExpirySweepBatchSize = 50
	defaultPoWChallengeTTL      = 120 * time.Second
)

func main() {
	dumpPath := flag.String("dump-openapi", "", "write OpenAPI 3.1 JSON schema to path and exit")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if *dumpPath != "" {
		if err := dumpOpenAPISpec(logger, *dumpPath); err != nil {
			logger.Error("dumping OpenAPI spec failed", slog.String("error", err.Error()))
			os.Exit(1)
		}
		return
	}
	if err := run(logger); err != nil {
		logger.Error("application exited with error", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

func dumpOpenAPISpec(logger *slog.Logger, outPath string) error {
	h := buildHandler(logger, config.Config{JWTSecret: "openapi-export", WebhookSecret: "openapi-export"}, nil)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/openapi.json", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return fmt.Errorf("unexpected status %d from /openapi.json", rec.Code)
	}
	return os.WriteFile(outPath, rec.Body.Bytes(), 0o600)
}

// run initializes dependencies, runs migrations, starts background workers, and serves HTTP traffic.
func run(logger *slog.Logger) error {
	logger = safeLogger(logger)

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := postgres.NewPool(rootCtx, cfg)
	if err != nil {
		return fmt.Errorf("connecting database: %w", err)
	}
	defer pool.Close()

	if err := postgres.ApplyMigrations(rootCtx, pool); err != nil {
		return fmt.Errorf("applying migrations: %w", err)
	}
	logger.Info("database migrations and demo seed applied")

	redisClient, err := platformredis.NewClient(cfg.RedisURL, cfg.RedisTimeout, logger)
	if err != nil {
		return fmt.Errorf("initializing redis client: %w", err)
	}
	defer func() {
		if closeErr := redisClient.Close(); closeErr != nil {
			logger.Warn("closing redis client failed", slog.String("error", closeErr.Error()))
		}
	}()

	h, sweeper := buildApp(logger, cfg, pool, redisClient)
	srv := buildServer(cfg, h)

	ln, err := (&net.ListenConfig{}).Listen(rootCtx, "tcp", srv.Addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", srv.Addr, err)
	}

	workerCtx, cancelWorkers := context.WithCancel(rootCtx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sweeper.Start(workerCtx)
	}()
	// LIFO defers cancel workers and wait for exit before pool.Close executes.
	defer wg.Wait()
	defer cancelWorkers()

	if err := serveWithGracefulShutdown(rootCtx, logger, srv, ln); err != nil {
		return err
	}

	cancelWorkers()
	wg.Wait()
	logger.Info("graceful shutdown complete")
	return nil
}

// buildHandler wires domain modules and the Huma/Chi router without touching a live pool at construction time.
func buildHandler(logger *slog.Logger, cfg config.Config, pool *pgxpool.Pool) http.Handler {
	h, _ := buildApp(logger, cfg, pool, nil)
	return h
}

func buildApp(logger *slog.Logger, cfg config.Config, pool *pgxpool.Pool, redisClient *platformredis.Client) (http.Handler, *orders.ExpirySweeper) {
	log := safeLogger(logger)

	var authLimiter auth.RateLimiter
	if redisClient != nil && cfg.RateLimitEnabled {
		authLimiter = redisClient
	}
	authMod := auth.NewModule(pool, auth.Config{
		JWTSecret:    cfg.JWTSecret,
		LoginAcctMax: cfg.RateLimitLoginMax,
	}, authLimiter, log)
	if redisClient != nil {
		authMod.WithTokenBlacklist(redisClient)
	}

	eventsMod := events.NewModule(pool, redisClient, cfg.EventCacheTTL, log)
	ordersMod := orders.NewModule(pool, eventsMod.LookupClient(), eventsMod.CacheInvalidator(), log)
	eventsMod.SetExpiryClient(ordersMod.ExpiryClient())
	paymentsMod := payments.NewModule(
		pool,
		ordersMod.PaymentClient(),
		eventsMod.LookupClient(),
		eventsMod.CacheInvalidator(),
		cfg.WebhookSecret,
		log,
	)

	var db postgres.DBPinger
	if pool != nil {
		db = pool
	}

	var limiter middleware.RateLimiter
	var nonceStore middleware.NonceConsumer
	var powGuard middleware.ChallengeGuard
	if redisClient != nil && cfg.RateLimitEnabled {
		limiter = redisClient
		nonceStore = redisClient
		powSecret := cfg.PoWSecret
		if powSecret == "" {
			powSecret = cfg.JWTSecret
		}
		verifier, powErr := security.NewPoWVerifier(powSecret, cfg.PoWDifficulty, defaultPoWChallengeTTL)
		if powErr != nil {
			log.Warn("proof-of-work guard disabled due to invalid configuration", slog.String("error", powErr.Error()))
		} else {
			powGuard = verifier
		}
	}

	h := server.NewRouter(server.RouterDeps{
		Logger:        log,
		Authenticator: authMod.Authenticator(),
		System:        server.NewSystemHandler(db, log),
		Modules: []server.RouteRegistrar{
			authMod,
			eventsMod,
			ordersMod,
			paymentsMod,
		},
		RateLimiter: limiter,
		RateLimitPolicy: middleware.RateLimitPolicy{
			Enabled:         cfg.RateLimitEnabled && redisClient != nil,
			RegisterMax:     cfg.RateLimitRegisterMax,
			RegisterHardMax: cfg.RateLimitRegisterHardMax,
			LoginIPMax:      cfg.RateLimitLoginIPMax,
			LoginIPHardMax:  cfg.RateLimitLoginIPHardMax,
			OrderUserMax:    cfg.RateLimitOrderUserMax,
			OrderIPMax:      cfg.RateLimitOrderIPMax,
			Challenge:       powGuard,
			NonceStore:      nonceStore,
			PoWTTL:          defaultPoWChallengeTTL,
		},
		CORSAllowedOrigins: cfg.CORSAllowedOrigins,
	})

	return h, ordersMod.NewExpirySweeper(cfg.ExpirySweepInterval, defaultExpirySweepBatchSize)
}

// buildServer constructs an http.Server with explicit header, read, write, and idle timeouts.
func buildServer(cfg config.Config, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           h,
		ReadHeaderTimeout: defaultReadHeaderTimeout,
		ReadTimeout:       cfg.HTTPReadTimeout,
		WriteTimeout:      cfg.HTTPWriteTimeout,
		IdleTimeout:       defaultIdleTimeout,
	}
}

// serveWithGracefulShutdown serves ln until ctx is cancelled or the listener fails, then drains active requests.
func serveWithGracefulShutdown(
	ctx context.Context,
	logger *slog.Logger,
	srv *http.Server,
	ln net.Listener,
) error {
	logger = safeLogger(logger)
	if srv == nil {
		return errors.New("http server is required")
	}
	if ln == nil {
		return errors.New("network listener is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("http server listening", slog.String("addr", ln.Addr().String()))
		serveErr := srv.Serve(ln)
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	select {
	case serveErr, ok := <-errCh:
		if ok && serveErr != nil {
			return fmt.Errorf("serving http: %w", serveErr)
		}
		return nil
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), defaultShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		closeErr := srv.Close()
		serveErr := <-errCh
		return fmt.Errorf("shutting down http server: %w", errors.Join(err, closeErr, serveErr))
	}

	if serveErr, ok := <-errCh; ok && serveErr != nil {
		return fmt.Errorf("serving http: %w", serveErr)
	}
	return nil
}

// safeLogger guarantees a non-nil slog.Logger by falling back to a discard handler.
func safeLogger(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return logger
}
