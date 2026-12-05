# Modular Monolith Refactor Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Refactor `github.com/torikh42/treean` from a horizontal layered codebase (`internal/domain`, `internal/handler`, `internal/service`, `internal/repository`, `internal/routes`) into a vertical **Go Modular Monolith** (`internal/modules/{auth,events,orders,payments}`, `internal/contracts/`, `internal/platform/`, `internal/shared/`) ready for future HTTP-based monorepo microservice extraction, while removing the completed finpro 200-concurrent demo endpoint and header-auth backdoor.

**Architecture:** Each domain (`auth`, `events`, `orders`, `payments`) becomes an isolated Go package owning its domain models, Huma HTTP handlers/routes, business service, persistence, and `contracts` adapter. Modules never import each other directly (enforced by an automated Go AST boundary test in `internal/architecture_test.go`); cross-module calls flow strictly through JSON-ready `contracts` interfaces so any adapter can swap to `net/http` clients in a later microservice split. Inside the monolith, `orders` keeps its atomic single-PostgreSQL-transaction locking (`ADR-003`, `ADR-004`), while `order_repo.go` (1,419 lines) decomposes cleanly into per-concern files (`repo.go`, `repo_checkout.go`, `repo_payment.go`, `repo_expiry.go`, `repo_query.go`).

**Tech Stack:** Go `1.26.2`, `pgx/v5`, `go-chi/chi/v5`, `Huma v2`, `go-redis/v9`, React 19 + TanStack Router + `@hey-api/openapi-ts`. Zero new Go or npm dependencies.

**Spec:** [docs/superpowers/specs/2026-12-04-modular-monolith-refactor-design.md](../specs/2026-12-04-modular-monolith-refactor-design.md)
**ADRs & Glossary:** `ADR-010` in [DECISIONS.md](../../../DECISIONS.md), [GLOSSARY.md](../../../GLOSSARY.md)

## Global Constraints
- **Zero em-dashes (`\u2014`)** in code comments, docs, OpenAPI summaries, or UI text.
- **No Unrequested Dependencies:** Do not add packages to `go.mod` or `frontend/package.json`.
- **100% API Backward Compatibility (except explicitly retired finpro demo endpoints):** Keep all auth, events, organizer events, orders, webhook, `/pay`, `/health`, `/docs`, and `/openapi.json` contracts identical.
- **Keep migrations `001`..`003` immutable:** Existing embedded SQL files in `migrations/` must not be edited checksum-wise.
- **Verify continuously:** Run targeted `go test -race` after every task, and preserve `.golangci.yml` compliance (`gocyclo <= 15`, `revive`, `intrange`, `nilerr`, `errorlint`).

## Review Focus (High-Risk Seams)
1. **No Import Cycles / Zero Cross-Module Leaks:** `internal/architecture_test.go` must check both production files and `*_test.go` (or external `_test` packages) so no `modules/A` touches `modules/B` or `contracts` pulls in `pgx`/`redis`.
2. **Error Propagation Across Contract Seams:** Moving `ConfirmPayment` / `FailPayment` / `GetEvent` behind `contracts` must preserve exact `*shared.DomainError` HTTP codes (`409 ORDER_EXPIRED`, `400 PAYMENT_AMOUNT_MISMATCH`, `403 FORBIDDEN`, `404`) so `error_mapper` returns identical JSON `APIError` responses.
3. **Cache Invalidation Coverage:** Every event mutation (`events`), order checkout/cancel (`orders`), background expiry sweep (`ExpirySweeper`), and payment settle/fail (`orders` / `payments`) must continue invalidating `EventCatalogCache`.
4. **JWT Auth Without `ALLOW_DEMO_HEADER_AUTH`:** Removing `X-User-ID` / `X-User-Role` header auth must ensure integration tests mint real JWTs (`auth.IssueJWT`) cleanly and Docker/CI env configs have no stale broken assumptions.
5. **Frontend Webhook Lab Survival:** Removing `FlashSaleLabPanel` must NOT break `WebhookSimulatorPanel` (migrated cleanly from `/flash-sale` to `/webhook-lab` with `AppShell.tsx` and `OrderDetailCard.tsx` links updated).

