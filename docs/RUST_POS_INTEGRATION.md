# Rust POS integration contract

This document defines the first supported integration boundary between Inventra (Go) and the Rust Point-of-Sale application.

## System ownership

- Inventra is the system of record for businesses, tenant membership, branches, products, prices, stock quantities, sales, payment records, and stock movements.
- The Rust POS is a cashier interface. It must not become an independent stock ledger when connected to Inventra.
- All requests must use HTTPS and a tenant-scoped Inventra bearer session. Never put the bearer token in browser JavaScript, desktop/webview bundles, logs, or source control.

## Read-only setup and catalog sync

Authenticate using the existing `POST /auth/login` flow. Keep the returned bearer token only in the Rust server process or protected deployment secret store.

Use these endpoints:

1. `GET /auth/me` to verify the session and identify the selected tenant.
2. `GET /branches?active_only=true` to select an active selling branch.
3. `GET /integrations/pos/catalog?branch_id={branch_id}&limit=500&offset=0` to load an authenticated, tenant-scoped branch snapshot containing the branch, active products, and branch stock. The response contains `branch`, `products`, and `stock` arrays. Continue pagination until the product catalogue has been fully read.
4. The existing `GET /products` and `GET /stock` endpoints remain available for independent pagination or targeted refreshes.

Join stock to products by `product_id`, not by SKU. SKU and barcode are useful search/display fields but are not guaranteed globally unique. Treat Inventra product and branch IDs as opaque remote identifiers; do not assume they match local Rust database IDs.

A failed or partial refresh must not replace a previously valid local catalog with an empty or incomplete catalog. The POS may cache catalog data for display, but cached stock is informational only and must never authorize an offline sale against Inventra.

## Checkout contract (current API)

Create a sale with `POST /sales` and an `Authorization: Bearer …` header. The body contains:

- `branch_id`: the selected Inventra branch ID.
- `items`: one or more lines with `product_id` and positive `quantity`.
- `payments`: payment lines with method `cash`, `card`, or `mpesa`, amount, and optional reference.
- `shift_id`: optional Inventra cashier shift ID.

Map Rust payment methods as follows: `cash → cash`, `card → card`, and `mobile → mpesa`. Convert integer minor units to decimal currency amounts without floating-point rounding drift.

Send a unique `Idempotency-Key` header for each logical checkout. If a request times out or the connection drops, retry the same checkout with the same key and identical body. Never create a new key merely because the first response was lost. Inventra rejects reuse of a key with a different request body.

Inventra validates active products and branch membership, checks and deducts stock transactionally, records payments, and returns the sale. The POS must wait for a successful Inventra response before marking a remote sale complete or changing its local mirror. If the outcome is unknown, retain the idempotency key and reconcile before retrying with a different key.

## Important current limitation: discounts and tax

The current `POST /sales` implementation calculates the sale total from Inventra's stored product prices. It does not accept a POS-supplied discount or tax breakdown. Payments must add up exactly to that server-calculated total.

Therefore, the Rust POS must not submit checkouts that apply its own discount or tax calculation until Inventra gains a server-side adjustment contract that persists subtotal, discount, tax, and final total and validates the policy. Do not work around this by changing product prices, trusting a client-supplied total, splitting a sale, or silently dropping the adjustment.

Until that contract is implemented and tested, enable catalog/stock sync only and keep remote checkout disabled for baskets whose totals differ from Inventra's current calculation.

## Voids, returns, and stock authority

A void or return must be recorded in Inventra so its stock movements and audit trail remain authoritative. Do not restore Inventra stock directly from the Rust application or use a local-only void to represent a remote cancellation.

## Security and rollout

- Use a dedicated Inventra user with the least privilege supported by the current role model; never use a platform-admin credential for the POS integration.
- Keep tenant and branch selection explicit and verify them before each sync.
- Do not expose bearer tokens or database credentials to the cashier UI.
- Do not log authorization headers, passwords, payment credentials, or full sensitive customer data.
- Start with read-only catalog/stock synchronization. Enable checkout only after adjustment support, idempotency behavior, payment mapping, timeout recovery, and stock rollback have automated integration tests.
- Deployments must be separately approved; opening this PR does not change the running Inventra or POS services.
