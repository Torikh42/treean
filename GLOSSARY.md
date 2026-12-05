# Treean Domain Glossary

Shared ubiquitous language for the **Treean** event ticketing platform, defining canonical domain concepts and cross-module boundary terms.

## Core Actors & Access

**Access Token**:
A time-limited credential issued to a **User** upon authentication that carries their **Actor** identity, **Role**, and unique token identifier for request authorization.
_Avoid_: Session, cookie, auth key

**Actor**:
An authenticated caller identified by ID, email, and **Role** within a request.
_Avoid_: Session, identity, caller context

**Buyer**:
A **User** holding the buyer **Role** who reserves **Orders** and holds **Tickets**.
_Avoid_: Customer, attendee, client

**Organizer**:
A **User** holding the organizer **Role** who creates, updates, and deletes their own **Events**.
_Avoid_: Merchant, host, promoter

**Role**:
The authorization classification (`BUYER` or `ORGANIZER`) attached to a **User** and **Actor**.
_Avoid_: Permission level, group

**Token Revocation**:
The explicit invalidation of an active **Access Token** upon logout so it cannot authorize subsequent requests before its natural expiration.
_Avoid_: Session destruction, force expire, token wipe

**User**:
A registered **Buyer** or **Organizer** account persisted by the **Auth** module.
_Avoid_: Account, member, profile

## Event & Quota Catalog

**Event**:
A scheduled occasion owned by an **Organizer** containing at least two priced **Ticket Types**.
_Avoid_: Concert, show, listing

**Ticket Type**:
A priced admission tier belonging to an **Event** with a fixed **Total Quota** and live **Remaining Quota**.
_Avoid_: Ticket tier, category, SKU

**Total Quota**:
The maximum admission capacity configured on a **Ticket Type** by its **Organizer**.
_Avoid_: Capacity, stock limit

**Remaining Quota**:
The unreserved admission units currently available for purchase on a **Ticket Type**.
_Avoid_: Available stock, free seats

## Orders & Fulfillment

**Order**:
A single reservation or completed purchase for one to four seats placed by a **Buyer** against one **Event**.
_Avoid_: Booking, transaction, cart, checkout

**Order Item**:
A line inside an **Order** specifying a single **Ticket Type** and requested quantity.
_Avoid_: Cart item, line item

**Hold Window**:
The 15-minute reservation deadline (`WAITING_PAYMENT` period) before an unpaid **Order** expires and restores **Remaining Quota**.
_Avoid_: Lock timer, TTL, timeout

**Invoice Number**:
A unique sequential billing identifier generated for each **Order**.
_Avoid_: Receipt number, reference ID

**Idempotency Key**:
A client-supplied token scoped to a **Buyer** so retried reservation requests return the original **Order** instead of duplicating reservations.
_Avoid_: Request token, dedupe ID

**Ticket**:
An individual admission pass uniquely issued to a paid **Order Item** seat sequence, identified by a **Ticket Code**.
_Avoid_: Pass, voucher, QR entry

**Ticket Code**:
The non-sequential randomized pass code printed on an issued **Ticket**.
_Avoid_: Serial number, barcode ID

**Expiry Sweeper**:
The background and on-read expiration process that transitions overdue unpaid **Orders** to `EXPIRED` and restores **Remaining Quota**.
_Avoid_: Cleanup cron, reaper

## Payments & Audit

**Payment Webhook**:
An inbound signed notification from a payment gateway reporting settlement or failure for an **Order**.
_Avoid_: Callback, IPN, notification hook

**Quota Safety First**:
The invariant rejecting late settlement on an already expired or cancelled **Order** rather than issuing **Tickets** beyond **Total Quota**, flagging the **Payment Webhook** for refund.
_Avoid_: PAID always wins, forced fulfillment

**Webhook Outcome**:
The audit classification recorded for every **Payment Webhook** delivery (`PROCESSED_PAID`, `IGNORED_DUPLICATE`, `REJECTED_LATE_EXPIRED`, `PROCESSED_FAILED`, `AMOUNT_MISMATCH`, `SIGNATURE_INVALID`, `ORDER_NOT_FOUND`, `IGNORED_UNKNOWN_EVENT`).
_Avoid_: Webhook status, callback result

## Modular Architecture Boundaries

**Module**:
A self-contained vertical domain slice (`auth`, `events`, `orders`, `payments`) owning its models, application rules, persistence, and HTTP routes.
_Avoid_: Microservice (while inside the monolith), domain folder, layer

**Contract**:
A transport-neutral interface and JSON-ready payload structure published across **Modules** so an in-process **Adapter** can later be replaced by an HTTP client.
_Avoid_: Shared repo interface, internal API

**Adapter**:
The concrete implementation sitting at a **Contract** seam that translates **Contract** calls either in-process inside the monolith or over HTTP after service extraction.
_Avoid_: Wrapper, proxy, helper

**Shared Kernel**:
The minimal, dependency-light package (`shared`) holding only universal types shared across all **Modules** (**Actor**, **Role**, and domain errors).
_Avoid_: Common utils, base package