---

## Task 1: Foundation Packages (`internal/shared` & `internal/contracts`) + Architecture Boundary Test

**Files:**
- Create: `internal/shared/actor.go`
- Create: `internal/shared/errors.go`
- Create: `internal/shared/errors_test.go`
- Create: `internal/contracts/events.go`
- Create: `internal/contracts/orders.go`
- Create: `internal/architecture_test.go`

**Interfaces & Contracts to Define:**
- `internal/shared`:
  - `Role` (`RoleOrganizer = "ORGANIZER"`, `RoleBuyer = "BUYER"`), `Actor{ID uuid.UUID, Email string, Role Role}`
  - `ValidateActor(Actor) error`, `ValidateUserRole(Role) error`, `RequireOrganizer(Actor, msg string) error`
  - `DomainError`, `ErrCode*` constants, constructors migrated verbatim from `internal/domain/errors.go`
- `internal/contracts`:
  - `TicketTierSummary`, `EventSummary`, `EventLookupClient` (`GetEvent(ctx context.Context, eventID uuid.UUID) (*EventSummary, error)`), `EventCacheInvalidator` (`InvalidateEvents(ctx context.Context, eventIDs ...uuid.UUID)`)
  - `OrderSummary`, `OrderTicketSummary`, `ConfirmPaymentRequest`, `ConfirmPaymentResponse`, `FailPaymentRequest`, `FailPaymentResponse`, `ExpireDueOrdersRequest`, `ExpireDueOrdersResponse`
  - `OrderPaymentClient` (`GetOrder`, `ConfirmPayment`, `FailPayment`)
  - `OrderExpiryClient` (`ExpireDueOrders`)
- `internal/architecture_test.go`:
  - Walk `internal/` using `go/parser` and assert:
    - `internal/shared` only imports stdlib + `github.com/google/uuid`
    - `internal/contracts` only imports stdlib + `github.com/google/uuid` + `internal/shared`
    - `internal/platform/...` never imports `internal/modules/...`
    - `internal/modules/<M>` never imports `internal/modules/<N>` (`N != M`)

- [x] **Step 1:** Create `internal/shared/actor.go`, `internal/shared/errors.go`, and `internal/shared/errors_test.go` covering `DomainError`, `WithRetryAfter`, and actor/role guards.
- [x] **Step 2:** Create `internal/contracts/events.go` and `internal/contracts/orders.go` with JSON-tagged DTOs and HTTP-extractable client interfaces.
- [x] **Step 3:** Write `internal/architecture_test.go` encoding the exact import rules above (so subsequent tasks cannot violate module boundaries silently).
- [x] **Step 4:** Verify:
  `go test -v -race ./internal/shared/... ./internal/contracts/... ./internal`
  Expected: PASS (`internal/shared` + `TestModuleArchitectureBoundaries`).

---

## Task 2: Consolidate `internal/platform` Infrastructure Layer

Move infrastructure packages cleanly under `internal/platform/` without changing business behavior, and remove demo-only config/auth hooks (`RATE_LIMIT_DEMO_FLASH_SALE_MAX`, `ALLOW_DEMO_HEADER_AUTH`, `DemoLanding`).

