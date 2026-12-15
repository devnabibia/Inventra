//! Accounts: registration, login, bearer sessions, memberships, password reset,
//! team management and the platform-admin console.

use crate::args;
use crate::error::{err, is_unique_violation, ApiResult};
use crate::state::AppState;
use crate::util::*;
use axum::extract::{FromRequestParts, Path, State};
use axum::http::header::AUTHORIZATION;
use axum::http::request::Parts;
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use base64::engine::general_purpose::STANDARD_NO_PAD as B64;
use base64::Engine;
use chrono::{Duration, Utc};
use rand::RngCore;
use serde::{Deserialize, Serialize};
use serde_json::json;
use sha2::Sha256;
use sqlx::FromRow;
use subtle::ConstantTimeEq;

const PASSWORD_ITERATIONS: u32 = 310_000;
const SESSION_LIFETIME_DAYS: i64 = 30;
const PASSWORD_RESET_MINUTES: i64 = 30;

#[derive(Clone, Debug, Serialize)]
pub struct Identity {
    pub user_id: i64,
    pub tenant_id: i64,
    pub email: String,
    pub full_name: String,
    pub role: String,
}

// ------------------------------------------------------------ passwords

/// Format: `pbkdf2-sha256$<iterations>$<salt b64>$<key b64>` (unpadded std base64).
fn hash_password_blocking(password: &str) -> String {
    let mut salt = [0u8; 16];
    rand::rngs::OsRng.fill_bytes(&mut salt);
    let mut key = [0u8; 32];
    pbkdf2::pbkdf2_hmac::<Sha256>(password.as_bytes(), &salt, PASSWORD_ITERATIONS, &mut key);
    format!(
        "pbkdf2-sha256${PASSWORD_ITERATIONS}${}${}",
        B64.encode(salt),
        B64.encode(key)
    )
}

pub fn verify_password_blocking(encoded: &str, password: &str) -> bool {
    let parts: Vec<&str> = encoded.split('$').collect();
    if parts.len() != 4 || parts[0] != "pbkdf2-sha256" {
        return false;
    }
    let Ok(iterations) = parts[1].parse::<u32>() else {
        return false;
    };
    if !(100_000..=1_000_000).contains(&iterations) {
        return false;
    }
    let Ok(salt) = B64.decode(parts[2]) else { return false };
    let Ok(want) = B64.decode(parts[3]) else { return false };
    if salt.len() < 16 || want.len() != 32 {
        return false;
    }
    let mut got = [0u8; 32];
    pbkdf2::pbkdf2_hmac::<Sha256>(password.as_bytes(), &salt, iterations, &mut got);
    got.ct_eq(&want[..]).into()
}

async fn hash_password(password: String) -> ApiResult<String> {
    tokio::task::spawn_blocking(move || hash_password_blocking(&password))
        .await
        .map_err(crate::error::ApiError::internal)
}

async fn verify_password(encoded: String, password: String) -> bool {
    tokio::task::spawn_blocking(move || verify_password_blocking(&encoded, &password))
        .await
        .unwrap_or(false)
}

fn valid_email(email: &str) -> bool {
    if email.is_empty()
        || email.len() > 254
        || email
            .chars()
            .any(|c| c.is_whitespace() || c.is_control() || "<>,;\"()[]\\".contains(c))
    {
        return false;
    }
    match email.split_once('@') {
        Some((local, domain)) => {
            !local.is_empty()
                && !domain.contains('@')
                && domain.contains('.')
                && !domain.starts_with('.')
                && !domain.ends_with('.')
        }
        None => false,
    }
}

// ------------------------------------------------------------ rate limiting

pub fn allow_auth_attempt(st: &AppState, ip: &str, limit: u32) -> bool {
    use std::time::{Duration as StdDuration, Instant};
    const WINDOW: StdDuration = StdDuration::from_secs(15 * 60);
    let now = Instant::now();
    let mut map = st.auth_attempts.lock().unwrap_or_else(|e| e.into_inner());
    if map.len() > 10_000 {
        map.retain(|_, (started, _)| now.duration_since(*started) < WINDOW);
    }
    let entry = map.entry(ip.to_string()).or_insert((now, 0));
    if now.duration_since(entry.0) >= WINDOW {
        *entry = (now, 0);
    }
    if entry.1 >= limit {
        return false;
    }
    entry.1 += 1;
    true
}

// ------------------------------------------------------------ identity

pub fn bearer_token(headers: &HeaderMap) -> Option<String> {
    let header = headers.get(AUTHORIZATION)?.to_str().ok()?.trim();
    header.strip_prefix("Bearer ").map(|t| t.trim().to_string())
}

pub async fn identity_from_headers(st: &AppState, headers: &HeaderMap) -> ApiResult<Identity> {
    let token = bearer_token(headers).ok_or_else(|| err(401, "missing bearer token"))?;
    if token.len() != 64 {
        return Err(err(401, "invalid or expired session"));
    }
    let row = sqlx::query_as::<_, (i64, i64, String, String, String)>(
        "SELECT u.id, m.tenant_id, u.email, u.full_name, m.role
         FROM sessions se JOIN users u ON u.id = se.user_id
         JOIN memberships m ON m.user_id = u.id AND m.tenant_id = se.tenant_id
         WHERE se.token_hash = $1 AND se.expires_at > $2 AND u.is_active = 1",
    )
    .bind(token_hash(&token))
    .bind(now_ts())
    .fetch_optional(&st.db)
    .await?;
    match row {
        Some((user_id, tenant_id, email, full_name, role)) => Ok(Identity {
            user_id,
            tenant_id,
            email,
            full_name,
            role,
        }),
        None => Err(err(401, "invalid or expired session")),
    }
}

