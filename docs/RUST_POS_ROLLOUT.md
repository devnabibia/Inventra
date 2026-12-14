# Rust POS rollout inside Inventra

## Intended login model

The Rust POS is embedded in the Inventra dashboard, but **keeps its own login credentials and session**. Users first sign in to Inventra, open the Rust POS module, and then sign in with their Rust POS account. Inventra credentials are not passed to Rust POS, exchanged, or reused. No single sign-on is required or planned for this integration.

## Current integration stage

The Inventra dashboard's **Rust POS** navigation item embeds the separately hosted Rust POS application at `VITE_POS_APP_URL`. The current default is:

`https://point-of-sale-ji8k.onrender.com`

Set `VITE_POS_APP_URL` in the frontend hosting environment to override this URL. The Rust POS login remains visible inside the embedded application. The separate-tab link is available if the browser or hosting policy prevents embedding.

## Data ownership and security

- Inventra remains authoritative for tenant membership, branches, catalogue, prices, tax policy, stock, sales, returns and payment records.
- Rust POS is the cashier interface and authenticates using its own Rust POS user accounts.
- The Rust POS server-side Inventra integration settings must remain private. Never place `INVENTRA_API_TOKEN` in frontend build variables or browser storage.
- Connected checkout must remain remote-only. If Inventra is unavailable, the Rust POS must not silently record a local-only sale.
- The Rust POS account must be provisioned separately and restricted to the correct business and branch configuration.

## Verification before retiring the legacy POS

1. Confirm the Rust POS loads inside the authenticated Inventra dashboard and in a separate tab.
2. Confirm the Rust POS login accepts Rust POS credentials and does not accept Inventra credentials unless separately provisioned.
3. Verify the Rust POS account is connected to the intended Inventra tenant and branch.
4. Verify catalogue, stock, authoritative pricing and tax.
5. Complete a controlled cash sale and confirm one Inventra sale and one stock deduction.
6. Test M-Pesa initiation, payment confirmation and timeout reconciliation.
7. Test voids, partial returns and audit history.
8. Verify Rust POS logout and expired-session behavior.
9. Only then remove the legacy Inventra POS screen and retire its code paths.

## Deployment

Build the Inventra frontend with `VITE_POS_APP_URL` set to the deployed Rust POS URL. Deploy the Rust POS separately. No shared SSO signing secret is needed.