**Files:**
- Create: `internal/platform/config/config.go`, `internal/platform/config/config_test.go` (from `internal/config/`, removing `AllowDemoHeaderAuth` and `RateLimitDemoFlashSaleMax`, refactoring `loadRedisAndRateLimitConfig` helper depth if needed to keep `gocyclo <= 15`)
- Create: `internal/platform/postgres/pool.go`, `migrator.go`, `migrator_test.go` (from `internal/repository/{postgres,migrator}.go`)
- Create: `internal/platform/redis/client.go`, `ratelimit.go`, `event_cache.go`, `client_test.go` (from `internal/redisstore/`): make `event_cache.go` cache `[]contracts.EventSummary` / `*contracts.EventSummary` or typed JSON helpers so `modules/events` uses it cleanly without importing `domain`! (Note: caching `[]events.Event` via a generic/JSON serializer in `platform/redis` or implementing `EventCatalogCache` adapter inside `modules/events` keeps `platform` completely decoupled from `modules/events`!)
- Create: `internal/platform/security/pow.go`, `pow_test.go`, `signature.go`, `signature_test.go` (migrate `internal/security/pow*` + `ComputeSHA512Signature` / `VerifySHA512Signature` from `internal/domain/ticket.go`)
- Create: `internal/platform/middleware/{auth,clientip,cors,logging,ratelimit}.go` and tests (from `internal/middleware/`, removing `allowDemoHeaders`, `EnsureDemoUser` from `Authenticator`, and `DemoFlashSaleMax` from `RateLimitPolicy`)
- Create: `internal/platform/server/{error_mapper,error_mapper_test,system,router}.go` (from `internal/handler/{error_mapper,system_handler}.go` + `internal/routes/router.go` shell accepting `[]RouteRegistrar`)

**Important Design Check for `EventCatalogCache`:**
Instead of `platform/redis` importing `events.Event`, expose raw fail-open JSON/byte cache helpers on `platform/redis.Client` (`GetJSON(ctx, key string, dst any) (bool, error)`, `SetJSON(ctx, key string, val any, ttl time.Duration) error`, `DelKeys(ctx, keys ...string)`), OR keep a tiny `EventCache` helper inside `internal/modules/events/cache.go` built on `platform/redis.Client` (also implementing `contracts.EventCacheInvalidator`)! Putting event-specific cache keys/TTL serialization in `modules/events/cache.go` eliminates cross-layer model leakage completely.

- [x] **Step 1:** Implement `internal/platform/config` and tests; verify `go test -race ./internal/platform/config/...`.
- [x] **Step 2:** Implement `internal/platform/security` (`pow.go`, `signature.go` + tests); verify `go test -race ./internal/platform/security/...`.
- [x] **Step 3:** Implement `internal/platform/postgres` and `internal/platform/redis` (with fail-open `GetJSON`/`SetJSON`/`InvalidateEventKeys` primitives); verify `go test -race ./internal/platform/postgres/... ./internal/platform/redis/...`.
- [x] **Step 4:** Implement `internal/platform/middleware` (pure Bearer JWT `Authenticator{ParseJWT(string) (shared.Actor, error)}`, no demo headers) and `internal/platform/server` (`error_mapper.go`, `system.go` with `/health` only, `router.go` accepting `RouteRegistrar` slice); verify `go test -race ./internal/platform/middleware/... ./internal/platform/server/... ./internal`.

---

## Task 3: Extract Vertical Module `internal/modules/auth`

**Files:**
- Create: `internal/modules/auth/model.go` (`User` + `LogValue()` redaction)
- Create: `internal/modules/auth/jwt.go` (`IssueJWT`, `ParseJWT`)
- Create: `internal/modules/auth/repo.go` (`Create`, `FindByEmail`, `FindByID`, no `EnsureDemoUser`)
- Create: `internal/modules/auth/service.go` (`Register`, `Login` with pre-`bcrypt` account guard & `(IP, emailHash)` lockout reset, `GetMe`, `ParseJWT`)
- Create: `internal/modules/auth/handler.go` (Huma request/response DTOs)
- Create: `internal/modules/auth/routes.go` (`register-user`, `login-user`, `get-me`)
- Create: `internal/modules/auth/module.go` (`NewModule(pool *pgxpool.Pool, cfg Config, limiter RateLimiter, logger *slog.Logger) *Module`, exposes `RegisterRoutes(api huma.API)` and `Authenticator()`)
- Create: `internal/modules/auth/auth_test.go` (unit tests + CG-NAT login/register resilience tests migrated from `auth_service` & `resilience_test.go`)

- [x] **Step 1:** Create `model.go`, `jwt.go`, and `repo.go`.
- [x] **Step 2:** Port `service.go` (`Register`, `Login`, `GetMe`, `ParseJWT`) keeping constant-time missing-user `bcrypt` timing parity and pre-`bcrypt` guards intact.
- [x] **Step 3:** Port `handler.go`, `routes.go`, and `module.go` satisfying `platform/middleware.Authenticator` and `platform/server.RouteRegistrar`.
- [x] **Step 4:** Migrate/write `auth_test.go` and run `go test -race ./internal/modules/auth/... ./internal`.