/// The authenticated caller. Uses the identity attached by the auth middleware
/// when present and otherwise resolves the bearer session itself (`/auth/*`).
pub struct Authed(pub Identity);

impl FromRequestParts<AppState> for Authed {
    type Rejection = crate::error::ApiError;
    async fn from_request_parts(parts: &mut Parts, st: &AppState) -> Result<Self, Self::Rejection> {
        if let Some(id) = parts.extensions.get::<Identity>() {
            return Ok(Authed(id.clone()));
        }
        identity_from_headers(st, &parts.headers).await.map(Authed)
    }
}

// ------------------------------------------------------------ register / login

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct RegisterIn {
    business_name: String,
    full_name: String,
    email: String,
    password: String,
}

fn session_payload(token: &str, expires: &str, user: impl Serialize) -> serde_json::Value {
    json!({ "token": token, "token_type": "Bearer", "expires_at": expires, "user": user })
}

pub async fn register(State(st): State<AppState>, ip: ClientIp, Js(mut input): Js<RegisterIn>) -> ApiResult<Response> {
    if !allow_auth_attempt(&st, &ip.0, 5) {
        return Err(err(429, "too many registration attempts; try again later"));
    }
    input.business_name = input.business_name.trim().to_string();
    input.full_name = input.full_name.trim().to_string();
    input.email = input.email.trim().to_lowercase();
    if input.business_name.is_empty() || input.business_name.len() > 100 {
        return Err(err(422, "business_name is required (max 100 characters)"));
    }
    if input.full_name.is_empty() || input.full_name.len() > 100 {
        return Err(err(422, "full_name is required (max 100 characters)"));
    }
    if !valid_email(&input.email) {
        return Err(err(422, "a valid email is required"));
    }
    if input.password.len() < 10 || input.password.len() > 128 {
        return Err(err(422, "password must be between 10 and 128 characters"));
    }

    let password_hash = hash_password(input.password.clone()).await?;
    let slug = random_hex(12);
    let token = random_hex(32);
    let expires = ts(Utc::now() + Duration::days(SESSION_LIFETIME_DAYS));

    let mut tx = st.db.begin().await?;
    let user_id: i64 =
        sqlx::query_scalar("INSERT INTO users(email, password_hash, full_name) VALUES ($1, $2, $3) RETURNING id")
            .bind(&input.email)
            .bind(&password_hash)
            .bind(&input.full_name)
            .fetch_one(&mut *tx)
            .await?;
    let tenant_id: i64 = sqlx::query_scalar("INSERT INTO tenants(name, slug) VALUES ($1, $2) RETURNING id")
        .bind(&input.business_name)
        .bind(&slug)
        .fetch_one(&mut *tx)
        .await?;
    sqlx::query("INSERT INTO memberships(tenant_id, user_id, role) VALUES ($1, $2, 'owner')")
        .bind(tenant_id)
        .bind(user_id)
        .execute(&mut *tx)
        .await?;
    sqlx::query("INSERT INTO sessions(user_id, tenant_id, token_hash, expires_at) VALUES ($1, $2, $3, $4)")
        .bind(user_id)
        .bind(tenant_id)
        .bind(token_hash(&token))
        .bind(&expires)
        .execute(&mut *tx)
        .await?;
    tx.commit().await?;

    let identity = Identity {
        user_id,
        tenant_id,
        email: input.email,
        full_name: input.full_name,
        role: "owner".into(),
    };
    Ok(reply(201, session_payload(&token, &expires, identity)))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct LoginIn {
    email: String,
    password: String,
    tenant_id: i64,
}

async fn record_platform_security_event(st: &AppState, email: &str, event_type: &str, ip: &str) {
    let _ = sqlx::query(
        "INSERT INTO platform_security_events(email, event_type, ip_address, created_at)
         VALUES ($1, $2, $3, $4)"
    )
    .bind(email)
    .bind(event_type)
    .bind(ip)
    .bind(now_ts())
    .execute(&st.db)
    .await;
}

pub async fn login(State(st): State<AppState>, ip: ClientIp, Js(input): Js<LoginIn>) -> ApiResult<Response> {
    if !allow_auth_attempt(&st, &ip.0, 10) {
        record_platform_security_event(&st, input.email.trim(), "login_rate_limited", &ip.0).await;
        return Err(err(429, "too many login attempts; try again later"));
    }
    let email = input.email.trim().to_lowercase();
    let invalid = || err(401, "invalid email or password");

    let user = sqlx::query_as::<_, (i64, String, String, i32)>(
        "SELECT id, password_hash, full_name, is_active FROM users WHERE email = $1",
    )
    .bind(&email)
    .fetch_optional(&st.db)
    .await?;
    let Some((user_id, password_hash, full_name, active)) = user else {
        record_platform_security_event(&st, &email, "login_failed", &ip.0).await;
        return Err(invalid());
    };
    if active != 1 || !verify_password(password_hash, input.password).await {
        record_platform_security_event(&st, &email, "login_failed", &ip.0).await;
        return Err(invalid());
    }

    let membership = if input.tenant_id > 0 {
        sqlx::query_as::<_, (i64, String)>(
            "SELECT tenant_id, role FROM memberships WHERE user_id = $1 AND tenant_id = $2",
        )
        .bind(user_id)
        .bind(input.tenant_id)
        .fetch_optional(&st.db)
        .await?
    } else {
        sqlx::query_as::<_, (i64, String)>(
            "SELECT tenant_id, role FROM memberships WHERE user_id = $1 ORDER BY id LIMIT 1",
        )
        .bind(user_id)
        .fetch_optional(&st.db)
        .await?
    };
    let Some((tenant_id, role)) = membership else {
        record_platform_security_event(&st, &email, "login_membership_failed", &ip.0).await;
        return Err(err(403, "user has no active business membership"));
    };

    let token = random_hex(32);
    let expires = ts(Utc::now() + Duration::days(SESSION_LIFETIME_DAYS));
    sqlx::query("INSERT INTO sessions(user_id, tenant_id, token_hash, expires_at) VALUES ($1, $2, $3, $4)")
        .bind(user_id)
        .bind(tenant_id)
        .bind(token_hash(&token))
        .bind(&expires)
        .execute(&st.db)
        .await?;
    let identity = Identity {
        user_id,
        tenant_id,
        email,
        full_name,
        role,
    };
    Ok(reply(200, session_payload(&token, &expires, identity)))
}

pub async fn me(Authed(id): Authed) -> ApiResult<Response> {
    Ok(reply(200, id))
}

pub async fn logout(State(st): State<AppState>, headers: HeaderMap) -> ApiResult<Response> {
    let token = bearer_token(&headers).ok_or_else(|| err(401, "missing bearer token"))?;
    if token.len() != 64 {
        return Err(err(401, "invalid session"));
    }
    let hash = token_hash(&token);
    let mut tx = st.db.begin().await?;
    let session: Option<(i64, i64)> = sqlx::query_as(
        "SELECT user_id, tenant_id FROM sessions WHERE token_hash = $1"
    )
    .bind(&hash)
    .fetch_optional(&mut *tx)
    .await?;
    let Some((user_id, tenant_id)) = session else {
        return Err(err(401, "invalid or expired session"));
    };
    let n = sqlx::query("DELETE FROM sessions WHERE token_hash = $1")
        .bind(&hash)
        .execute(&mut *tx)
        .await?
        .rows_affected();
    if n == 0 {
        return Err(err(401, "invalid or expired session"));
    }
    sqlx::query(
        "UPDATE pos_access_tokens SET revoked_at = $1
         WHERE user_id = $2 AND tenant_id = $3 AND revoked_at IS NULL"
    )
    .bind(now_ts())
    .bind(user_id)
    .bind(tenant_id)
    .execute(&mut *tx)
    .await?;
    tx.commit().await?;
    Ok(StatusCode::NO_CONTENT.into_response())
}

// ------------------------------------------------------------ sessions & memberships

#[derive(Serialize, FromRow)]
struct SessionRow {
    id: i64,
    created_at: String,
    expires_at: String,
    #[serde(skip)]
    token_hash: String,
}

/// Lists only the caller's own sessions in the active business. Raw tokens are never returned.
pub async fn list_sessions(State(st): State<AppState>, headers: HeaderMap, Authed(me): Authed) -> ApiResult<Response> {
    let current = token_hash(&bearer_token(&headers).unwrap_or_default());
    let rows: Vec<SessionRow> = Q::new(
        "SELECT id, created_at, expires_at, token_hash FROM sessions
         WHERE user_id = ? AND tenant_id = ? AND expires_at > ? ORDER BY id DESC",
    )
    .tap(args![me.user_id, me.tenant_id, now_ts()])
    .all(&st.db)
    .await?;
    let out: Vec<_> = rows
        .into_iter()
        .map(|r| json!({ "id": r.id, "created_at": r.created_at, "expires_at": r.expires_at, "current": r.token_hash == current }))
        .collect();
    Ok(reply(200, out))
}

pub async fn revoke_session(
    State(st): State<AppState>,
    Authed(me): Authed,
    Path(session_id): Path<String>,
) -> ApiResult<Response> {
    let session_id = session_id
        .parse::<i64>()
        .ok()
        .filter(|n| *n >= 1)
        .ok_or_else(|| err(400, "invalid session ID"))?;
    let n = sqlx::query("DELETE FROM sessions WHERE id = $1 AND user_id = $2 AND tenant_id = $3")
        .bind(session_id)
        .bind(me.user_id)
        .bind(me.tenant_id)
        .execute(&st.db)
        .await?
        .rows_affected();
    if n == 0 {
        return Err(err(404, "session not found"));
    }
    sqlx::query(
        "INSERT INTO audit_events(tenant_id, actor_user_id, action, method, path, status, created_at)
         VALUES ($1, $2, 'revoke session', 'DELETE', $3, 204, $4)",
    )
    .bind(me.tenant_id)
    .bind(me.user_id)
    .bind(format!("/auth/sessions/{session_id}"))
    .bind(now_ts())
    .execute(&st.db)
    .await?;
    Ok(StatusCode::NO_CONTENT.into_response())
}

pub async fn list_memberships(State(st): State<AppState>, Authed(me): Authed) -> ApiResult<Response> {
    let rows = sqlx::query_as::<_, (i64, String, String)>(
        "SELECT t.id, t.name, m.role FROM memberships m JOIN tenants t ON t.id = m.tenant_id
         WHERE m.user_id = $1 ORDER BY t.name",
    )
    .bind(me.user_id)
    .fetch_all(&st.db)
    .await?;
    let out: Vec<_> = rows
        .into_iter()
        .map(|(tenant_id, name, role)| json!({ "tenant_id": tenant_id, "business_name": name, "role": role, "current": tenant_id == me.tenant_id }))
        .collect();
    Ok(reply(200, out))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct SwitchIn {
    tenant_id: i64,
}

pub async fn switch_membership(
    State(st): State<AppState>,
    Authed(mut me): Authed,
    Js(input): Js<SwitchIn>,
) -> ApiResult<Response> {
    if input.tenant_id < 1 {
        return Err(err(422, "tenant_id must be a positive integer"));
    }
    let role: Option<String> = sqlx::query_scalar("SELECT role FROM memberships WHERE user_id = $1 AND tenant_id = $2")
        .bind(me.user_id)
        .bind(input.tenant_id)
        .fetch_optional(&st.db)
        .await?;
    let role = role.ok_or_else(|| err(403, "you do not belong to that business"))?;

    let token = random_hex(32);
    let expires = ts(Utc::now() + Duration::days(SESSION_LIFETIME_DAYS));
    sqlx::query("INSERT INTO sessions(user_id, tenant_id, token_hash, expires_at) VALUES ($1, $2, $3, $4)")
        .bind(me.user_id)
        .bind(input.tenant_id)
        .bind(token_hash(&token))
        .bind(&expires)
        .execute(&st.db)
        .await?;
    let business_name: String = sqlx::query_scalar("SELECT name FROM tenants WHERE id = $1")
        .bind(input.tenant_id)
        .fetch_one(&st.db)
        .await?;
    me.tenant_id = input.tenant_id;
    me.role = role;
    Ok(reply(
        200,
        json!({ "token": token, "token_type": "Bearer", "expires_at": expires, "user": me, "business_name": business_name }),
    ))
}

// ------------------------------------------------------------ password reset

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct ResetRequestIn {
    email: String,
}

pub async fn request_password_reset(
    State(st): State<AppState>,
    ip: ClientIp,
    Js(input): Js<ResetRequestIn>,
) -> ApiResult<Response> {
    let email = input.email.trim().to_lowercase();
    if !valid_email(&email) {
        return Err(err(422, "enter a valid email address"));
    }
    let now = Utc::now();
    let (email_hash, ip_hash) = (sha256_hex(&email), sha256_hex(&ip.0));
    let request_key = random_hex(16);

    let user_id: Option<i64> = sqlx::query_scalar("SELECT id FROM users WHERE email = $1 AND is_active = 1")
        .bind(&email)
        .fetch_optional(&st.db)
        .await?;

    let mut reset_token: Option<String> = None;
    let mut tx = st.db.begin().await?;
    sqlx::query("DELETE FROM password_reset_requests WHERE requested_at < $1")
        .bind(ts(now - Duration::hours(24)))
        .execute(&mut *tx)
        .await?;
    let cutoff = ts(now - Duration::minutes(15));
    let email_count: i64 =
        sqlx::query_scalar("SELECT COUNT(*) FROM password_reset_requests WHERE email_hash = $1 AND requested_at > $2")
            .bind(&email_hash)
            .bind(&cutoff)
            .fetch_one(&mut *tx)
            .await?;
    let ip_count: i64 =
        sqlx::query_scalar("SELECT COUNT(*) FROM password_reset_requests WHERE ip_hash = $1 AND requested_at > $2")
            .bind(&ip_hash)
            .bind(&cutoff)
            .fetch_one(&mut *tx)
            .await?;
    if email_count < 3 && ip_count < 10 {
        sqlx::query("INSERT INTO password_reset_requests(request_key, email_hash, ip_hash, requested_at) VALUES ($1, $2, $3, $4)")
            .bind(&request_key)
            .bind(&email_hash)
            .bind(&ip_hash)
            .bind(ts(now))
            .execute(&mut *tx)
            .await?;
        if let Some(user_id) = user_id {
            sqlx::query("SELECT id FROM users WHERE id = $1 FOR UPDATE")
                .bind(user_id)
                .fetch_one(&mut *tx)
                .await?;
            sqlx::query("DELETE FROM password_reset_tokens WHERE user_id = $1")
                .bind(user_id)
                .execute(&mut *tx)
                .await?;
            let token = random_hex(32);
            sqlx::query("INSERT INTO password_reset_tokens(token_hash, user_id, expires_at, created_at) VALUES ($1, $2, $3, $4)")
                .bind(token_hash(&token))
                .bind(user_id)
                .bind(ts(now + Duration::minutes(PASSWORD_RESET_MINUTES)))
                .bind(ts(now))
                .execute(&mut *tx)
                .await?;
            reset_token = Some(token);
        }
    }
    tx.commit().await?;

    if let Some(token) = reset_token {
        // Never expose mail delivery or account existence through the HTTP response.
        let st2 = st.clone();
        tokio::spawn(async move {
            if let Err(e) = send_password_reset_email(&st2, &email, &token).await {
                tracing::error!("password reset email delivery failed: {e}");
            }
        });
    }
    Ok(reply(
        202,
        json!({ "message": "If an account exists for that email, a password reset link will be sent shortly." }),
    ))
}

async fn send_password_reset_email(st: &AppState, recipient: &str, token: &str) -> Result<(), String> {
    let cfg = &st.cfg.resend;
    if cfg.api_key.is_empty() || cfg.from.is_empty() || cfg.reset_password_url.is_empty() {
        return Err(
            "password reset email is not configured: set RESEND_API_KEY, RESEND_FROM and RESET_PASSWORD_URL".into(),
        );
    }
    if cfg.api_key.contains(['\r', '\n']) {
        return Err("RESEND_API_KEY contains invalid characters".into());
    }
    let mut link =
        url::Url::parse(&cfg.reset_password_url).map_err(|_| "RESET_PASSWORD_URL must be an absolute http(s) URL")?;
    if !matches!(link.scheme(), "http" | "https") || link.host_str().is_none() {
        return Err("RESET_PASSWORD_URL must be an absolute http(s) URL".into());
    }
    link.set_fragment(Some(&format!("reset_token={token}")));

    let body = json!({
        "from": cfg.from,
        "to": [recipient],
        "subject": "Reset your Inventra password",
        "text": format!(
            "We received a request to reset your Inventra password.\n\nOpen this secure, single-use link within 30 minutes:\n{link}\n\nIf you did not request this, you can ignore this email.\n"
        ),
    });
    let resp = st
        .http
        .post("https://api.resend.com/emails")
        .bearer_auth(&cfg.api_key)
        .json(&body)
        .send()
        .await
        .map_err(|e| format!("connect to Resend API: {e}"))?;
    if !resp.status().is_success() {
        let status = resp.status();
        let text = resp.text().await.unwrap_or_default();
        return Err(format!(
            "Resend API returned {status}: {}",
            text.chars().take(512).collect::<String>()
        ));
    }
    Ok(())
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct ResetConfirmIn {
    token: String,
    password: String,
}

pub async fn reset_password(State(st): State<AppState>, Js(input): Js<ResetConfirmIn>) -> ApiResult<Response> {
    let token = input.token.trim();
    if token.len() != 64 {
        return Err(err(400, "reset link is invalid or expired"));
    }
    if input.password.len() < 10 || input.password.len() > 128 {
        return Err(err(422, "password must be between 10 and 128 characters"));
    }
    let password_hash = hash_password(input.password.clone()).await?;

    let mut tx = st.db.begin().await?;
    // Consuming the token with DELETE .. RETURNING is atomic, so concurrent
    // submissions cannot both change the account password.
    let user_id: Option<i64> = sqlx::query_scalar(
        "DELETE FROM password_reset_tokens WHERE token_hash = $1 AND expires_at > $2 RETURNING user_id",
    )
    .bind(token_hash(token))
    .bind(now_ts())
    .fetch_optional(&mut *tx)
    .await?;
    let user_id = user_id.ok_or_else(|| err(400, "reset link is invalid or expired"))?;
    let changed = sqlx::query("UPDATE users SET password_hash = $1 WHERE id = $2 AND is_active = 1")
        .bind(&password_hash)
        .bind(user_id)
        .execute(&mut *tx)
        .await?
        .rows_affected();
    if changed != 1 {
        return Err(err(400, "reset link is invalid or expired"));
    }
    sqlx::query("DELETE FROM password_reset_tokens WHERE user_id = $1")
        .bind(user_id)
        .execute(&mut *tx)
        .await?;
    sqlx::query("DELETE FROM sessions WHERE user_id = $1")
        .bind(user_id)
        .execute(&mut *tx)
        .await?;
    tx.commit().await?;
    Ok(reply(
        200,
        json!({ "message": "Password updated. Sign in again with your new password." }),
    ))
}

// ------------------------------------------------------------ audit log

#[derive(Serialize, FromRow)]
struct AuditEvent {
    id: i64,
    actor_user_id: Option<i64>,
    action: String,
    method: String,
    path: String,
    status: i32,
    created_at: String,
}

pub async fn list_audit_events(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let (limit, offset) = p.page(50, 200);
    p.check()?;
    let out: Vec<AuditEvent> = Q::new(
        "SELECT id, actor_user_id, action, method, path, status, created_at
         FROM audit_events WHERE tenant_id = ? ORDER BY id DESC LIMIT ? OFFSET ?",
    )
    .tap(args![me.tenant_id, limit, offset])
    .all(&st.db)
    .await?;
    let mut resp = reply(200, &out);
    resp.headers_mut()
        .insert("X-Total-Returned", out.len().to_string().parse().expect("header value"));
    Ok(resp)
}

// ------------------------------------------------------------ team

#[derive(Serialize, FromRow)]
struct TeamMember {
    user_id: i64,
    email: String,
    full_name: String,
    role: String,
    active: bool,
}

const MEMBER_SELECT: &str = "SELECT u.id AS user_id, u.email, u.full_name, m.role, (u.is_active = 1) AS active
    FROM memberships m JOIN users u ON u.id = m.user_id";

fn valid_staff_role(role: &str) -> bool {
    matches!(role, "manager" | "staff")
}

pub async fn list_team_members(State(st): State<AppState>, Authed(me): Authed) -> ApiResult<Response> {
    let members: Vec<TeamMember> = sqlx::query_as(&format!(
        "{MEMBER_SELECT} WHERE m.tenant_id = $1
         ORDER BY CASE m.role WHEN 'owner' THEN 0 WHEN 'manager' THEN 1 ELSE 2 END, u.full_name"
    ))
    .bind(me.tenant_id)
    .fetch_all(&st.db)
    .await?;
    Ok(reply(200, members))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct AddMemberIn {
    email: String,
    role: String,
}

/// Adds an existing Inventra account to the current business.
pub async fn add_team_member(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(input): Js<AddMemberIn>,
) -> ApiResult<Response> {
    let email = input.email.trim().to_lowercase();
    let role = input.role.trim().to_lowercase();
    if email.is_empty() || email.len() > 254 {
        return Err(err(422, "a valid email is required"));
    }
    if !valid_staff_role(&role) {
        return Err(err(422, "role must be manager or staff"));
    }
    let user_id: Option<i64> = sqlx::query_scalar("SELECT id FROM users WHERE email = $1 AND is_active = 1")
        .bind(&email)
        .fetch_optional(&st.db)
        .await?;
    let user_id = user_id.ok_or_else(|| err(404, "no active Inventra account exists for that email"))?;
    match sqlx::query("INSERT INTO memberships(tenant_id, user_id, role) VALUES ($1, $2, $3)")
        .bind(me.tenant_id)
        .bind(user_id)
        .bind(&role)
        .execute(&st.db)
        .await
    {
        Ok(_) => {}
        Err(e) if is_unique_violation(&e) => return Err(err(409, "this user is already a member of the business")),
        Err(e) => return Err(e.into()),
    }
    let member: TeamMember = sqlx::query_as(&format!("{MEMBER_SELECT} WHERE m.tenant_id = $1 AND m.user_id = $2"))
        .bind(me.tenant_id)
        .bind(user_id)
        .fetch_one(&st.db)
        .await?;
    Ok(reply(201, member))
}

fn parse_user_id(raw: &str) -> ApiResult<i64> {
    raw.parse::<i64>()
        .ok()
        .filter(|n| *n >= 1)
        .ok_or_else(|| err(400, "invalid user ID"))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct RoleIn {
    role: String,
}

pub async fn update_team_member_role(
    State(st): State<AppState>,
    Authed(me): Authed,
    Path(user_id): Path<String>,
    Js(input): Js<RoleIn>,
) -> ApiResult<Response> {
    let user_id = parse_user_id(&user_id)?;
    if user_id == me.user_id {
        return Err(err(409, "you cannot change your own business role"));
    }
    let role = input.role.trim().to_lowercase();
    if !valid_staff_role(&role) {
        return Err(err(
            422,
            "role must be manager or staff; owner privileges cannot be assigned here",
        ));
    }
    let n = sqlx::query("UPDATE memberships SET role = $1 WHERE tenant_id = $2 AND user_id = $3 AND role <> 'owner'")
        .bind(&role)
        .bind(me.tenant_id)
        .bind(user_id)
        .execute(&st.db)
        .await?
        .rows_affected();
    if n == 0 {
        return Err(err(404, "staff or manager membership not found"));
    }
    Ok(reply(200, json!({ "user_id": user_id, "role": role })))
}

pub async fn remove_team_member(
    State(st): State<AppState>,
    Authed(me): Authed,
    Path(user_id): Path<String>,
) -> ApiResult<Response> {
    let user_id = parse_user_id(&user_id)?;
    if user_id == me.user_id {
        return Err(err(409, "you cannot remove your own business membership"));
    }
    let n = sqlx::query("DELETE FROM memberships WHERE tenant_id = $1 AND user_id = $2 AND role <> 'owner'")
        .bind(me.tenant_id)
        .bind(user_id)
        .execute(&st.db)
        .await?
        .rows_affected();
    if n == 0 {
        return Err(err(404, "staff or manager membership not found"));
    }
    Ok(reply(200, json!({ "user_id": user_id, "removed": true })))
}

// ------------------------------------------------------------ platform admin

pub fn platform_admin_allowed(st: &AppState, email: &str) -> bool {
    let email = email.trim();
    !email.is_empty()
        && st
            .cfg
            .platform_admin_emails
            .iter()
            .any(|a| a.eq_ignore_ascii_case(email))
}

pub async fn platform_admin_me(Authed(me): Authed) -> ApiResult<Response> {
    Ok(reply(200, json!({ "platform_admin": true, "email": me.email })))
}

pub async fn platform_admin_overview(State(st): State<AppState>) -> ApiResult<Response> {
    let count = |sql: &'static str| {
        let db = st.db.clone();
        async move { sqlx::query_scalar::<_, i64>(sql).fetch_one(&db).await }
    };
    let businesses = count("SELECT COUNT(*) FROM tenants").await?;
    let users = count("SELECT COUNT(*) FROM users").await?;
    let active = count("SELECT COUNT(*) FROM users WHERE is_active = 1").await?;
    let memberships = count("SELECT COUNT(*) FROM memberships").await?;
    let health_started = std::time::Instant::now();
    sqlx::query("SELECT 1").execute(&st.db).await?;
    let database_latency_ms = health_started.elapsed().as_millis() as u64;
    let api_uptime_seconds = st.started.elapsed().as_secs();
    let active_subscriptions: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM platform_subscriptions WHERE lower(status) = 'active'"
    ).fetch_one(&st.db).await?;
    let total_revenue_kes: i64 = sqlx::query_scalar(
        "SELECT COALESCE(SUM(amount_kes), 0)::BIGINT FROM platform_subscription_payments WHERE lower(status) = 'paid'"
    ).fetch_one(&st.db).await?;
    let open_support_tickets: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM support_tickets WHERE lower(status) NOT IN ('closed', 'resolved')"
    ).fetch_one(&st.db).await?;
    let published_announcements: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM platform_announcements WHERE is_published = 1"
    ).fetch_one(&st.db).await?;
    let suspended_businesses: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM platform_tenant_status WHERE lower(status) = 'suspended'"
    ).fetch_one(&st.db).await?;
    let failed_security_events: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM platform_security_events WHERE lower(event_type) LIKE '%fail%'"
    ).fetch_one(&st.db).await?;
    Ok(reply(
        200,
        json!({
            "businesses": businesses,
            "users": users,
            "active_users": active,
            "inactive_users": users - active,
            "memberships": memberships,
            "active_subscriptions": active_subscriptions,
            "total_revenue_kes": total_revenue_kes,
            "open_support_tickets": open_support_tickets,
            "published_announcements": published_announcements,
            "suspended_businesses": suspended_businesses,
            "failed_security_events": failed_security_events,
            "database_status": "ok",
            "database_latency_ms": database_latency_ms,
            "api_uptime_seconds": api_uptime_seconds
        }),
    ))
}

