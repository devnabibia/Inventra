//! Server-side payment intents: Safaricom Daraja STK Push and Stripe Checkout.
//! Provider credentials stay in the backend environment.

use crate::auth::Authed;
use crate::error::{err, ApiResult};
use crate::state::AppState;
use crate::util::*;
use axum::body::Bytes;
use axum::extract::{Extension, Path, State};
use axum::http::HeaderMap;
use axum::response::Response;
use base64::Engine;
use hmac::{Hmac, Mac};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use sha2::Sha256;
use sqlx::{FromRow, PgConnection, PgPool};
use subtle::ConstantTimeEq;

pub async fn payment_configuration(State(st): State<AppState>) -> ApiResult<Response> {
    let m = &st.cfg.mpesa;
    let s = &st.cfg.stripe;
    let mpesa = ![
        &m.consumer_key,
        &m.consumer_secret,
        &m.shortcode,
        &m.passkey,
        &m.callback_token,
    ]
    .iter()
    .any(|v| v.is_empty())
        && m.callback_base_url.starts_with("https://")
        && m.callback_token.len() >= 32
        && matches!(m.transaction_type.as_str(), "CustomerPayBillOnline" | "CustomerBuyGoodsOnline");
    let card = ![&s.secret_key, &s.webhook_secret, &s.success_url, &s.cancel_url]
        .iter()
        .any(|v| v.is_empty());
    Ok(reply(200, json!({ "mpesa_available": mpesa, "card_available": card })))
}

#[derive(Serialize, FromRow)]
struct PaymentIntent {
    id: String,
    provider: String,
    #[serde(rename = "amount", serialize_with = "ser_money")]
    amount_cents: i64,
    status: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    provider_reference: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    checkout_url: Option<String>,
    created_at: String,
}

async fn mark_failed(db: &PgPool, id: &str, tenant: i64) {
    let _ = sqlx::query("UPDATE payment_intents SET status = 'failed', updated_at = $1 WHERE id = $2 AND tenant_id = $3 AND status = 'pending'")
        .bind(now_ts())
        .bind(id)
        .bind(tenant)
        .execute(db)
        .await;
}

/// Accepts 07XXXXXXXX, 01XXXXXXXX, +2547..., 2541...; returns `254XXXXXXXXX` or empty.
pub fn normalize_kenyan_phone(raw: &str) -> String {
    let mut phone: String = raw.trim().replace(' ', "");
    if let Some(rest) = phone.strip_prefix('+') {
        phone = rest.to_string();
    }
    if phone.starts_with('0') && phone.len() == 10 {
        phone = format!("254{}", &phone[1..]);
    }
    if phone.len() != 12
        || !phone.bytes().all(|b| b.is_ascii_digit())
        || !(phone.starts_with("2547") || phone.starts_with("2541"))
    {
        return String::new();
    }
    phone
}

fn metadata_string(v: &Value) -> String {
    match v {
        Value::Number(n) => n
            .as_f64()
            .map(|f| (f as i64).to_string())
            .unwrap_or_else(|| n.to_string()),
        Value::String(s) => s.clone(),
        other => other.to_string(),
    }
}

fn mpesa_accepted() -> ApiResult<Response> {
    Ok(reply(200, json!({ "ResultCode": "0", "ResultDesc": "Accepted" })))
}