---

## Task 4: Extract Vertical Module `internal/modules/events`

**Files:**
- Create: `internal/modules/events/model.go` (`Event`, `TicketType`, `Validate()`)
- Create: `internal/modules/events/cache.go` (Redis fail-open `EventCache` implementing both local read/write catalog cache & `contracts.EventCacheInvalidator`)
- Create: `internal/modules/events/repo.go` (migrated from `internal/repository/event_repo.go`)
- Create: `internal/modules/events/service.go` (`CreateEvent`, `ListEvents`, `ListOrganizerEvents`, `GetEvent`, `UpdateEvent`, `DeleteEvent`; calls `contracts.OrderExpiryClient.ExpireDueOrders` for lazy checks instead of importing `orders`)
- Create: `internal/modules/events/adapter.go` (implements `contracts.EventLookupClient` returning `*contracts.EventSummary`)
- Create: `internal/modules/events/handler.go`
- Create: `internal/modules/events/routes.go` (`/api/v1/events*`, `/api/v1/organizer/events`)
- Create: `internal/modules/events/module.go` (`NewModule(...)`, `RegisterRoutes(api huma.API)`, `LookupClient()`, `CacheInvalidator()`, note two-step `SetExpiryClient` or wiring order in `cmd/api/main.go` cleanly since `events -> orders` uses `OrderExpiryClient` and `orders -> events` uses `EventLookupClient` + `EventCacheInvalidator`: construct `events.Cache` first, or construct `events.Module` with optional `OrderExpiryClient` wired cleanly via `WithExpiryClient` in `main.go`)
- Create: `internal/modules/events/events_test.go`

- [x] **Step 1:** Create `model.go`, `cache.go`, and `repo.go`.
- [x] **Step 2:** Create `service.go` & `adapter.go` using `contracts.OrderExpiryClient` for lazy expiry coordination.
- [x] **Step 3:** Create `handler.go`, `routes.go`, and `module.go`.
- [x] **Step 4:** Port unit tests to `events_test.go` and run `go test -race ./internal/modules/events/... ./internal`.

---

## Task 5: Extract Vertical Module `internal/modules/orders` & Decompose `order_repo.go`

Break the 1,419-line `internal/repository/order_repo.go` into cohesive single-concern files while preserving every SQL invariant (`ADR-003`, `ADR-004`, `ADR-005`, `ADR-006`, `ADR-007`, `ADR-009`).

**Files:**
- Create: `internal/modules/orders/model.go` (`Order`, `OrderItem`, `OrderLog`, `Ticket`, `OrderStatus`, `CanPay`, `CanCancel`, `CheckoutItemInput`, constants)
- Create: `internal/modules/orders/repo.go` (`OrderRepo` struct, shared `queryRunner`, context/time validation, `lockOrderForUpdate`, `insertOrderLog`, `restockOrderQuota`, `scanOrder`, helpers; keep every function small and `gocyclo <= 15`)
- Create: `internal/modules/orders/repo_checkout.go` (`CreateOrder`, `CreateOrderIdempotent`, `resolveOrderCreateConflict`, `acquireBuyerEventLock`, `checkBuyerAllowance`, `lockTicketTypesForCheckout`, `computeCheckoutTotals`, `decrementTicketQuotas`, `persistCreatedOrder`, `formatInvoiceNumber`)
- Create: `internal/modules/orders/repo_payment.go` (`ConfirmPayment`, `FailPaymentWithEvent`, `replayConfirmedPayment`, `markOrderPaidAndIssueTickets`, `generateTicketCode`)
- Create: `internal/modules/orders/repo_expiry.go` (`CancelOrder`, `ExpireDueOrders`, `ExpireDueOrdersWithEvents`, `hasDueOrders`, `expireDueOrdersInTx`, `expireOrderIDsInTx`, `selectDueOrderIDsForUpdate`)
- Create: `internal/modules/orders/repo_query.go` (`FindByID`, `ListByBuyer`, `loadOrderDetailsInTx`, `loadOrderItemsByOrderIDs`, `loadOrderTicketsByOrderIDs`, `loadOrderLogs`)
- Create: `internal/modules/orders/service.go` (uses `contracts.EventLookupClient` for organizer read authorization and `contracts.EventCacheInvalidator` for cache invalidation)
- Create: `internal/modules/orders/adapter.go` (implements `contracts.OrderPaymentClient` and `contracts.OrderExpiryClient`, translating `orders.Order` -> `contracts.OrderSummary`)
- Create: `internal/modules/orders/worker_expiry.go` (`ExpirySweeper` with immediate startup `RunOnce(ctx)` + ticker)
- Create: `internal/modules/orders/handler.go`, `routes.go`, `module.go`
- Create: `internal/modules/orders/orders_test.go`, `worker_expiry_test.go`

