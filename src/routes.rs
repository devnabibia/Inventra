//! Route table. Role-restricted routes carry a route-level guard so a forbidden
//! caller is rejected before the request body is parsed.

use crate::state::AppState;
use crate::util::reply;
use crate::{auth, catalog, customers, finance, middleware as mw, payments, purchasing, sales, stock, pos_sso};
use axum::extract::{DefaultBodyLimit, State};
use axum::http::StatusCode;
use axum::middleware::{from_fn, from_fn_with_state};
use axum::response::{IntoResponse, Response};
use axum::routing::{delete, get, patch, post};
use axum::Router;
use serde_json::json;
use std::time::Duration;
use tower_http::catch_panic::CatchPanicLayer;
use tower_http::timeout::TimeoutLayer;

async fn health(State(st): State<AppState>) -> Response {
    let started = std::time::Instant::now();
    let checked_at = chrono::Utc::now().to_rfc3339_opts(chrono::SecondsFormat::Secs, true);
    let ping = tokio::time::timeout(Duration::from_secs(2), sqlx::query("SELECT 1").execute(&st.db)).await;
    if !matches!(ping, Ok(Ok(_))) {
        return reply(
            503,
            json!({ "status": "unhealthy", "database": "unavailable", "checked_at": checked_at }),
        );
    }
    let open = st.db.size();
    let idle = st.db.num_idle() as u32;
    reply(
        200,
        json!({
            "status": "ok", "database": "ok",
            "database_latency_ms": started.elapsed().as_millis() as u64,
            "database_pool": {
                "open": open, "in_use": open.saturating_sub(idle), "idle": idle,
                "max_open": st.db.options().get_max_connections(),
            },
            "uptime_seconds": st.started.elapsed().as_secs(),
            "checked_at": checked_at,
        }),
    )
}

fn panic_response(_: Box<dyn std::any::Any + Send + 'static>) -> Response {
    tracing::error!("handler panicked");
    (
        StatusCode::INTERNAL_SERVER_ERROR,
        axum::Json(json!({ "error": "internal server error" })),
    )
        .into_response()
}