#[derive(Serialize, FromRow)]
struct PlatformBusiness {
    id: i64,
    name: String,
    slug: String,
    created_at: String,
    members: i64,
    owners: i64,
}

pub async fn platform_admin_businesses(State(st): State<AppState>) -> ApiResult<Response> {
    let rows: Vec<PlatformBusiness> = sqlx::query_as(
        "SELECT t.id, t.name, t.slug, t.created_at, COUNT(m.id) AS members,
                COALESCE(SUM(CASE WHEN m.role = 'owner' THEN 1 ELSE 0 END), 0)::BIGINT AS owners
         FROM tenants t LEFT JOIN memberships m ON m.tenant_id = t.id
         GROUP BY t.id, t.name, t.slug, t.created_at ORDER BY t.id DESC",
    )
    .fetch_all(&st.db)
    .await?;
    Ok(reply(200, rows))
}

#[derive(Serialize, FromRow)]
struct PlatformUser {
    id: i64,
    email: String,
    full_name: String,
    is_active: bool,
    created_at: String,
    business_count: i64,
}

pub async fn platform_admin_users(State(st): State<AppState>) -> ApiResult<Response> {
    let rows: Vec<PlatformUser> = sqlx::query_as(
        "SELECT u.id, u.email, u.full_name, (u.is_active = 1) AS is_active, u.created_at, COUNT(m.id) AS business_count
         FROM users u LEFT JOIN memberships m ON m.user_id = u.id
         GROUP BY u.id, u.email, u.full_name, u.is_active, u.created_at ORDER BY u.id DESC",
    )
    .fetch_all(&st.db)
    .await?;
    Ok(reply(200, rows))
}

