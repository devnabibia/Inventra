# Rust POS rollout inside Inventra

## Current integration stage

The Inventra dashboard's **Rust POS** navigation item embeds the separately hosted Rust POS application at `VITE_POS_APP_URL`. The current default is:

`https://point-of-sale-ji8k.onrender.com`

Set `VITE_POS_APP_URL` in the frontend hosting environment to override this URL.

The embedded application continues to use the Rust POS's own authentication. This is an intentional transitional state: do not remove the old Inventra POS implementation or disable the existing cashier workflow until single sign-on and end-to-end checkout tests have passed.

## Data ownership

- Inventra remains authoritative for tenant membership, branches, catalogue, prices, tax policy, stock, sales, returns and payment records.
- Rust POS is the cashier interface.
- Rust POS server-side integration settings must remain private. Never place `INVENTRA_API_TOKEN` in frontend build variables or browser storage.
- Connected checkout must remain remote-only. If Inventra is unavailable, the Rust POS must not silently record a local-only sale.

## Next required stage: single sign-on

Implement a short-lived, signed launch assertion from Inventra to the Rust POS. The Rust backend must validate the assertion server-side, check issuer/audience/expiry/tenant/branch, and exchange it for a POS session. Do not put a long-lived Inventra bearer token in a query string, iframe URL, or browser-visible configuration. Enforce role and branch permissions, expiry and logout behavior.

## Verification before replacing the legacy POS

1. Confirm the Rust POS loads inside the authenticated Inventra dashboard and in a separate tab.
2. Complete SSO and verify no second login is required.
3. Verify each Inventra user is restricted to their tenant and permitted branch.
4. Verify catalogue, stock, authoritative pricing and tax.
5. Complete a controlled cash sale and confirm one Inventra sale and one stock deduction.
6. Test M-Pesa initiation, payment confirmation and timeout reconciliation.
7. Test voids, partial returns and audit history.
8. Verify logout and expired-session behavior.
9. Only then remove the legacy POS screen and retire its code paths.

## Deployment

Build the Inventra frontend with `VITE_POS_APP_URL` set to the deployed Rust POS URL. Deploy the Rust POS separately. This PR does not change production Render environment variables or trigger a deployment.