fn truncate(s: &str, n: usize) -> String {
    s.chars().take(n).collect()
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct StkIn {
    amount: f64,
    phone: String,
    reference: String,
    description: String,
}

pub async fn start_mpesa_stk(
    State(st): State<AppState>,
    Authed(me): Authed,
    pos_branch: Option<Extension<crate::pos_sso::PosBranch>>,
    Js(input): Js<StkIn>,
) -> ApiResult<Response> {
    let branch_id = pos_branch.map(|Extension(branch)| branch.0);
    let cents = to_cents(input.amount);
    if !valid_money(input.amount) || cents <= 0 {
        return Err(err(422, "amount must be greater than zero"));
    }
    if cents % 100 != 0 {
        return Err(err(422, "M-Pesa STK Push only accepts whole KES amounts"));
    }
    let phone = normalize_kenyan_phone(&input.phone);
    if phone.is_empty() {
        return Err(err(
            422,
            "phone must be a Kenyan mobile number, e.g. 07XXXXXXXX or 2547XXXXXXXX",
        ));
    }
    let m = &st.cfg.mpesa;
    if [
        &m.consumer_key,
        &m.consumer_secret,
        &m.shortcode,
        &m.passkey,
        &m.callback_base_url,
    ]
    .iter()
    .any(|v| v.is_empty())
        || m.callback_token.len() < 32
    {
        return Err(err(503, "M-Pesa is not configured. Set Daraja credentials, an HTTPS callback URL and a callback token of at least 32 characters in the backend environment."));
    }
    if !m.callback_base_url.starts_with("https://") {
        return Err(err(503, "MPESA_CALLBACK_BASE_URL must use HTTPS"));
    }
    if m.transaction_type != "CustomerPayBillOnline" && m.transaction_type != "CustomerBuyGoodsOnline" {
        return Err(err(
            503,
            "MPESA_TRANSACTION_TYPE must be CustomerPayBillOnline or CustomerBuyGoodsOnline",
        ));
    }
    let base = if m.production {
        "https://api.safaricom.co.ke"
    } else {
        "https://sandbox.safaricom.co.ke"
    };

    let auth = st
        .http
        .get(format!("{base}/oauth/v1/generate?grant_type=client_credentials"))
        .basic_auth(&m.consumer_key, Some(&m.consumer_secret))
        .send()
        .await
        .map_err(crate::error::ApiError::internal)?;
    if !auth.status().is_success() {
        return Err(err(502, "Safaricom authentication failed"));
    }
    let token = auth
        .json::<Value>()
        .await
        .ok()
        .and_then(|v| v["access_token"].as_str().map(String::from))
        .filter(|t| !t.is_empty());
    let token = token.ok_or_else(|| err(502, "Safaricom returned an invalid access token"))?;

    let id = random_hex(16);
    let now = chrono::Utc::now();
    sqlx::query(
        "INSERT INTO payment_intents(id, tenant_id, branch_id, provider, amount_cents, status, phone, created_at, updated_at)
         VALUES ($1, $2, $3, 'mpesa', $4, 'pending', $5, $6, $6)",
    )
    .bind(&id)
    .bind(me.tenant_id)
    .bind(branch_id)
    .bind(cents)
    .bind(&phone)
    .bind(ts(now))
    .execute(&st.db)
    .await?;

    let stamp = now.format("%Y%m%d%H%M%S").to_string();
    let password = base64::engine::general_purpose::STANDARD.encode(format!("{}{}{}", m.shortcode, m.passkey, stamp));
    let callback = format!("{}/payments/mpesa/callback/{}", m.callback_base_url, m.callback_token);
    let description = match input.description.trim() {
        "" => "POS checkout".to_string(),
        d => truncate(d, 13),
    };
    let account = match input.reference.trim() {
        "" => format!("INV-{}", &id[..12]),
        r => truncate(r, 12),
    };
    let payload = json!({
        "BusinessShortCode": m.shortcode, "Password": password, "Timestamp": stamp,
        "TransactionType": m.transaction_type, "Amount": cents / 100, "PartyA": phone, "PartyB": m.shortcode,
        "PhoneNumber": phone, "CallBackURL": callback, "AccountReference": account, "TransactionDesc": description,
    });
    let resp = match st
        .http
        .post(format!("{base}/mpesa/stkpush/v1/processrequest"))
        .bearer_auth(&token)
        .json(&payload)
        .send()
        .await
    {
        Ok(r) => r,
        Err(e) => {
            mark_failed(&st.db, &id, me.tenant_id).await;
            return Err(crate::error::ApiError::internal(e));
        }
    };
    let http_ok = resp.status().is_success();
    let Ok(result) = resp.json::<Value>().await else {
        mark_failed(&st.db, &id, me.tenant_id).await;
        return Err(err(502, "invalid Safaricom STK response"));
    };
    let checkout_id = result["CheckoutRequestID"].as_str().unwrap_or_default().to_string();
    if !http_ok || result["ResponseCode"].as_str() != Some("0") || checkout_id.is_empty() {
        mark_failed(&st.db, &id, me.tenant_id).await;
        return Err(err(
            502,
            format!(
                "M-Pesa STK request failed: {}",
                result["ResponseDescription"].as_str().unwrap_or_default()
            ),
        ));
    }
    sqlx::query(
        "UPDATE payment_intents SET provider_request_id = $1, updated_at = $2 WHERE id = $3 AND tenant_id = $4",
    )
    .bind(&checkout_id)
    .bind(ts(now))
    .bind(&id)
    .bind(me.tenant_id)
    .execute(&st.db)
    .await?;
    Ok(reply(
        202,
        json!({ "id": id, "provider": "mpesa", "status": "pending", "checkout_request_id": checkout_id, "message": result["ResponseDescription"] }),
    ))
}

pub async fn mpesa_callback(State(st): State<AppState>, Path(token): Path<String>, body: Bytes) -> ApiResult<Response> {
    let expected = &st.cfg.mpesa.callback_token;
    if expected.len() < 32 || !bool::from(token.as_bytes().ct_eq(expected.as_bytes())) {
        return Err(err(404, "not found"));
    }
    let payload: Value =
        serde_json::from_slice(&body[..body.len().min(1 << 20)]).map_err(|_| err(400, "invalid callback payload"))?;
    let cb = &payload["Body"]["stkCallback"];
    let checkout_id = cb["CheckoutRequestID"].as_str().unwrap_or_default().trim().to_string();
    if checkout_id.is_empty() {
        return Err(err(400, "missing checkout request ID"));
    }
    let result_code = cb["ResultCode"].as_i64().unwrap_or(-1);

    let (mut receipt, mut phone, mut paid) = (String::new(), String::new(), 0i64);
    for item in cb["CallbackMetadata"]["Item"].as_array().into_iter().flatten() {
        let value = metadata_string(&item["Value"]);
        match item["Name"].as_str().unwrap_or_default() {
            "MpesaReceiptNumber" => receipt = value,
            "Amount" => {
                if let Ok(a) = value.parse::<f64>() {
                    if valid_money(a) {
                        paid = to_cents(a);
                    }
                }
            }
            "PhoneNumber" => phone = normalize_kenyan_phone(&value),
            _ => {}
        }
    }

    let row: Option<(String, String, i64)> = sqlx::query_as(
        "SELECT status, COALESCE(phone, ''), amount_cents FROM payment_intents WHERE provider = 'mpesa' AND provider_request_id = $1",
    )
    .bind(&checkout_id)
    .fetch_optional(&st.db)
    .await?;
    let Some((status, stored_phone, expected_amount)) = row else {
        return mpesa_accepted();
    };
    if status != "pending" {
        return mpesa_accepted();
    }
    if result_code == 0 {
        if receipt.is_empty()
            || paid != expected_amount
            || phone.is_empty()
            || phone != normalize_kenyan_phone(&stored_phone)
        {
            return mpesa_accepted();
        }
        sqlx::query(
            "UPDATE payment_intents SET status = 'paid', provider_reference = $1, updated_at = $2
             WHERE provider = 'mpesa' AND provider_request_id = $3 AND status = 'pending' AND amount_cents = $4 AND phone = $5",
        )
        .bind(&receipt)
        .bind(now_ts())
        .bind(&checkout_id)
        .bind(expected_amount)
        .bind(&phone)
        .execute(&st.db)
        .await?;
    } else {
        sqlx::query("UPDATE payment_intents SET status = 'failed', updated_at = $1 WHERE provider = 'mpesa' AND provider_request_id = $2 AND status = 'pending'")
            .bind(now_ts())
            .bind(&checkout_id)
            .execute(&st.db)
            .await?;
    }
    mpesa_accepted()
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct CardIn {
    amount: f64,
    description: String,
}

pub async fn start_card_checkout(
    State(st): State<AppState>,
    Authed(me): Authed,
    pos_branch: Option<Extension<crate::pos_sso::PosBranch>>,
    Js(input): Js<CardIn>,
) -> ApiResult<Response> {
    let branch_id = pos_branch.map(|Extension(branch)| branch.0);
    let s = &st.cfg.stripe;
    if s.secret_key.is_empty() || s.success_url.is_empty() || s.cancel_url.is_empty() {
        return Err(err(
            503,
            "Card payments are not configured. Set Stripe secret and return URLs in the backend environment.",
        ));
    }
    let cents = to_cents(input.amount);
    if !valid_money(input.amount) || cents <= 0 {
        return Err(err(422, "amount must be greater than zero"));
    }
    let id = random_hex(16);
    let now = now_ts();
    sqlx::query("INSERT INTO payment_intents(id, tenant_id, branch_id, provider, amount_cents, status, created_at, updated_at) VALUES ($1, $2, $3, 'card', $4, 'pending', $5, $5)")
        .bind(&id)
        .bind(me.tenant_id)
        .bind(branch_id)
        .bind(cents)
        .bind(&now)
        .execute(&st.db)
        .await?;
    let name = if input.description.is_empty() {
        "Inventra checkout"
    } else {
        input.description.as_str()
    };
    let form = [
        ("mode", "payment".to_string()),
        ("success_url", format!("{}?payment_intent={id}", s.success_url)),
        ("cancel_url", s.cancel_url.clone()),
        ("client_reference_id", id.clone()),
        ("metadata[intent_id]", id.clone()),
        ("line_items[0][price_data][currency]", "kes".into()),
        ("line_items[0][price_data][unit_amount]", cents.to_string()),
        ("line_items[0][price_data][product_data][name]", name.to_string()),
        ("line_items[0][quantity]", "1".into()),
    ];
    let resp = st
        .http
        .post("https://api.stripe.com/v1/checkout/sessions")
        .basic_auth(&s.secret_key, Some(""))
        .form(&form)
        .send()
        .await
        .map_err(crate::error::ApiError::internal)?;
    let ok = resp.status().is_success();
    let result: Value = resp
        .json()
        .await
        .map_err(|_| err(502, "invalid card gateway response"))?;
    if !ok {
        return Err(err(
            502,
            format!(
                "card checkout failed: {}",
                result["error"]["message"].as_str().unwrap_or_default()
            ),
        ));
    }
    sqlx::query("UPDATE payment_intents SET provider_request_id = $1, checkout_url = $2, updated_at = $3 WHERE id = $4 AND tenant_id = $5")
        .bind(result["id"].as_str().unwrap_or_default())
        .bind(result["url"].as_str().unwrap_or_default())
        .bind(now_ts())
        .bind(&id)
        .bind(me.tenant_id)
        .execute(&st.db)
        .await?;
    Ok(reply(
        202,
        json!({ "id": id, "provider": "card", "status": "pending", "checkout_url": result["url"] }),
    ))
}

pub async fn stripe_webhook(State(st): State<AppState>, headers: HeaderMap, body: Bytes) -> ApiResult<Response> {
    let secret = &st.cfg.stripe.webhook_secret;
    if secret.is_empty() {
        return Err(err(503, "Stripe webhook is not configured"));
    }
    let raw = &body[..body.len().min(1 << 20)];
    let (mut timestamp, mut signature) = (String::new(), String::new());
    for part in headers
        .get("stripe-signature")
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default()
        .split(',')
    {
        match part.trim().split_once('=') {
            Some(("t", v)) => timestamp = v.to_string(),
            Some(("v1", v)) => signature = v.to_string(),
            _ => {}
        }
    }
    let sec: i64 = timestamp
        .parse()
        .map_err(|_| err(401, "invalid Stripe signature timestamp"))?;
    if (chrono::Utc::now().timestamp() - sec).abs() > 300 {
        return Err(err(401, "invalid Stripe signature timestamp"));
    }
    let mut mac = Hmac::<Sha256>::new_from_slice(secret.as_bytes()).map_err(crate::error::ApiError::internal)?;
    mac.update(timestamp.as_bytes());
    mac.update(b".");
    mac.update(raw);
    let sig = hex::decode(&signature).map_err(|_| err(401, "invalid Stripe signature"))?;
    mac.verify_slice(&sig)
        .map_err(|_| err(401, "invalid Stripe signature"))?;

    let event: Value = serde_json::from_slice(raw).map_err(|_| err(400, "invalid Stripe event"))?;
    let kind = event["type"].as_str().unwrap_or_default();
    let obj = &event["data"]["object"];
    let (obj_id, intent_id) = (
        obj["id"].as_str().unwrap_or_default(),
        obj["client_reference_id"].as_str().unwrap_or_default(),
    );

    if kind == "checkout.session.completed" && obj["payment_status"].as_str() == Some("paid") {
        let amount = obj["amount_total"].as_i64().unwrap_or(0);
        if obj["currency"].as_str() != Some("kes") || amount <= 0 {
            return Err(err(400, "Stripe checkout currency or amount is invalid"));
        }
        let n = sqlx::query(
            "UPDATE payment_intents SET status = 'paid', provider_reference = $1, updated_at = $2
             WHERE id = $3 AND provider = 'card' AND provider_request_id = $1 AND amount_cents = $4 AND status = 'pending'",
        )
        .bind(obj_id)
        .bind(now_ts())
        .bind(intent_id)
        .bind(amount)
        .execute(&st.db)
        .await?
        .rows_affected();
        if n == 0 {
            let status: Option<String> = sqlx::query_scalar(
                "SELECT status FROM payment_intents WHERE id = $1 AND provider = 'card' AND provider_request_id = $2 AND amount_cents = $3",
            )
            .bind(intent_id)
            .bind(obj_id)
            .bind(amount)
            .fetch_optional(&st.db)
            .await?;
            if status.as_deref() != Some("paid") {
                return Err(err(409, "Stripe payment does not match a pending payment intent"));
            }
        }
    }
    if matches!(
        kind,
        "checkout.session.expired" | "checkout.session.async_payment_failed"
    ) {
        sqlx::query("UPDATE payment_intents SET status = 'failed', updated_at = $1 WHERE id = $2 AND provider = 'card' AND provider_request_id = $3 AND status = 'pending'")
            .bind(now_ts())
            .bind(intent_id)
            .bind(obj_id)
            .execute(&st.db)
            .await?;
    }
    Ok(reply(200, json!({ "received": "true" })))
}

pub async fn get_payment_intent(
    State(st): State<AppState>,
    Authed(me): Authed,
    Path(id): Path<String>,
    pos_branch: Option<Extension<crate::pos_sso::PosBranch>>,
) -> ApiResult<Response> {
    let branch_id = pos_branch.map(|Extension(branch)| branch.0);
    let p: PaymentIntent = sqlx::query_as(
        "SELECT id, provider, amount_cents, status, provider_reference, checkout_url, created_at
         FROM payment_intents
         WHERE id = $1 AND tenant_id = $2
           AND ($3::BIGINT IS NULL OR branch_id IS NULL OR branch_id = $3)",
    )
    .bind(id)
    .bind(me.tenant_id)
    .bind(branch_id)
    .fetch_optional(&st.db)
    .await?
    .ok_or_else(|| err(404, "payment intent not found"))?;
    Ok(reply(200, p))
}

/// Binds a confirmed provider payment to exactly one sale. Manual references
/// (e.g. cash-office reconciliation) are accepted without a provider intent.
type PaymentIntentConsumptionRow = (String, String, i64, Option<i64>, Option<i64>);

pub async fn consume_payment_intent(
    c: &mut PgConnection,
    tenant: i64,
    branch_id: i64,
    sale_id: i64,
    method: &str,
    amount: i64,
    reference: Option<&str>,
) -> ApiResult<()> {
    let Some(id) = reference.and_then(|r| r.strip_prefix("INVENTRA-PAY:")) else {
        return Ok(());
    };
    let row: Option<PaymentIntentConsumptionRow> = sqlx::query_as(
        "SELECT provider, status, amount_cents, sale_id, branch_id
         FROM payment_intents WHERE id = $1 AND tenant_id = $2 FOR UPDATE",
    )
    .bind(id)
    .bind(tenant)
    .fetch_optional(&mut *c)
    .await?;
    let (provider, status, cents, existing, intent_branch) = row.ok_or_else(|| err(422, "payment intent does not exist"))?;
    if intent_branch.is_some_and(|bound_branch| bound_branch != branch_id) {
        return Err(err(409, "payment intent belongs to a different branch"));
    }
    let expected = if method == "card" { "card" } else { "mpesa" };
    if status != "paid" || provider != expected || cents != amount || existing.is_some() {
        return Err(err(
            409,
            "provider payment is not confirmed, does not match amount, or was already used",
        ));
    }
    let n = sqlx::query("UPDATE payment_intents SET sale_id = $1, updated_at = $2
         WHERE id = $3 AND tenant_id = $4 AND status = 'paid' AND sale_id IS NULL
           AND (branch_id IS NULL OR branch_id = $5)")
        .bind(sale_id)
        .bind(now_ts())
        .bind(id)
        .bind(tenant)
        .bind(branch_id)
        .execute(&mut *c)
        .await?
        .rows_affected();
    if n != 1 {
        return Err(err(409, "payment intent has already been used"));
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn kenyan_phone_normalisation() {
        assert_eq!(normalize_kenyan_phone("0712 345 678"), "254712345678");
        assert_eq!(normalize_kenyan_phone("+254112345678"), "254112345678");
        assert_eq!(normalize_kenyan_phone("254712345678"), "254712345678");
        assert_eq!(normalize_kenyan_phone("0212345678"), "");
        assert_eq!(normalize_kenyan_phone("12345"), "");
    }
}
