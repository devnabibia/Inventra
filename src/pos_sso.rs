//! Secure server-to-server POS SSO exchange.
use crate::auth::{Authed, Identity};
use crate::error::{err, ApiResult};
use crate::state::AppState;
use crate::util::{random_hex, reply, token_hash};
use axum::extract::State;
use axum::http::HeaderMap;
use axum::Json;
use axum::response::Response;
use serde::{Deserialize, Serialize};
use serde_json::json;
use subtle::ConstantTimeEq;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub struct IssueHandoffInput { pub branch_id: i64 }

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ExchangeInput { pub handoff_code: String }

#[derive(Serialize, sqlx::FromRow)]
struct HandoffIdentity {
    user_id: i64,
    tenant_id: i64,
    branch_id: i64,
    email: String,
    full_name: String,
    role: String,
}

fn configured(name: &str) -> String {
    std::env::var(name).unwrap_or_default().trim().to_string()
}

fn valid_service_secret(headers: &HeaderMap) -> bool {
    let expected = configured("POS_SSO_SHARED_SECRET");
    let supplied = headers.get("x-pos-sso-secret").and_then(|v| v.to_str().ok()).unwrap_or("");
    !expected.is_empty()
        && expected.len() == supplied.len()
        && bool::from(expected.as_bytes().ct_eq(supplied.as_bytes()))
}

pub async fn issue_handoff(
    State(st): State<AppState>,
    Authed(me): Authed,
    Json(input): Json<IssueHandoffInput>,
) -> ApiResult<Response> {
    if input.branch_id < 1 {
        return Err(err(422, "branch_id must be a positive integer"));
    }
    let audience = configured("POS_SSO_AUDIENCE");
    if audience.is_empty() || audience.len() > 255 {
        return Err(err(503, "POS SSO is not configured"));
    }
    let branch = sqlx::query_scalar::<_, i64>(
        "SELECT id FROM branches WHERE id = $1 AND tenant_id = $2 AND is_active = 1",
    )
    .bind(input.branch_id).bind(me.tenant_id).fetch_optional(&st.db).await?;
    if branch.is_none() {
        return Err(err(403, "the selected branch is not active or is not part of this business"));
    }
    let code = random_hex(32);
    let now = chrono::Utc::now().timestamp();
    let expires_at = now + 60;
    sqlx::query(
        "INSERT INTO pos_handoff_codes
         (code_hash, user_id, tenant_id, branch_id, audience, expires_at, created_at)
         VALUES ($1, $2, $3, $4, $5, $6, $7)",
    )
    .bind(token_hash(&code)).bind(me.user_id).bind(me.tenant_id)
    .bind(input.branch_id).bind(&audience).bind(expires_at).bind(now)
    .execute(&st.db).await?;
    Ok(reply(201, json!({
        "handoff_code": code, "expires_at": expires_at,
        "expires_in_seconds": 60, "audience": audience
    })))
}