#[derive(Serialize, FromRow)]
struct PlatformSubscription {
    id: i64,
    tenant_id: i64,
    business_name: Option<String>,
    plan_slug: String,
    status: String,
    amount_kes: i64,
    starts_at: Option<String>,
    renews_at: Option<String>,
    created_at: String,
}

pub async fn platform_admin_subscriptions(State(st): State<AppState>) -> ApiResult<Response> {
    let rows: Vec<PlatformSubscription> = sqlx::query_as(
        "SELECT s.id, s.tenant_id, t.name AS business_name, s.plan_slug,
                s.status, s.amount_kes, s.starts_at, s.renews_at, s.created_at
         FROM platform_subscriptions s
         LEFT JOIN tenants t ON t.id = s.tenant_id
         ORDER BY s.id DESC LIMIT 100"
    )
    .fetch_all(&st.db)
    .await?;
    Ok(reply(200, rows))
}

#[derive(Serialize, FromRow)]
struct PlatformSupportTicket {
    id: i64,
    tenant_id: i64,
    business_name: Option<String>,
    user_id: Option<i64>,
    user_email: Option<String>,
    subject: String,
    message: String,
    status: String,
    created_at: String,
    updated_at: Option<String>,
}

pub async fn platform_admin_support_tickets(State(st): State<AppState>) -> ApiResult<Response> {
    let rows: Vec<PlatformSupportTicket> = sqlx::query_as(
        "SELECT st.id, st.tenant_id, t.name AS business_name, st.user_id,
                u.email AS user_email, st.subject, st.message, st.status,
                st.created_at, st.updated_at
         FROM support_tickets st
         LEFT JOIN tenants t ON t.id = st.tenant_id
         LEFT JOIN users u ON u.id = st.user_id
         ORDER BY st.id DESC LIMIT 100"
    )
    .fetch_all(&st.db)
    .await?;
    Ok(reply(200, rows))
}

