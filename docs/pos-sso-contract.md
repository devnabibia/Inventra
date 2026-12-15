# Inventra Point of Sale SSO contract

This document defines the security contract for launching the separate Rust Point of Sale service from Inventra. It is intentionally staged on the `feature/pos-sso-handoff` branch and is not enabled in production.

## Required flow

1. The signed-in Inventra browser requests a POS launch code from Inventra using its existing Inventra bearer session and the selected branch.
2. Inventra validates the active membership and active branch against the authenticated identity's tenant. The branch ID is input, never trusted without this check.
3. Inventra generates at least 256 bits of cryptographically random code material, stores only SHA-256(code), and binds it to user, tenant, branch, the configured POS audience, and a maximum 60-second expiry.
4. The browser navigates to the configured POS origin with the one-time code. Do not include the Inventra bearer token in a URL, browser storage, or postMessage payload.
5. The POS backend exchanges the code with Inventra over HTTPS using server-to-server authentication. Inventra atomically consumes the code only if it is unused, unexpired, audience-matched, and the service authentication is valid.
6. Inventra returns a narrowly scoped POS grant containing the user, tenant, branch, role, and expiry. The POS backend creates its own session bound to those claims.
7. Every catalog, checkout, sales, void, and return operation must use that verified session scope. Inventra remains the source of truth for products, prices, stock, and completed sales.

## Required endpoints

- `POST /api/integrations/pos/handoff` — authenticated Inventra session; accepts a branch selection; issues a one-time code.
- `POST /api/integrations/pos/exchange` — service-authenticated server-to-server exchange; consumes the code atomically.
- `POST /api/auth/pos-session` on the POS service — accepts the handoff code from the launch page, exchanges it server-side, and sets a POS-only session cookie or returns a POS session to same-origin JavaScript.

The exact route names can be aligned during implementation, but the security properties above are mandatory.

## Required protections

- Keep the POS service secret only in server environment variables; never expose it to browser code.
- Store only hashes of handoff codes and consume them with one atomic conditional update.
- Reject expired, replayed, wrong-audience, malformed, or unauthenticated exchanges.
- Use HTTPS and exact configured origins; no wildcard CORS.
- Do not accept tenant, user, role, or branch claims from the POS browser.
- Revalidate that the membership and branch are active when exchanging the code and when performing each Inventra operation.
- Never fall back to a global `INVENTRA_API_TOKEN` or `INVENTRA_BRANCH_ID` for multi-tenant production operations.
- Keep local POS username/password login disabled for Inventra-launched sessions; retain it only as an explicitly separate development fallback until SSO has been tested.

## Rollout

This feature must be tested on staging with two tenants, two branches, a cashier role, replay attempts, expired codes, and cross-tenant branch IDs before enabling it for customers. Do not merge to `master` or deploy automatically as part of this implementation.
