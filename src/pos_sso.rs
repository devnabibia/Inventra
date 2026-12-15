//! Short-lived POS launch credentials. The raw handoff code is returned once;
//! only its SHA-256 hash is persisted. Exchange is a separate server-to-server step.
use crate::auth::{Authed, Identity};
use crate::error::{err, ApiResult};
use crate::state::AppState;
use crate::util::{random_hex, reply, token_hash};
use axum::extract::State;
use axum::Json;
use axum::response::Response;
use serde::Deserialize;
use serde_json::json;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub struct IssueHandoffInput {
    pub branch_id: i64,
}

pub async fn issue_handoff(
    State(st): State<AppState>,
    Authed(me): Authed,
    Json(input): Json<IssueHandoffInput>,
) -> ApiResult<Response> {
    if input.branch_id < 1 {
        return Err(err(422, "branch_id must be a positive integer"));
    }

    let audience = std::env::var("POS_SSO_AUDIENCE")
        .unwrap_or_default()
        .trim()
        .to_string();
    if audience.is_empty() || audience.len() > 255 {
        return Err(err(503, "POS SSO is not configured"));
    }

    // Never trust the browser's branch selection without checking its tenant.
    let branch = sqlx::query_scalar::<_, i64>(
        "SELECT id FROM branches WHERE id = $1 AND tenant_id = $2 AND is_active = 1",
    )
    .bind(input.branch_id)
    .bind(me.tenant_id)
    .fetch_optional(&st.db)
    .await?;
    if branch.is_none() {
        return Err(err(403, "the selected branch is not active or is not part of this business"));
    }

    let code = random_hex(32);
    let code_hash = token_hash(&code);
    let now = chrono::Utc::now().timestamp();
    let expires_at = now + 60;

    sqlx::query(
        "INSERT INTO pos_handoff_codes
         (code_hash, user_id, tenant_id, branch_id, audience, expires_at, created_at)
         VALUES ($1, $2, $3, $4, $5, $6, $7)",
    )
    .bind(code_hash)
    .bind(me.user_id)
    .bind(me.tenant_id)
    .bind(input.branch_id)
    .bind(&audience)
    .bind(expires_at)
    .bind(now)
    .execute(&st.db)
    .await?;

    Ok(reply(201, json!({
        "handoff_code": code,
        "expires_at": expires_at,
        "expires_in_seconds": 60,
        "audience": audience
    })))
}