- [x] **Step 1:** Split `model.go` and the five `repo*.go` files cleanly (target <300 lines per file).
- [x] **Step 2:** Create `service.go` and `adapter.go` (verifying `contracts.OrderPaymentClient` preserves `DomainError` codes for `ORDER_EXPIRED`, `PAYMENT_AMOUNT_MISMATCH`, `INVALID_ORDER_STATE`, `ORDER_NOT_FOUND`).
- [x] **Step 3:** Create `worker_expiry.go` preserving `RunOnce(ctx)` immediate startup sweep before the 5s ticker loop.
- [x] **Step 4:** Create `handler.go`, `routes.go`, and `module.go`, then run `go test -race ./internal/modules/orders/... ./internal`.

---

## Task 6: Extract Vertical Module `internal/modules/payments`

**Files:**
- Create: `internal/modules/payments/model.go` (`PaymentWebhook`, `WebhookOutcome`, `Outcome*` constants)
- Create: `internal/modules/payments/repo.go` (`WebhookRepo.LogDelivery` writing outside business tx rollbacks)
- Create: `internal/modules/payments/service.go` (`ProcessWebhook`, `PayOrderDemo`; depends strictly on `WebhookRepo`, `contracts.OrderPaymentClient`, `contracts.EventLookupClient`, `contracts.EventCacheInvalidator`, and `platform/security.VerifySHA512Signature` / `ComputeSHA512Signature`)
- Create: `internal/modules/payments/handler.go` (uses `WebhookInput` & `WebhookResult`)
- Create: `internal/modules/payments/routes.go` (`/api/v1/webhooks/payment`, `/api/v1/orders/{id}/pay`)
- Create: `internal/modules/payments/module.go`
- Create: `internal/modules/payments/payments_test.go`

- [x] **Step 1:** Create `model.go` and `repo.go`.
- [x] **Step 2:** Port `service.go` cleanly so settlement/failure audit outcomes match existing behavior (all 8 `WebhookOutcome` states + `RequiresRefund` + cache invalidation).
- [x] **Step 3:** Port `handler.go`, `routes.go`, `module.go`, and unit tests (`payments_test.go`); run `go test -race ./internal/modules/payments/... ./internal`.

---

## Task 7: Rewire `cmd/api/main.go`, Retire Old Layered Packages & Finpro Demo Scaffolding

**Files:**
- Modify: `cmd/api/main.go`, `cmd/api/main_test.go`
- Delete (legacy horizontal backend packages & finpro demo):
  - `internal/domain/`
  - `internal/handler/`
  - `internal/service/`
  - `internal/repository/`
  - `internal/routes/`
  - `internal/middleware/`
  - `internal/redisstore/`
  - `internal/security/`
  - `internal/config/`
  - `internal/worker/`
  - `web/` (`web/embed.go`, `web/demo.html`)
- Modify config/CI/env files removing `ALLOW_DEMO_HEADER_AUTH` & `RATE_LIMIT_DEMO_FLASH_SALE_MAX`:
  - `.env.example`, `.env` (if tracked/local), `docker-compose.yml`, `.github/workflows/ci.yml`