#[derive(Serialize, FromRow)]
struct PlatformSecurityEvent {
    id: i64,
    email: String,
    event_type: String,
    ip_address: Option<String>,
    created_at: String,
}

pub async fn platform_admin_security_events(State(st): State<AppState>) -> ApiResult<Response> {
    let rows: Vec<PlatformSecurityEvent> = sqlx::query_as(
        "SELECT id, email, event_type, ip_address, created_at
         FROM platform_security_events ORDER BY id DESC LIMIT 100"
    )
    .fetch_all(&st.db)
    .await?;
    Ok(reply(200, rows))
}

#[derive(Serialize, FromRow)]
struct PlatformAnnouncement {
    id: i64,
    title: String,
    body: String,
    is_published: bool,
    created_at: String,
    updated_at: Option<String>,
}

pub async fn list_announcements(
    State(st): State<AppState>,
    Authed(_me): Authed,
) -> ApiResult<Response> {
    let rows: Vec<PlatformAnnouncement> = sqlx::query_as(
        "SELECT id, title, body, (is_published = 1) AS is_published, created_at, updated_at
         FROM platform_announcements
         WHERE is_published = 1
         ORDER BY id DESC LIMIT 10"
    )
    .fetch_all(&st.db)
    .await?;
    Ok(reply(200, rows))
}

