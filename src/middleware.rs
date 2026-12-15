//! Cross-cutting HTTP concerns. Layer order (outermost first):
//! security headers -> panic recovery -> request log -> CORS -> auth -> audit -> routes.

use crate::auth::{bearer_token, identity_from_headers, platform_admin_allowed, Identity};
use crate::error::{err, ApiError};
use crate::state::AppState;
use axum::extract::{Request, State};
use axum::http::header::{CACHE_CONTROL, ORIGIN};
use axum::http::{HeaderValue, Method, StatusCode};
use axum::middleware::Next;
use axum::response::{IntoResponse, Response};
use std::time::Instant;

pub async fn security_headers(req: Request, next: Next) -> Response {
    let mut resp = next.run(req).await;
    let h = resp.headers_mut();
    h.insert("x-content-type-options", HeaderValue::from_static("nosniff"));
    h.insert("referrer-policy", HeaderValue::from_static("no-referrer"));
    h.insert("x-frame-options", HeaderValue::from_static("DENY"));
    h.entry(CACHE_CONTROL).or_insert(HeaderValue::from_static("no-store"));
    resp
}

pub async fn log_requests(req: Request, next: Next) -> Response {
    let (method, uri, start) = (req.method().clone(), req.uri().to_string(), Instant::now());
    let resp = next.run(req).await;
    tracing::info!("{method} {uri} -> {} ({:?})", resp.status().as_u16(), start.elapsed());
    resp
}

/// Origins that are always allowed: Capacitor's Android WebView and Tauri 2 desktop
/// WebViews. CORS only satisfies the browser; bearer auth and tenant checks still apply.
const BUILTIN_ORIGINS: [&str; 3] = ["https://localhost", "http://tauri.localhost", "tauri://localhost"];

pub async fn cors(State(st): State<AppState>, req: Request, next: Next) -> Response {
    let origin = req
        .headers()
        .get(ORIGIN)
        .and_then(|v| v.to_str().ok())
        .map(|s| s.trim().to_string())
        .unwrap_or_default();
    if origin.is_empty() {
        return next.run(req).await;
    }
    if !BUILTIN_ORIGINS.contains(&origin.as_str()) && !st.cfg.cors_origins.contains(&origin) {
        return err(403, "origin is not allowed").into_response();
    }
    let preflight = req.method() == Method::OPTIONS;
    let mut resp = if preflight {
        StatusCode::NO_CONTENT.into_response()
    } else {
        next.run(req).await
    };
    let h = resp.headers_mut();
    if let Ok(v) = HeaderValue::from_str(&origin) {
        h.insert("access-control-allow-origin", v);
    }
    h.append("vary", HeaderValue::from_static("Origin"));
    h.insert(
        "access-control-allow-methods",
        HeaderValue::from_static("GET, POST, PATCH, DELETE, OPTIONS"),
    );
    h.insert(
        "access-control-allow-headers",
        HeaderValue::from_static("Authorization, Content-Type, Idempotency-Key"),
    );
    h.insert("access-control-max-age", HeaderValue::from_static("600"));
    resp
}

fn is_public_path(path: &str) -> bool {
    path == "/health"
        || path == "/integrations/pos/exchange"
        || path.starts_with("/auth/")
        || path.starts_with("/payments/mpesa/callback/")
        || path == "/payments/stripe/webhook"
}

/// Resolves the bearer session into an `Identity` request extension.
pub async fn authenticate(State(st): State<AppState>, mut req: Request, next: Next) -> Response {
    let path = req.uri().path();
    if is_public_path(path) {
        return next.run(req).await;
    }
    // POS-scoped credentials are accepted only inside the POS integration
    // namespace. Handoff issuance still requires the user's normal Inventra
    // session, and the exchange endpoint remains protected by its service secret.
    if path.starts_with("/integrations/pos/")
        && path != "/integrations/pos/handoff"
        && path != "/integrations/pos/exchange"
    {
        return match crate::pos_sso::identity_from_pos_headers(&st, req.headers()).await {
            Ok((identity, branch)) => {
                req.extensions_mut().insert(identity);
                req.extensions_mut().insert(branch);
                next.run(req).await
            }
            Err(ApiError::Status(..)) => err(401, "invalid or expired POS session").into_response(),
            Err(other) => other.into_response(),
        };
    }
    if bearer_token(req.headers()).is_none() {
        return err(401, "a valid bearer session is required").into_response();
    }
    match identity_from_headers(&st, req.headers()).await {
        Ok(identity) => {
            req.extensions_mut().insert(identity);
            next.run(req).await
        }
        Err(ApiError::Status(..)) => err(401, "invalid or expired session").into_response(),
        Err(other) => other.into_response(),
    }
}

/// Records successful state-changing requests. Only the route path and outcome are
/// stored: bodies may contain credentials or customer data.
pub async fn audit(State(st): State<AppState>, req: Request, next: Next) -> Response {
    let method = req.method().clone();
    let path = req.uri().path().to_string();
    if matches!(method, Method::GET | Method::HEAD | Method::OPTIONS) || path.starts_with("/auth/") {
        return next.run(req).await;
    }
    let identity = req.extensions().get::<Identity>().cloned();
    let resp = next.run(req).await;
    if let Some(id) = identity.filter(|i| i.tenant_id >= 1) {
        let status = resp.status().as_u16() as i32;
        let res = sqlx::query(
            "INSERT INTO audit_events(tenant_id, actor_user_id, action, method, path, status, created_at)
             VALUES ($1, $2, $3, $4, $5, $6, $7)",
        )
        .bind(id.tenant_id)
        .bind((id.user_id > 0).then_some(id.user_id))
        .bind(format!("{} {}", method.as_str().to_lowercase(), path))
        .bind(method.as_str())
        .bind(&path)
        .bind(status)
        .bind(crate::util::now_ts())
        .execute(&st.db)
        .await;
        if let Err(e) = res {
            tracing::error!("AUDIT write failed for tenant {}: {e}", id.tenant_id);
        }
    }
    resp
}

async fn guard(req: Request, next: Next, allowed: &[&str]) -> Response {
    let permitted = req
        .extensions()
        .get::<Identity>()
        .map(|i| allowed.contains(&i.role.as_str()))
        .unwrap_or(false);
    if permitted {
        next.run(req).await
    } else {
        err(403, "your business role cannot perform this action").into_response()
    }
}

/// Route guard for owner/manager-only actions.
pub async fn owner_manager(req: Request, next: Next) -> Response {
    guard(req, next, &["owner", "manager"]).await
}

/// Route guard for owner-only actions.
pub async fn owner_only(req: Request, next: Next) -> Response {
    guard(req, next, &["owner"]).await
}

/// Platform access requires a bearer session and a server-side email allowlist;
/// business roles never grant it.
pub async fn platform_admin(State(st): State<AppState>, req: Request, next: Next) -> Response {
    let Some(identity) = req.extensions().get::<Identity>() else {
        return err(401, "a valid bearer session is required").into_response();
    };
    if !platform_admin_allowed(&st, &identity.email) {
        return err(403, "platform administrator access is required").into_response();
    }
    next.run(req).await
}