/// Called only by the POS backend. The code is consumed atomically and exchanged
/// for an eight-hour credential restricted to this user, tenant and branch.
pub async fn exchange_handoff(
    State(st): State<AppState>,
    headers: HeaderMap,
    Json(input): Json<ExchangeInput>,
) -> ApiResult<Response> {
    if !valid_service_secret(&headers) {
        return Err(err(401, "POS service authentication failed"));
    }
    if input.handoff_code.len() != 64 || !input.handoff_code.bytes().all(|b| b.is_ascii_hexdigit()) {
        return Err(err(401, "handoff code is invalid or expired"));
    }
    let audience = configured("POS_SSO_AUDIENCE");
    if audience.is_empty() {
        return Err(err(503, "POS SSO is not configured"));
    }
    let now = chrono::Utc::now().timestamp();
    let mut tx = st.db.begin().await?;
    let identity = sqlx::query_as::<_, HandoffIdentity>(
        "UPDATE pos_handoff_codes h
         SET consumed_at = $2
         FROM memberships m, users u, branches b
         WHERE h.code_hash = $1 AND h.consumed_at IS NULL
           AND h.expires_at > $2 AND h.audience = $3
           AND m.user_id = h.user_id AND m.tenant_id = h.tenant_id
           AND u.id = h.user_id AND u.is_active = 1
           AND b.id = h.branch_id AND b.tenant_id = h.tenant_id AND b.is_active = 1
         RETURNING h.user_id, h.tenant_id, h.branch_id, u.email, u.full_name, m.role",
    )
    .bind(token_hash(&input.handoff_code)).bind(now).bind(&audience)
    .fetch_optional(&mut *tx).await?;
    let Some(identity) = identity else {
        return Err(err(401, "handoff code is invalid, expired or already used"));
    };
    let access_token = random_hex(32);
    let expires_at = now + 8 * 60 * 60;
    sqlx::query(
        "INSERT INTO pos_access_tokens
         (token_hash, user_id, tenant_id, branch_id, audience, expires_at, created_at)
         VALUES ($1, $2, $3, $4, $5, $6, $7)",
    )
    .bind(token_hash(&access_token)).bind(identity.user_id).bind(identity.tenant_id)
    .bind(identity.branch_id).bind(&audience).bind(expires_at).bind(now)
    .execute(&mut *tx).await?;
    tx.commit().await?;
    Ok(reply(200, json!({
        "access_token": access_token,
        "token_type": "Bearer",
        "expires_at": expires_at,
        "user": {
            "id": identity.user_id, "email": identity.email,
            "full_name": identity.full_name, "role": identity.role
        },
        "business_id": identity.tenant_id,
        "branch_id": identity.branch_id
    })))
}


/// Branch context carried by a POS-scoped credential. This is deliberately
/// separate from the general Inventra identity so POS requests cannot choose
/// another branch through client-controlled parameters.
#[derive(Clone, Copy, Debug)]
pub struct PosBranch(pub i64);

/// Resolve a POS-only bearer credential. The query revalidates the user,
/// membership and branch on every request so deactivation takes effect
/// immediately. Callers must expose this identity only on POS integration routes.
pub async fn identity_from_pos_headers(
    st: &AppState,
    headers: &HeaderMap,
) -> ApiResult<(Identity, PosBranch)> {
    let header = headers.get(axum::http::header::AUTHORIZATION)
        .and_then(|v| v.to_str().ok()).unwrap_or("");
    let token = header.strip_prefix("Bearer ").unwrap_or("").trim();
    if token.len() != 64 || !token.bytes().all(|b| b.is_ascii_hexdigit()) {
        return Err(err(401, "invalid or expired POS session"));
    }
    let audience = configured("POS_SSO_AUDIENCE");
    if audience.is_empty() {
        return Err(err(503, "POS SSO is not configured"));
    }
    let row = sqlx::query_as::<_, (i64, i64, String, String, String, i64)>(
        "SELECT u.id, p.tenant_id, u.email, u.full_name, m.role, p.branch_id
         FROM pos_access_tokens p
         JOIN users u ON u.id = p.user_id
         JOIN memberships m ON m.user_id = p.user_id AND m.tenant_id = p.tenant_id
         JOIN branches b ON b.id = p.branch_id AND b.tenant_id = p.tenant_id
         WHERE p.token_hash = $1 AND p.audience = $2
           AND p.expires_at > $3 AND p.revoked_at IS NULL
           AND u.is_active = 1 AND b.is_active = 1"
    )
    .bind(token_hash(token))
    .bind(audience)
    .bind(chrono::Utc::now().timestamp())
    .fetch_optional(&st.db)
    .await?;
    match row {
        Some((user_id, tenant_id, email, full_name, role, branch_id)) => Ok((
            Identity { user_id, tenant_id, email, full_name, role },
            PosBranch(branch_id),
        )),
        None => Err(err(401, "invalid or expired POS session")),
    }
}


/// Minimal identity endpoint for the POS server to validate its scoped credential.
pub async fn pos_me(
    axum::extract::Extension(identity): axum::extract::Extension<Identity>,
    axum::extract::Extension(branch): axum::extract::Extension<PosBranch>,
) -> Response {
    reply(200, json!({
        "user": {
            "id": identity.user_id,
            "email": identity.email,
            "full_name": identity.full_name,
            "role": identity.role
        },
        "business_id": identity.tenant_id,
        "branch_id": branch.0
    }))
}