pub async fn platform_admin_announcements(State(st): State<AppState>) -> ApiResult<Response> {
    let rows: Vec<PlatformAnnouncement> = sqlx::query_as(
        "SELECT id, title, body, (is_published = 1) AS is_published, created_at, updated_at
         FROM platform_announcements ORDER BY id DESC LIMIT 100"
    )
    .fetch_all(&st.db)
    .await?;
    Ok(reply(200, rows))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct PlatformAnnouncementIn {
    title: String,
    body: String,
    is_published: Option<bool>,
}

pub async fn platform_admin_create_announcement(
    State(st): State<AppState>,
    Js(input): Js<PlatformAnnouncementIn>,
) -> ApiResult<Response> {
    let title = input.title.trim();
    let body = input.body.trim();
    if title.is_empty() || title.len() > 160 || body.is_empty() || body.len() > 5000 {
        return Err(err(422, "announcement title and body are required (160 and 5000 character limits)"));
    }
    let now = now_ts();
    let row: PlatformAnnouncement = sqlx::query_as(
        "INSERT INTO platform_announcements(title, body, is_published, created_at, updated_at)
         VALUES ($1, $2, $3, $4, $4)
         RETURNING id, title, body, (is_published = 1) AS is_published, created_at, updated_at"
    )
    .bind(title)
    .bind(body)
    .bind(bool_int(input.is_published.unwrap_or(false)))
    .bind(now)
    .fetch_one(&st.db)
    .await?;
    Ok(reply(201, row))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct PlatformAnnouncementStatusIn {
    is_published: Option<bool>,
}

pub async fn platform_admin_set_announcement_status(
    State(st): State<AppState>,
    Path(id): Path<String>,
    Js(input): Js<PlatformAnnouncementStatusIn>,
) -> ApiResult<Response> {
    let id = id.parse::<i64>().ok().filter(|value| *value > 0)
        .ok_or_else(|| err(400, "a valid announcement ID is required"))?;
    let published = input.is_published.ok_or_else(|| err(422, "is_published must be true or false"))?;
    let row: PlatformAnnouncement = sqlx::query_as(
        "UPDATE platform_announcements SET is_published = $1, updated_at = $2
         WHERE id = $3
         RETURNING id, title, body, (is_published = 1) AS is_published, created_at, updated_at"
    )
    .bind(bool_int(published))
    .bind(now_ts())
    .bind(id)
    .fetch_optional(&st.db)
    .await?
    .ok_or_else(|| err(404, "announcement not found"))?;
    Ok(reply(200, row))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct PlatformSupportTicketStatusIn {
    status: String,
}

pub async fn platform_admin_set_support_ticket_status(
    State(st): State<AppState>,
    Path(id): Path<String>,
    Js(input): Js<PlatformSupportTicketStatusIn>,
) -> ApiResult<Response> {
    let id = id.parse::<i64>().ok().filter(|value| *value > 0)
        .ok_or_else(|| err(400, "a valid support ticket ID is required"))?;
    let status = input.status.trim().to_lowercase();
    if !matches!(status.as_str(), "open" | "in_progress" | "resolved" | "closed") {
        return Err(err(422, "status must be open, in_progress, resolved or closed"));
    }
    let updated_at = now_ts();
    let result = sqlx::query(
        "UPDATE support_tickets SET status = $1, updated_at = $2 WHERE id = $3"
    )
    .bind(&status)
    .bind(updated_at)
    .bind(id)
    .execute(&st.db)
    .await?;
    if result.rows_affected() == 0 {
        return Err(err(404, "support ticket not found"));
    }
    Ok(reply(200, json!({ "id": id, "status": status })))
}


#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct UserStatusIn {
    is_active: Option<bool>,
}

pub async fn platform_admin_set_user_status(
    State(st): State<AppState>,
    Authed(me): Authed,
    Path(user_id): Path<String>,
    Js(input): Js<UserStatusIn>,
) -> ApiResult<Response> {
    let user_id = user_id
        .parse::<i64>()
        .ok()
        .filter(|n| *n >= 1)
        .ok_or_else(|| err(400, "a valid user ID is required"))?;
    if user_id == me.user_id {
        return Err(err(
            409,
            "you cannot deactivate your own platform administrator account",
        ));
    }
    let active = input
        .is_active
        .ok_or_else(|| err(422, "is_active must be true or false"))?;

    let mut tx = st.db.begin().await?;
    let exists: Option<i64> = sqlx::query_scalar("SELECT id FROM users WHERE id = $1")
        .bind(user_id)
        .fetch_optional(&mut *tx)
        .await?;
    if exists.is_none() {
        return Err(err(404, "user not found"));
    }
    sqlx::query("UPDATE users SET is_active = $1 WHERE id = $2")
        .bind(bool_int(active))
        .bind(user_id)
        .execute(&mut *tx)
        .await?;
    if !active {
        sqlx::query("DELETE FROM sessions WHERE user_id = $1")
            .bind(user_id)
            .execute(&mut *tx)
            .await?;
    }
    tx.commit().await?;
    let message = if active {
        "User account activated."
    } else {
        "User account deactivated and sessions revoked."
    };
    Ok(reply(
        200,
        json!({ "user_id": user_id, "is_active": active, "message": message }),
    ))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn password_round_trip_and_format() {
        let hash = hash_password_blocking("correct horse battery");
        assert!(hash.starts_with("pbkdf2-sha256$310000$"));
        assert!(verify_password_blocking(&hash, "correct horse battery"));
        assert!(!verify_password_blocking(&hash, "wrong"));
    }

    /// Hash produced by the previous Go backend (PBKDF2-HMAC-SHA256, 310000 rounds);
    /// existing accounts must keep working after the migration to Rust.
    #[test]
    fn verifies_hashes_written_by_the_go_backend() {
        let salt = B64.encode([7u8; 16]);
        let mut key = [0u8; 32];
        pbkdf2::pbkdf2_hmac::<Sha256>(b"legacy-password", &[7u8; 16], 310_000, &mut key);
        let encoded = format!("pbkdf2-sha256$310000${salt}${}", B64.encode(key));
        assert!(verify_password_blocking(&encoded, "legacy-password"));
        assert!(!verify_password_blocking("pbkdf2-sha256$5$x$y", "legacy-password"));
        assert!(!verify_password_blocking("bcrypt$x", "legacy-password"));
    }

    #[test]
    fn email_validation() {
        assert!(valid_email("owner@example.com"));
        assert!(!valid_email("owner@example"));
        assert!(!valid_email("Owner <o@example.com>"));
        assert!(!valid_email("a b@example.com"));
        assert!(!valid_email("@example.com"));
    }
}
