# Design Spec: Modular Monolith Refactor (Monorepo-Microservice Compatible via HTTP Contracts)

Date: 2026-12-04
Product: Treean (`github.com/Torikh42/treean`)
Baseline Commit: `75604a8` (Branch: `refactor/backend-routes-package` / post PR #8)
Target Architecture ADR: `ADR-010` in [DECISIONS.md](../../../DECISIONS.md)
Ubiquitous Language: [GLOSSARY.md](../../../GLOSSARY.md)

## Intent & Context

Treean currently uses a horizontal layered architecture (`internal/domain`, `internal/handler`, `internal/service`, `internal/repository`, `internal/routes`). While effective for initial delivery, horizontal layering has created two structural friction points as domain logic evolves:

1. **Monolithic domain files:** `internal/repository/order_repo.go` has grown to 1,419 lines combining checkout row locking, buyer limit checks, idempotency, payment confirmation/failure, lazy & scheduled expiry sweeps, and query hydration in one file. Adding new features to `orders` forces touching shared horizontal layers (`interfaces.go`, `handler/`, `service/`, `repository/`, `routes/`) on every change.
2. **No module extraction seam for future monorepo microservices:** Cross-domain calls rely on broad repository interfaces (`internal/service/interfaces.go`) and direct repository DTO imports (`repository.CheckoutItemInput`, `repository.PaymentConfirmResult`). There is no automated guardrail preventing one domain from reaching into another domain's persistence internals, making a future transition to HTTP-connected services inside a monorepo unnecessarily risky.
3. **Finpro-only demo scaffolding:** `POST /api/v1/demo/flash-sale`, `GET /demo`, `FlashSaleLabPanel`, and `ALLOW_DEMO_HEADER_AUTH` (`X-User-ID` / `X-User-Role`) exist solely for the completed 5-minute 200-concurrent demo presentation and bypass normal authentication boundaries.

This spec refactors Treean into a **Go Modular Monolith** modeled after vertical domain slices (`D:\dignition\be-dignition\src\domains` + `src/infra/contracts` and `D:\siera\api-siera\src\modules`), while keeping future extraction into HTTP-communicating monorepo microservices (`net/http` JSON endpoints, no gRPC) clean and mechanical.

## Settled Design Decisions (`Q1`-`Q10`)

1. **Domain Modules (`Q1`):** Split into four vertical modules under `internal/modules/`:
   - `internal/modules/auth` (register, login, `/auth/me`, JWT issuance & validation, `users` repository)
   - `internal/modules/events` (event & ticket tier CRUD, organizer views, Redis catalog caching)
   - `internal/modules/orders` (checkout, idempotency, cancel, order queries, ticket issuance, 15-minute hold & `ExpirySweeper`)
   - `internal/modules/payments` (SHA-512 webhook verification, `payment_webhooks` audit log, demo simulate-payment endpoint)
2. **Cross-Module HTTP-Ready Seams (`Q2`):** Modules communicate across domain boundaries **only** through transport-neutral contracts in `internal/contracts/` with JSON-tagged request/response DTOs and `ctx context.Context` first parameters. In the monolith phase, concrete **Adapters** implement these contracts in-process (`adapter.go` per module). When extracting a module to an independent HTTP binary later, only the adapter swaps to a `net/http` client without altering domain service logic.
3. **Zero-Oversell ACID Boundary (`Q3` Option A):** Preserve the single PostgreSQL ACID transaction (`ORDER BY id ASC FOR UPDATE` on `ticket_types`, `pg_advisory_xact_lock`, `CHECK (remaining_quota >= 0)`) inside `internal/modules/orders/repo_checkout.go`, `repo_expiry.go`, and `repo_payment.go` during the monolith phase. Breaking `ticket_types` locking into separate HTTP reserve/release Saga calls happens **only** when physically splitting databases in a later microservice phase.
4. **API Backward Compatibility (`Q4`):** All surviving `/api/v1/*` routes (`auth`, `events`, `organizer/events`, `orders`, `webhooks/payment`, `orders/{id}/pay`, `/health`, `/docs`, `/openapi.json`) preserve identical HTTP paths, status codes, error codes (`APIError`), and JSON schemas.
5. **Documentation Artifacts (`Q5`):** Create root `GLOSSARY.md` (`domain-modeling`), update `DECISIONS.md` with `ADR-010` (superseding `ADR-002` and retiring finpro-only `ADR-008` pieces), and author this Spec + phased Implementation Plan under `docs/superpowers/`. Defer any issue-tracker scaffolding.
6. **Retire Finpro 200-Concurrent Demo (`Q6`):**
   - Remove backend `demo_service.go`, `demo_handler.go`, `demo_routes.go`, `web/` (`GET /demo`), `RATE_LIMIT_DEMO_FLASH_SALE_MAX`, `ALLOW_DEMO_HEADER_AUTH` (`X-User-ID`/`X-User-Role`), and `EnsureDemoUser`.
   - Clean up frontend `FlashSaleLabPanel` & `useFlashSaleLab`, rename `/flash-sale` route to `/webhook-lab` retaining `WebhookSimulatorPanel`, remove the `"Run 200x Flash Sale Test"` CTA button, and regenerate `frontend/openapi.json` + `@hey-api/openapi-ts` SDK + TanStack route tree.
   - Keep automated anti-oversell PostgreSQL concurrency verification in `tests/` using fast ~25-buyer JWT-authenticated integration coverage (`TestIntegration_ConcurrentCheckout_ZeroOversell`) so `ADR-003` & `ADR-004` stay continuously verified without demo shortcuts.
7. **Package Layout per Module (`Q7`):** Each module is 1 Go package split cleanly by concern (`module.go`, `model.go`, `handler.go`, `routes.go`, `service.go`, `repo*.go`, `adapter.go`, plus `worker_expiry.go` in `orders`). Specifically, `order_repo.go` (1,419 lines) decomposes into focused files (`repo.go`, `repo_checkout.go`, `repo_payment.go`, `repo_expiry.go`, `repo_query.go`).
8. **Payments vs Orders Ownership (`Q8`):** `payments` owns HTTP endpoints `/api/v1/webhooks/payment` and `/api/v1/orders/{id}/pay`, SHA-512 signature checks, and `payment_webhooks` persistence, delegating state transitions (`ConfirmPayment`, `FailPayment`, `GetOrder`) to `orders` via `contracts.OrderPaymentClient`. `orders` owns `orders`, `order_items`, `order_logs`, `tickets`, hold expiration, and `ExpirySweeper`.
9. **Single Entrypoint + Architecture Boundary Guard (`Q9`):** Keep single binary `cmd/api/main.go` wiring all modules for Phase 1. Add `internal/architecture_test.go` using `golang.org/x/tools/go/packages` (or stdlib `go/parser` + `go/build` with zero new `go.mod` dependencies) to fail CI whenever any `internal/modules/<A>` imports `internal/modules/<B>`, `internal/contracts` imports `pgx`/`redis`/modules, or `internal/shared` imports `platform`/`modules`.
10. **Minimal Shared Kernel (`Q10`):** Move `User`, `Event`/`TicketType`, `Order`/`OrderItem`/`OrderLog`, `Ticket`/`PaymentWebhook`, and signature helpers out of `internal/domain/` into their owning module's `model.go`. Move only `DomainError`, `ErrCode*`, `Actor`, and `Role` into `internal/shared/`. Retire `internal/domain/`, `internal/handler/`, `internal/service/`, `internal/repository/`, and `internal/routes/`.

## Target Directory Structure

```text
cmd/api/
  main.go                       # Slim composition root wiring platform + 4 modules + ExpirySweeper
  main_test.go
internal/
  architecture_test.go          # AST/import DAG test forbidding cross-module direct imports
  shared/                       # Minimal Shared Kernel (stdlib + uuid only)
    actor.go                    # Actor, Role (ORGANIZER, BUYER), ValidateAuthenticatedActor, RequireOrganizer
    errors.go                   # DomainError, ErrCode*, error constructors
    errors_test.go
  contracts/                    # Transport-neutral cross-module interfaces + JSON DTOs (no pgx/redis/module imports)
    events.go                   # EventLookupClient, EventCacheInvalidator, EventSummary, TicketTierSummary
    orders.go                   # OrderPaymentClient, OrderExpiryClient, OrderSummary, ConfirmPaymentRequest/Response, etc.
  platform/                     # Shared technical infrastructure (equivalent to dignition src/infra)
    config/
      config.go                 # Env config (demo header & flash-sale rate limit flags removed)
      config_test.go
    postgres/
      pool.go                   # pgxpool constructor + DBPinger
      migrator.go               # Embedded SQL migrator + advisory migration lock
      migrator_test.go
    redis/
      client.go                 # Fail-open Redis client wrapper (Allow, Peek, Reset, ConsumeOnce)
      event_cache.go            # EventCatalogCache implementation (uses contracts/events or module interface)
      ratelimit.go
      client_test.go
    security/
      pow.go                    # HMAC SHA-256 adaptive PoW issuer/verifier
      pow_test.go
      signature.go              # SHA-512 webhook HMAC compute & constant-time verify
      signature_test.go
    middleware/
      auth.go                   # Pure Bearer JWT Huma middleware (Authenticator interface, no X-User-ID backdoor)
      clientip.go
      cors.go
      logging.go
      ratelimit.go              # Adaptive PoW + per-user / per-IP Redis limiter
      middleware_test.go
      ratelimit_test.go
    server/
      error_mapper.go           # Huma ErrorFactory mapping shared.DomainError -> APIError
      error_mapper_test.go
      system.go                 # GET /health (DBPinger)
      router.go                 # Chi + Huma v2 assembly iterating ModuleRegistrars
      router_test.go
  modules/
    auth/
      module.go                 # NewModule(...) + RegisterRoutes(api) + ParseJWT authenticator export
      model.go                  # User + slog redaction
      jwt.go                    # HS256 JWT issue & parse
      repo.go                   # users SQL queries
      service.go                # Register, Login (pre-bcrypt email guard + lockout), Me
      handler.go                # Huma auth DTOs & handlers
      routes.go                 # /api/v1/auth/{register,login,me}
      auth_test.go              # Unit + resilience tests
    events/
      module.go                 # NewModule(...) + RegisterRoutes(api) + LookupClient()
      model.go                  # Event, TicketType validation invariants
      repo.go                   # events & ticket_types CRUD + FOR NO KEY UPDATE
      service.go                # Create, List (cached + lazy expiry via OrderExpiryClient), Get, OrganizerList, Update, Delete
      adapter.go                # Implements contracts.EventLookupClient
      handler.go
      routes.go                 # /api/v1/events*, /api/v1/organizer/events
      events_test.go
    orders/
      module.go                 # NewModule(...) + RegisterRoutes(api) + PaymentClient() + ExpiryClient() + NewExpirySweeper()
      model.go                  # Order, OrderItem, OrderLog, Ticket, CanPay/CanCancel, constants
      repo.go                   # Pool wrapper, validation helpers, idempotency conflict lookup
      repo_checkout.go          # CreateOrder, CreateOrderIdempotent, sorted FOR UPDATE, pg_advisory_xact_lock
      repo_payment.go           # ConfirmPayment, FailPaymentWithEvent, ticket code gen
      repo_expiry.go            # ExpireDueOrdersWithEvents, CancelOrder, restock SQL
      repo_query.go             # FindByID, ListByBuyer, item/ticket/log hydration
      service.go                # CreateOrderWithResult, CancelOrder, ListOrders, GetOrder
      adapter.go                # Implements contracts.OrderPaymentClient & contracts.OrderExpiryClient
      worker_expiry.go          # ExpirySweeper (immediate startup sweep + ticker)
      handler.go
      routes.go                 # /api/v1/orders*
      orders_test.go
    payments/
      module.go                 # NewModule(...) + RegisterRoutes(api)
      model.go                  # PaymentWebhook, WebhookOutcome
      repo.go                   # payment_webhooks audit persistence (outside business tx)
      service.go                # ProcessWebhook, PayOrderDemo (uses contracts.OrderPaymentClient & EventLookupClient)
      handler.go
      routes.go                 # /api/v1/webhooks/payment, /api/v1/orders/{id}/pay
      payments_test.go
```

## Module Dependency DAG & Import Rules

Allowed directed edges (enforced by `internal/architecture_test.go` using Go AST `go/parser` over all non-test `.go` files and test files in `internal/`):

- `internal/shared` -> Go stdlib + `github.com/google/uuid` ONLY.
- `internal/contracts` -> Go stdlib + `github.com/google/uuid` + `internal/shared` ONLY (NO `pgx`, `redis`, `huma`, `chi`, or `internal/modules/*`).
- `internal/platform/*` -> Go stdlib + third-party infra libs + `internal/shared` + `internal/contracts` (+ `migrations` in `platform/postgres`). MUST NOT import `internal/modules/*`.
- `internal/modules/<M>` -> Go stdlib + allowed libraries + `internal/shared` + `internal/contracts` + `internal/platform/*`. **FORBIDDEN** from importing any sibling `internal/modules/<N>` where `N != M`.
- `cmd/api` -> composition root; allowed to import `internal/shared`, `internal/contracts`, `internal/platform/*`, and `internal/modules/*`.

## HTTP-Microservice Migration Path (Phase 2 Readiness)

Every cross-module method signature in `internal/contracts/` obeys HTTP/JSON extractability rules:
1. Accepts `ctx context.Context` as first parameter.
2. Uses JSON-serializable DTO structs (no `pgx.Tx`, `*sql.Tx`, functions, or channels).
3. Propagates `shared.DomainError` codes cleanly so HTTP adapters can decode `APIError` back into matching `*shared.DomainError` status/codes (preserving `409 ORDER_EXPIRED`, `400 PAYMENT_AMOUNT_MISMATCH`, `403 FORBIDDEN`, `404` transparently across network hops).

Future service extraction path (out of scope for Phase 1):
- Mount an internal HTTP endpoint on `orders` (e.g. `/internal/v1/orders/{id}/confirm-payment`) + implement `httpOrderPaymentClient` in `internal/adapters/http/orders_client.go` satisfying `contracts.OrderPaymentClient`.
- Move `modules/orders` + `modules/payments` into separate binaries (`cmd/orders-api`, `cmd/payments-api`) inside the monorepo without modifying `payments.Service` or `orders.Service`.
- When databases split later, replace `repo_checkout.go` direct SQL against `ticket_types` with HTTP quota reserve/release + Saga compensation (accepting distributed Saga trade-offs documented in `ADR-010`).

## Verification & Rollout Gates

1. Zero unresolved cross-module imports: `go test -run TestModuleArchitectureBoundaries ./internal/...` passes.
2. All unit tests pass without external dependencies: `go test -race ./...`.
3. Integration suite (PostgreSQL + Redis) passes including `TestIntegration_ConcurrentCheckout_ZeroOversell` (25 concurrent JWT buyers racing for 10 tickets): `go test -race -tags=integration ./tests/...` (or live compose check).
4. Linter passes matching CI: `golangci-lint run` (v2.15.0 config `.golangci.yml`) returns 0 issues.
5. OpenAPI diff & frontend build/tests pass cleanly after removing `/api/v1/demo/flash-sale` and renaming `/flash-sale` -> `/webhook-lab`.

## Non-Goals

- Do NOT introduce gRPC, protobuf, message brokers (Kafka/RabbitMQ), or multi-binary `cmd/*` processes in this refactor.
- Do NOT split PostgreSQL schemas or deploy multiple databases in this refactor.
- Do NOT alter SQL locking queries (`ADR-003`, `ADR-004`, `ADR-005`) or rate-limiting PoW math (`ADR-009`).
- Do NOT modify SQL migration files `001`..`003` (additive schema safety preserved; `002_seed_demo.sql` can remain intact as historical migration or only app-layer demo endpoints removed).