pub fn router(st: AppState) -> Router {
    let om = || from_fn(mw::owner_manager);
    let owner = || from_fn(mw::owner_only);

    let api = Router::new()
        // ---- auth
        .route("/auth/register", post(auth::register))
        .route("/auth/login", post(auth::login))
        .route("/auth/password-reset/request", post(auth::request_password_reset))
        .route("/auth/password-reset/confirm", post(auth::reset_password))
        .route("/auth/me", get(auth::me))
        .route("/announcements", get(auth::list_announcements))
        .route("/auth/logout", post(auth::logout))
        .route("/auth/sessions", get(auth::list_sessions))
        .route("/auth/sessions/{sessionID}", delete(auth::revoke_session))
        .route("/auth/memberships", get(auth::list_memberships))
        .route("/auth/switch", post(auth::switch_membership))
        .route("/integrations/pos/handoff", post(pos_sso::issue_handoff))
        .route("/integrations/pos/exchange", post(pos_sso::exchange_handoff))
        .route("/integrations/pos/me", get(pos_sso::pos_me))
        .route("/integrations/pos/payments/config", get(payments::payment_configuration))
        .route("/integrations/pos/payments/mpesa", post(payments::start_mpesa_stk))
        .route("/integrations/pos/payments/card", post(payments::start_card_checkout))
        .route("/integrations/pos/payments/{id}", get(payments::get_payment_intent))
        // ---- platform administration
        .route(
            "/platform/me",
            get(auth::platform_admin_me).route_layer(from_fn_with_state(st.clone(), mw::platform_admin)),
        )
        .route(
            "/platform/overview",
            get(auth::platform_admin_overview).route_layer(from_fn_with_state(st.clone(), mw::platform_admin)),
        )
        .route(
            "/platform/businesses",
            get(auth::platform_admin_businesses).route_layer(from_fn_with_state(st.clone(), mw::platform_admin)),
        )
        .route(
            "/platform/users",
            get(auth::platform_admin_users).route_layer(from_fn_with_state(st.clone(), mw::platform_admin)),
        )
        .route(
            "/platform/users/{userID}/status",
            patch(auth::platform_admin_set_user_status).route_layer(from_fn_with_state(st.clone(), mw::platform_admin)),
        )
        .route(
            "/platform/subscriptions",
            get(auth::platform_admin_subscriptions).route_layer(from_fn_with_state(st.clone(), mw::platform_admin)),
        )
        .route(
            "/platform/support-tickets",
            get(auth::platform_admin_support_tickets).route_layer(from_fn_with_state(st.clone(), mw::platform_admin)),
        )
        .route(
            "/platform/support-tickets/{id}",
            patch(auth::platform_admin_set_support_ticket_status).route_layer(from_fn_with_state(st.clone(), mw::platform_admin)),
        )
        .route(
            "/platform/security-events",
            get(auth::platform_admin_security_events).route_layer(from_fn_with_state(st.clone(), mw::platform_admin)),
        )
        .route(
            "/platform/announcements",
            get(auth::platform_admin_announcements)
                .post(auth::platform_admin_create_announcement)
                .route_layer(from_fn_with_state(st.clone(), mw::platform_admin)),
        )
        .route(
            "/platform/announcements/{id}",
            patch(auth::platform_admin_set_announcement_status).route_layer(from_fn_with_state(st.clone(), mw::platform_admin)),
        )
        // ---- audit and team
        .route("/audit", get(auth::list_audit_events).route_layer(om()))
        .route(
            "/team/members",
            get(auth::list_team_members)
                .post(auth::add_team_member)
                .route_layer(owner()),
        )
        .route(
            "/team/members/{userID}",
            patch(auth::update_team_member_role)
                .delete(auth::remove_team_member)
                .route_layer(owner()),
        )
        .route("/health", get(health))
        // ---- catalog
        .route(
            "/branches",
            post(catalog::create_branch)
                .route_layer(om())
                .get(catalog::list_branches),
        )
        .route(
            "/branches/{id}",
            patch(catalog::update_branch)
                .route_layer(om())
                .get(catalog::get_branch_h),
        )
        .route(
            "/products",
            post(catalog::create_product)
                .route_layer(om())
                .get(catalog::list_products),
        )
        .route(
            "/products/{id}",
            patch(catalog::update_product)
                .delete(catalog::deactivate_product)
                .route_layer(om())
                .get(catalog::get_product_h),
        )
        // ---- customers
        .route(
            "/customers",
            post(customers::create_customer)
                .route_layer(om())
                .get(customers::list_customers),
        )
        .route("/customers/{id}", patch(customers::update_customer).route_layer(om()))
        .route("/customers/{id}/sales", get(customers::customer_sales))
        // ---- suppliers & purchasing
        .route(
            "/suppliers",
            post(purchasing::create_supplier)
                .route_layer(om())
                .get(purchasing::list_suppliers),
        )
        .route("/suppliers/{id}", patch(purchasing::update_supplier).route_layer(om()))
        .route(
            "/purchase-orders",
            post(purchasing::create_purchase_order)
                .route_layer(om())
                .get(purchasing::list_purchase_orders),
        )
        .route(
            "/purchase-orders/{id}",
            patch(purchasing::update_purchase_order)
                .route_layer(om())
                .get(purchasing::get_purchase_order),
        )
        .route(
            "/purchase-orders/{id}/submit",
            post(purchasing::submit_purchase_order).route_layer(om()),
        )
        .route(
            "/purchase-orders/{id}/receive",
            post(purchasing::receive_purchase_order).route_layer(om()),
        )
        .route(
            "/purchase-orders/{id}/cancel",
            post(purchasing::cancel_purchase_order).route_layer(om()),
        )
        // ---- POS integration & settings
        .route("/integrations/pos/catalog", get(sales::pos_catalog_snapshot))
        .route("/integrations/pos/sales", get(sales::pos_list_sales).post(sales::pos_create_sale))
        .route("/integrations/pos/sales/{id}/void", post(sales::pos_void_sale))
        .route("/integrations/pos/sales/{id}/returns", post(sales::pos_create_sale_return))
        .route(
            "/settings/tax",
            patch(sales::update_tax_settings)
                .route_layer(om())
                .get(sales::get_tax_settings),
        )
        // ---- stock
        .route("/stock", get(stock::list_stock))
        .route("/stock/receive", post(stock::receive_stock))
        .route("/stock/adjust", post(stock::adjust_stock).route_layer(om()))
        .route("/stock/transfer", post(stock::transfer_stock).route_layer(om()))
        .route("/stock/movements", get(stock::list_movements))
        .route(
            "/stock/transfers",
            get(stock::list_stock_transfers).post(stock::create_stock_transfer),
        )
        .route("/stock/transfers/{id}", get(stock::get_stock_transfer))
        .route(
            "/stock/transfers/{id}/approve",
            post(stock::approve_transfer).route_layer(om()),
        )
        .route(
            "/stock/transfers/{id}/reject",
            post(stock::reject_transfer).route_layer(om()),
        )
        .route(
            "/stock/transfers/{id}/cancel",
            post(stock::cancel_transfer).route_layer(om()),
        )
        .route(
            "/stock/transfers/{id}/dispatch",
            post(stock::dispatch_transfer).route_layer(om()),
        )
        .route(
            "/stock/transfers/{id}/receive",
            post(stock::receive_stock_transfer).route_layer(om()),
        )
        .route(
            "/stocktakes",
            post(stock::create_stocktake)
                .route_layer(om())
                .get(stock::list_stocktakes),
        )
        .route("/stocktakes/{id}", get(stock::get_stocktake))
        .route("/stocktakes/{id}/apply", post(stock::apply_stocktake).route_layer(om()))
        .route(
            "/stocktakes/{id}/cancel",
            post(stock::cancel_stocktake).route_layer(om()),
        )
        // ---- POS shifts & payments
        .route("/pos/shifts/current", get(sales::current_cashier_shift))
        .route("/pos/shifts", post(sales::open_cashier_shift))
        .route("/pos/shifts/{id}/close", post(sales::close_cashier_shift))
        .route("/pos/shifts/{id}/report", get(sales::cashier_shift_report))
        .route("/payments/config", get(payments::payment_configuration))
        .route("/payments/mpesa/stkpush", post(payments::start_mpesa_stk))
        .route("/payments/mpesa/callback/{token}", post(payments::mpesa_callback))
        .route("/payments/card/checkout", post(payments::start_card_checkout))
        .route("/payments/stripe/webhook", post(payments::stripe_webhook))
        .route("/payments/{id}", get(payments::get_payment_intent))
        // ---- sales
        .route("/pos/idempotency/{key}", get(sales::sale_by_idempotency_key))
        .route("/sales", get(sales::list_sales).post(sales::create_sale))
        .route("/sales/{id}", get(sales::get_sale_h))
        .route(
            "/sales/{id}/returns",
            post(sales::create_sale_return)
                .route_layer(om())
                .get(sales::get_sale_returns),
        )
        .route("/sales/{id}/void", post(sales::void_sale).route_layer(om()))
        // ---- finance, reports, exports
        .route(
            "/expenses",
            post(finance::create_expense)
                .route_layer(om())
                .get(finance::list_expenses),
        )
        .route("/expenses/{id}/void", post(finance::void_expense).route_layer(om()))
        .route("/reports/financial-summary", get(finance::financial_summary))
        .route("/exports/sales.csv", get(finance::export_sales_csv))
        .route("/exports/stock.csv", get(finance::export_stock_csv))
        .route("/exports/expenses.csv", get(finance::export_expenses_csv))
        .route("/reports/sales-summary", get(finance::sales_summary))
        .route("/reports/top-products", get(finance::top_products))
        .route("/reports/branch-performance", get(finance::branch_performance))
        .route("/reports/low-stock", get(finance::low_stock))
        .route("/reports/inventory-valuation", get(finance::inventory_valuation));

    api.layer(from_fn_with_state(st.clone(), mw::audit))
        .layer(from_fn_with_state(st.clone(), mw::authenticate))
        .layer(from_fn_with_state(st.clone(), mw::cors))
        .layer(from_fn(mw::log_requests))
        .layer(DefaultBodyLimit::max(1 << 20))
        .layer(TimeoutLayer::with_status_code(
            StatusCode::REQUEST_TIMEOUT,
            Duration::from_secs(30),
        ))
        .layer(CatchPanicLayer::custom(panic_response))
        .layer(from_fn(mw::security_headers))
        .with_state(st)
}