- Modify integration & platform tests:
  - `tests/integration_test.go` (replace `X-User-ID`/`X-User-Role` demo headers with real JWT tokens issued via `auth` module/login in test helpers; replace `TestIntegration_FlashSale_200ConcurrentBuyers_ZeroOversell` with fast deterministic `TestIntegration_ConcurrentCheckout_ZeroOversell` racing 25 concurrent JWT buyers for 10 tickets)
  - Migrate/keep `internal/platform/postgres/repository_integration_test.go` or test coverage from `internal/repository/*_test.go` so zero repository SQL test coverage is lost!

- [x] **Step 1:** Rewire `cmd/api/main.go` to instantiate `platform/config`, `platform/postgres`, `platform/redis`, `platform/security`, and the four `modules` (`auth`, `events`, `orders`, `payments`), mount routes through `platform/server.NewRouter`, and start `orders.NewExpirySweeper`.
- [x] **Step 2:** Update `cmd/api/main_test.go` (drop `/demo` test, keep `/health`, `/openapi.json`, and module HTTP smoke checks) and migrate DB/order/event SQL tests into their respective module/platform packages before deleting the legacy folders.
- [x] **Step 3:** Update `tests/integration_test.go` to use JWT bearer tokens only and `TestIntegration_ConcurrentCheckout_ZeroOversell` (25 buyers vs 10 quota), removing `TestIntegration_FlashSale_200ConcurrentBuyers_ZeroOversell` and demo flash-sale rate limit cases.
- [x] **Step 4:** Remove legacy horizontal folders & `web/`, remove `ALLOW_DEMO_HEADER_AUTH` & `RATE_LIMIT_DEMO_FLASH_SALE_MAX` from `.env.example` / `docker-compose.yml` / `.github/workflows/ci.yml`.
- [x] **Step 5:** Verify `go build ./...`, `go test -race ./...`, and `-dump-openapi frontend/openapi.json` compile and pass cleanly.

---

## Task 8: Frontend Demo Cleanup (`/flash-sale` -> `/webhook-lab`) & Full Verification

**Files:**
- Delete: `frontend/src/components/lab/FlashSaleLabPanel.tsx`, `frontend/src/hooks/useFlashSaleLab.ts`
- Move/Modify: Rename `frontend/src/routes/flash-sale.tsx` -> `frontend/src/routes/webhook-lab.tsx` rendering `WebhookSimulatorPanel` only
- Modify: `frontend/src/components/layout/AppShell.tsx` (update nav link `/flash-sale` -> `/webhook-lab`, label `"Webhook Lab"`)
- Modify: `frontend/src/components/events/EventCatalogList.tsx` (remove `"Run 200x Flash Sale Test"` link/button)
- Modify: `frontend/src/components/orders/OrderDetailCard.tsx` (update `"Test in Webhook Lab"` link to `/webhook-lab`)
- Regenerate: `frontend/openapi.json`, `frontend/src/lib/api/generated/*`, `frontend/src/routeTree.gen.ts`
- Update docs: `README.md` (reflect modular monolith structure, retired demo endpoint, updated `/webhook-lab` path), `DECISIONS.md` (`ADR-010` marked Accepted).

- [x] **Step 1:** Dump updated OpenAPI schema via `go run ./cmd/api -dump-openapi frontend/openapi.json` (confirm `/api/v1/demo/flash-sale` is gone while all core endpoints remain unchanged).
- [x] **Step 2:** Update frontend components/routes (`webhook-lab.tsx`, `AppShell.tsx`, `EventCatalogList.tsx`, `OrderDetailCard.tsx`), remove `FlashSaleLabPanel` & `useFlashSaleLab`, regenerate API SDK (`npm run gen:api` or `openapi-ts`) and route tree (`vite build`).
- [x] **Step 3:** Run full verification suite:
  - `go test -race ./...`
  - `golangci-lint run` (via CI or matching local `.golangci.yml` checks)
  - `cd frontend && npm run lint && npm test && npm run build`
  - Live PostgreSQL + Redis integration test check (if running locally via `docker compose`).
