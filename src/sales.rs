//! Sales, POS checkout, cashier shifts, returns, tax policy and the POS catalog snapshot.

use crate::args;
use crate::auth::{Authed, Identity};
use crate::catalog::{active_branch, active_product, Branch, Product, PRODUCT_COLS};
use crate::customers::get_customer;
use crate::error::{err, ApiResult};
use crate::payments::consume_payment_intent;
use crate::state::AppState;
use crate::stock::{change_stock, StockOut, STOCK_OUT_COLS};
use crate::util::*;
use axum::extract::{Extension, Path, State};
use axum::http::HeaderMap;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use sqlx::{FromRow, PgConnection, PgPool};
use std::collections::HashMap;

use axum::response::Response;

// ================================================================ Types

#[derive(Serialize, FromRow)]
pub struct SaleItem {
    pub id: i64,
    #[serde(skip)]
    pub sale_id: i64,
    pub product_id: i64,
    pub quantity: i64,
    /// Price snapshot at the time of sale.
    #[serde(rename = "unit_price", serialize_with = "ser_money")]
    pub unit_price_cents: i64,
    /// Cost snapshot, used for profit reporting.
    #[serde(rename = "unit_cost", serialize_with = "ser_money")]
    pub unit_cost_cents: i64,
}

#[derive(Serialize, FromRow)]
pub struct SalePayment {
    #[serde(skip)]
    pub sale_id: i64,
    pub method: String,
    #[serde(rename = "amount", serialize_with = "ser_money")]
    pub amount_cents: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub reference: Option<String>,
}

#[derive(Serialize, FromRow)]
pub struct Sale {
    #[serde(rename = "subtotal", serialize_with = "ser_money")]
    pub subtotal_cents: i64,
    #[serde(rename = "discount", serialize_with = "ser_money")]
    pub discount_cents: i64,
    #[serde(rename = "tax", serialize_with = "ser_money")]
    pub tax_cents: i64,
    pub id: i64,
    pub branch_id: i64,
    pub customer: Option<String>,
    pub customer_id: Option<i64>,
    pub status: String,
    #[serde(rename = "total", serialize_with = "ser_money")]
    pub total_cents: i64,
    pub created_at: String,
    #[sqlx(skip)]
    pub items: Vec<SaleItem>,
    #[sqlx(skip)]
    pub payments: Vec<SalePayment>,
}

pub const SALE_COLS: &str =
    "id, branch_id, customer, customer_id, status, subtotal_cents, discount_cents, tax_cents, total_cents, created_at";

/// Attaches line items and payments to the given sales (two queries in total).
pub async fn attach_details(c: &mut PgConnection, tenant: i64, sales: &mut [Sale]) -> ApiResult<()> {
    if sales.is_empty() {
        return Ok(());
    }
    let ids: Vec<i64> = sales.iter().map(|s| s.id).collect();
    let index: HashMap<i64, usize> = ids.iter().enumerate().map(|(i, id)| (*id, i)).collect();
    let items: Vec<SaleItem> = sqlx::query_as(
        "SELECT id, sale_id, product_id, quantity, unit_price_cents, unit_cost_cents
         FROM sale_items WHERE tenant_id = $1 AND sale_id = ANY($2) ORDER BY id",
    )
    .bind(tenant)
    .bind(&ids)
    .fetch_all(&mut *c)
    .await?;
    for item in items {
        sales[index[&item.sale_id]].items.push(item);
    }
    let payments: Vec<SalePayment> = sqlx::query_as(
        "SELECT sale_id, method, amount_cents, reference FROM sale_payments
         WHERE tenant_id = $1 AND sale_id = ANY($2) ORDER BY id",
    )
    .bind(tenant)
    .bind(&ids)
    .fetch_all(&mut *c)
    .await?;
    for payment in payments {
        sales[index[&payment.sale_id]].payments.push(payment);
    }
    Ok(())
}

pub async fn get_sale(c: &mut PgConnection, id: i64, tenant: i64) -> ApiResult<Sale> {
    let sale: Sale = sqlx::query_as(&format!(
        "SELECT {SALE_COLS} FROM sales WHERE id = $1 AND tenant_id = $2"
    ))
    .bind(id)
    .bind(tenant)
    .fetch_optional(&mut *c)
    .await?
    .ok_or_else(|| err(404, format!("sale {id} not found")))?;
    let mut one = [sale];
    attach_details(c, tenant, &mut one).await?;
    let [sale] = one;
    Ok(sale)
}

pub async fn get_sale_db(db: &PgPool, id: i64, tenant: i64) -> ApiResult<Sale> {
    let mut c = db.acquire().await?;
    get_sale(&mut c, id, tenant).await
}

/// Loads a page of sales (with details) for a prepared query.
pub async fn load_sales(db: &PgPool, tenant: i64, q: Q) -> ApiResult<Vec<Sale>> {
    let mut sales: Vec<Sale> = q.all(db).await?;
    let mut c = db.acquire().await?;
    attach_details(&mut c, tenant, &mut sales).await?;
    Ok(sales)
}

// ================================================================ Checkout

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct SaleLineIn {
    product_id: i64,
    quantity: i64,
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct SalePaymentIn {
    method: String,
    amount: f64,
    reference: Option<String>,
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct SaleIn {
    branch_id: i64,
    customer: Option<String>,
    customer_id: Option<i64>,
    items: Option<Vec<SaleLineIn>>,
    payments: Option<Vec<SalePaymentIn>>,
    shift_id: i64,
    discount_cents: i64,
}

fn json_str(v: &Option<String>) -> String {
    serde_json::to_string(v).unwrap_or_else(|_| "null".into())
}

/// Fingerprint binding an idempotency key to one exact checkout request. The byte layout
/// matches the previous implementation so keys created before the migration stay valid.
fn request_hash(i: &SaleIn) -> String {
    let items = match &i.items {
        None => "null".to_string(),
        Some(v) => format!(
            "[{}]",
            v.iter()
                .map(|l| format!(r#"{{"product_id":{},"quantity":{}}}"#, l.product_id, l.quantity))
                .collect::<Vec<_>>()
                .join(",")
        ),
    };
    let payments = match &i.payments {
        None => "null".to_string(),
        Some(v) => format!(
            "[{}]",
            v.iter()
                .map(|p| format!(
                    r#"{{"method":{},"amount":{},"reference":{}}}"#,
                    serde_json::to_string(&p.method).unwrap_or_default(),
                    p.amount,
                    json_str(&p.reference)
                ))
                .collect::<Vec<_>>()
                .join(",")
        ),
    };
    let customer_id = i.customer_id.map_or("null".to_string(), |v| v.to_string());
    let body = format!(
        r#"{{"branch_id":{},"customer":{},"customer_id":{},"items":{},"payments":{},"shift_id":{},"discount_cents":{}}}"#,
        i.branch_id,
        json_str(&i.customer),
        customer_id,
        items,
        payments,
        i.shift_id,
        i.discount_cents
    );
    hex::encode(Sha256::digest(body.as_bytes()))
}

async fn idempotent_sale(db: &PgPool, tenant: i64, key: &str, hash: &str) -> ApiResult<Option<Sale>> {
    let row: Option<(i64, String)> = sqlx::query_as(
        "SELECT sale_id, request_hash FROM sale_idempotency WHERE tenant_id = $1 AND idempotency_key = $2",
    )
    .bind(tenant)
    .bind(key)
    .fetch_optional(db)
    .await?;
    let Some((sale_id, stored)) = row else { return Ok(None) };
    if !stored.is_empty() && stored != hash {
        return Err(err(409, "Idempotency-Key was already used for a different checkout"));
    }
    Ok(Some(get_sale_db(db, sale_id, tenant).await?))
}

struct Tender {
    method: String,
    cents: i64,
    reference: Option<String>,
}

async fn create_sale_tx(st: &AppState, me: &Identity, input: &SaleIn, key: &str, hash: &str) -> ApiResult<i64> {
    let tenant = me.tenant_id;
    let items = input.items.as_deref().unwrap_or_default();

    // Merge duplicate product lines, preserving first-seen order.
    let mut qty: HashMap<i64, i64> = HashMap::new();
    let mut order = Vec::new();
    for it in items {
        if it.quantity <= 0 {
            return Err(err(422, "item quantity must be > 0"));
        }
        let slot = qty.entry(it.product_id).or_insert_with(|| {
            order.push(it.product_id);
            0
        });
        *slot = slot
            .checked_add(it.quantity)
            .ok_or_else(|| err(422, "combined item quantity is too large"))?;
    }

    // Everything happens in one transaction: if any line lacks stock, nothing is saved.
    let mut tx = st.db.begin().await?;
    active_branch(&mut *tx, input.branch_id, tenant).await?;

    let mut customer = input.customer.clone();
    let mut customer_id: Option<i64> = None;
    if let Some(cid) = input.customer_id {
        if cid < 1 {
            return Err(err(422, "customer_id must be positive"));
        }
        let c = get_customer(&mut *tx, cid, tenant).await?;
        if !c.is_active {
            return Err(err(409, "customer is inactive"));
        }
        customer = Some(c.name);
        customer_id = Some(cid);
    }
    let sale_id: i64 = sqlx::query_scalar(
        "INSERT INTO sales(branch_id, customer, customer_id, created_at, tenant_id) VALUES ($1, $2, $3, $4, $5) RETURNING id",
    )
    .bind(input.branch_id)
    .bind(&customer)
    .bind(customer_id)
    .bind(now_ts())
    .bind(tenant)
    .fetch_one(&mut *tx)
    .await?;

    let mut subtotal: i64 = 0;
    for pid in &order {
        let n = qty[pid];
        let p = active_product(&mut *tx, *pid, tenant).await?;
        sqlx::query(
            "INSERT INTO sale_items(sale_id, product_id, quantity, unit_price_cents, unit_cost_cents, tenant_id)
             VALUES ($1, $2, $3, $4, $5, $6)",
        )
        .bind(sale_id)
        .bind(pid)
        .bind(n)
        .bind(p.unit_price_cents)
        .bind(p.cost_price_cents)
        .bind(tenant)
        .execute(&mut *tx)
        .await?;
        change_stock(
            &mut tx,
            tenant,
            input.branch_id,
            *pid,
            -n,
            "sale",
            &format!("SALE-{sale_id}"),
            None,
        )
        .await?;
        let line = n
            .checked_mul(p.unit_price_cents)
            .ok_or_else(|| err(422, "sale total is too large"))?;
        subtotal = subtotal
            .checked_add(line)
            .ok_or_else(|| err(422, "sale subtotal is too large"))?;
    }

    if input.discount_cents < 0 || input.discount_cents > subtotal {
        return Err(err(422, "discount_cents must be between zero and the sale subtotal"));
    }
    let rate_bps = tenant_tax_rate_bps(&mut *tx, tenant).await?;
    let taxable = subtotal - input.discount_cents;
    if rate_bps > 0 && taxable > (i64::MAX - 5000) / rate_bps {
        return Err(err(422, "sale tax is too large"));
    }
    let tax = (taxable * rate_bps + 5000) / 10_000;
    let total = taxable
        .checked_add(tax)
        .ok_or_else(|| err(422, "sale total is too large"))?;
    sqlx::query("UPDATE sales SET subtotal_cents = $1, discount_cents = $2, tax_cents = $3, total_cents = $4 WHERE id = $5 AND tenant_id = $6")
        .bind(subtotal)
        .bind(input.discount_cents)
        .bind(tax)
        .bind(total)
        .bind(sale_id)
        .bind(tenant)
        .execute(&mut *tx)
        .await?;

    let tenders: Vec<Tender> = match &input.payments {
        Some(list) if !list.is_empty() => list
            .iter()
            .map(|p| Tender {
                method: p.method.trim().to_lowercase(),
                cents: to_cents(p.amount),
                reference: p.reference.clone(),
            })
            .collect(),
        _ => vec![Tender {
            method: "cash".into(),
            cents: total,
            reference: None,
        }],
    };
    if let Some(list) = &input.payments {
        for p in list {
            if !valid_money(p.amount) || to_cents(p.amount) <= 0 {
                return Err(err(422, "payment amount must be greater than zero"));
            }
        }
    }
    let mut paid: i64 = 0;
    for t in &tenders {
        if !matches!(t.method.as_str(), "cash" | "mpesa" | "card") {
            return Err(err(422, "payment method must be cash, mpesa or card"));
        }
        if t.reference.as_ref().is_some_and(|r| r.trim().len() > 120) {
            return Err(err(422, "payment reference must be at most 120 characters"));
        }
        paid = paid
            .checked_add(t.cents)
            .ok_or_else(|| err(422, "payment total is too large"))?;
    }
    if paid != total {
        return Err(err(422, "payment amounts must add up exactly to the sale total"));
    }

    let mut shift: Option<i64> = None;
    if input.shift_id > 0 {
        let open = sqlx::query(
            "SELECT 1 FROM cashier_shifts WHERE id = $1 AND tenant_id = $2 AND branch_id = $3 AND user_id = $4 AND status = 'open' FOR UPDATE",
        )
        .bind(input.shift_id)
        .bind(tenant)
        .bind(input.branch_id)
        .bind(me.user_id)
        .fetch_optional(&mut *tx)
        .await?;
        if open.is_none() {
            return Err(err(409, "cashier shift is not open for this branch and user"));
        }
        shift = Some(input.shift_id);
    }
    for t in &tenders {
        consume_payment_intent(&mut tx, tenant, input.branch_id, sale_id, &t.method, t.cents, t.reference.as_deref()).await?;
        sqlx::query(
            "INSERT INTO sale_payments(tenant_id, sale_id, cashier_shift_id, method, amount_cents, reference, created_at)
             VALUES ($1, $2, $3, $4, $5, $6, $7)",
        )
        .bind(tenant)
        .bind(sale_id)
        .bind(shift)
        .bind(&t.method)
        .bind(t.cents)
        .bind(&t.reference)
        .bind(now_ts())
        .execute(&mut *tx)
        .await?;
    }
    if !key.is_empty() {
        sqlx::query("INSERT INTO sale_idempotency(tenant_id, idempotency_key, sale_id, request_hash, created_at) VALUES ($1, $2, $3, $4, $5)")
            .bind(tenant)
            .bind(key)
            .bind(sale_id)
            .bind(hash)
            .bind(now_ts())
            .execute(&mut *tx)
            .await?;
    }
    tx.commit().await?;
    Ok(sale_id)
}

pub async fn create_sale(
    State(st): State<AppState>,
    Authed(me): Authed,
    headers: HeaderMap,
    Js(input): Js<SaleIn>,
) -> ApiResult<Response> {
    let key = headers
        .get("idempotency-key")
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .unwrap_or_default()
        .to_string();
    if key.len() > 128 {
        return Err(err(422, "Idempotency-Key must be at most 128 characters"));
    }
    let hash = request_hash(&input);
    if !key.is_empty() {
        if let Some(existing) = idempotent_sale(&st.db, me.tenant_id, &key, &hash).await? {
            return Ok(reply(200, existing));
        }
    }
    if input.items.as_deref().unwrap_or_default().is_empty() {
        return Err(err(422, "items must contain at least one line"));
    }
    match create_sale_tx(&st, &me, &input, &key, &hash).await {
        Ok(sale_id) => Ok(reply(201, get_sale_db(&st.db, sale_id, me.tenant_id).await?)),
        Err(e) => {
            // A concurrent retry may have committed this key first: return that sale instead.
            if !key.is_empty() {
                if let Some(existing) = idempotent_sale(&st.db, me.tenant_id, &key, &hash).await? {
                    return Ok(reply(200, existing));
                }
            }
            Err(e)
        }
    }
}


/// POS-only checkout. Branch context is taken from the validated scoped token,
/// not from browser input. All stock, pricing, tax and sale writes remain here.
pub async fn pos_create_sale(
    State(st): State<AppState>,
    Authed(me): Authed,
    Extension(branch): Extension<crate::pos_sso::PosBranch>,
    headers: HeaderMap,
    Js(mut input): Js<SaleIn>,
) -> ApiResult<Response> {
    input.branch_id = branch.0;
    if input.discount_cents > 0 && !matches!(me.role.as_str(), "owner" | "manager") {
        return Err(err(403, "only a business owner or manager can apply a POS discount"));
    }
    if let Some(payments) = input.payments.as_ref() {
        for payment in payments {
            let method = payment.method.trim().to_lowercase();
            if !matches!(method.as_str(), "cash" | "mpesa" | "card") {
                return Err(err(422, "POS SSO accepts cash, M-Pesa or card payments"));
            }
            if matches!(method.as_str(), "mpesa" | "card")
                && !payment.reference.as_deref().unwrap_or("").starts_with("INVENTRA-PAY:")
            {
                return Err(err(422, "electronic checkout requires a confirmed Inventra payment intent"));
            }
            if method == "cash" && payment.reference.is_some() {
                return Err(err(422, "cash payments cannot include a provider payment reference"));
            }
        }
    }
    let key = headers.get("idempotency-key")
        .and_then(|v| v.to_str().ok()).map(str::trim).unwrap_or_default().to_string();
    if key.len() > 128 {
        return Err(err(422, "Idempotency-Key must be at most 128 characters"));
    }
    if input.items.as_deref().unwrap_or_default().is_empty() {
        return Err(err(422, "items must contain at least one line"));
    }
    let hash = request_hash(&input);
    if !key.is_empty() {
        if let Some(existing) = idempotent_sale(&st.db, me.tenant_id, &key, &hash).await? {
            if existing.branch_id != branch.0 {
                return Err(err(404, "sale not found"));
            }
            return Ok(reply(200, existing));
        }
    }
    match create_sale_tx(&st, &me, &input, &key, &hash).await {
        Ok(sale_id) => Ok(reply(201, get_sale_db(&st.db, sale_id, me.tenant_id).await?)),
        Err(e) => {
            if !key.is_empty() {
                if let Some(existing) = idempotent_sale(&st.db, me.tenant_id, &key, &hash).await? {
                    if existing.branch_id == branch.0 {
                        return Ok(reply(200, existing));
                    }
                }
            }
            Err(e)
        }
    }
}

pub async fn sale_by_idempotency_key(
    State(st): State<AppState>,
    Authed(me): Authed,
    Path(key): Path<String>,
) -> ApiResult<Response> {
    let key = key.trim();
    if key.is_empty() || key.len() > 128 {
        return Err(err(422, "idempotency key must be between 1 and 128 characters"));
    }
    let sale_id: i64 =
        sqlx::query_scalar("SELECT sale_id FROM sale_idempotency WHERE tenant_id = $1 AND idempotency_key = $2")
            .bind(me.tenant_id)
            .bind(key)
            .fetch_optional(&st.db)
            .await?
            .ok_or_else(|| err(404, "no sale found for this idempotency key"))?;
    Ok(reply(200, get_sale_db(&st.db, sale_id, me.tenant_id).await?))
}

/// Lists only the current POS credential's branch sales for the checkout-side history panel.
pub async fn pos_list_sales(
    State(st): State<AppState>,
    Authed(me): Authed,
    Extension(branch): Extension<crate::pos_sso::PosBranch>,
) -> ApiResult<Response> {
    if !matches!(me.role.as_str(), "owner" | "manager") {
        return Err(err(403, "only a business owner or manager can view branch sales history"));
    }
    let mut rows: Vec<Sale> = sqlx::query_as(&format!(
        "SELECT {SALE_COLS} FROM sales
         WHERE tenant_id = $1 AND branch_id = $2
         ORDER BY id DESC LIMIT 50"
    ))
    .bind(me.tenant_id)
    .bind(branch.0)
    .fetch_all(&st.db)
    .await?;
    let mut conn = st.db.acquire().await?;
    attach_details(&mut conn, me.tenant_id, &mut rows).await?;
    Ok(reply(200, rows))
}

pub async fn list_sales(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let branch_id = p.id("branch_id");
    let status = p.enum_("status", "", &["completed", "voided"]);
    let (lo, hi) = p.date_range();
    let (limit, offset) = p.page(50, 500);
    p.check()?;
    let mut wh = Where::default();
    wh.add("tenant_id = ?", args![me.tenant_id]);
    wh.opt_id("branch_id", branch_id);
    if !status.is_empty() {
        wh.add("status = ?", args![status]);
    }
    wh.add("created_at >= ? AND created_at < ?", args![lo, hi]);
    let mut q = Q::new(&format!("SELECT {SALE_COLS} FROM sales"));
    q.filter(&wh)
        .push(" ORDER BY id DESC LIMIT ? OFFSET ?", args![limit, offset]);
    Ok(reply(200, load_sales(&st.db, me.tenant_id, q).await?))
}

pub async fn get_sale_h(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    Ok(reply(200, get_sale_db(&st.db, id, me.tenant_id).await?))
}

async fn lock_sale(c: &mut PgConnection, sale_id: i64, tenant: i64) -> ApiResult<()> {
    let found = sqlx::query("SELECT id FROM sales WHERE id = $1 AND tenant_id = $2 FOR UPDATE")
        .bind(sale_id)
        .bind(tenant)
        .fetch_optional(&mut *c)
        .await?;
    found.map(|_| ()).ok_or_else(|| err(404, "sale not found"))
}

/// POS voids are branch-bound and retain Inventra's owner/manager restriction.
pub async fn pos_void_sale(
    State(st): State<AppState>,
    Authed(me): Authed,
    Extension(branch): Extension<crate::pos_sso::PosBranch>,
    Id(id): Id,
) -> ApiResult<Response> {
    if !matches!(me.role.as_str(), "owner" | "manager") {
        return Err(err(403, "your business role cannot void POS sales"));
    }
    let sale = get_sale_db(&st.db, id, me.tenant_id).await?;
    if sale.branch_id != branch.0 {
        return Err(err(404, "sale not found"));
    }
    void_sale(State(st), Authed(me), Id(id)).await
}

/// Cancels a sale and returns its items to the selling branch's stock.
pub async fn void_sale(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    let tenant = me.tenant_id;
    let mut tx = st.db.begin().await?;
    lock_sale(&mut tx, id, tenant).await?;
    let sale = get_sale(&mut tx, id, tenant).await?;
    let returns: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM sale_returns WHERE tenant_id = $1 AND sale_id = $2")
        .bind(tenant)
        .bind(id)
        .fetch_one(&mut *tx)
        .await?;
    if returns > 0 {
        return Err(err(
            409,
            "a sale with recorded returns cannot be voided; return the remaining items separately",
        ));
    }
    // The status guard makes a double-void impossible even under concurrency.
    let n = sqlx::query("UPDATE sales SET status = 'voided' WHERE id = $1 AND tenant_id = $2 AND status = 'completed'")
        .bind(id)
        .bind(tenant)
        .execute(&mut *tx)
        .await?
        .rows_affected();
    if n == 0 {
        return Err(err(409, format!("sale {id} is already voided")));
    }
    for it in &sale.items {
        change_stock(
            &mut tx,
            tenant,
            sale.branch_id,
            it.product_id,
            it.quantity,
            "void",
            &format!("SALE-{id}"),
            None,
        )
        .await?;
    }
    tx.commit().await?;
    Ok(reply(200, get_sale_db(&st.db, id, tenant).await?))
}

// ================================================================ Tax policy

pub async fn tenant_tax_rate_bps(ex: impl sqlx::PgExecutor<'_>, tenant: i64) -> ApiResult<i64> {
    let rate: Option<i64> = sqlx::query_scalar("SELECT tax_rate_bps FROM tenant_tax_settings WHERE tenant_id = $1")
        .bind(tenant)
        .fetch_optional(ex)
        .await?;
    Ok(rate.unwrap_or(0))
}

#[derive(Serialize, Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct TaxSettings {
    tax_rate_bps: i64,
}

pub async fn get_tax_settings(State(st): State<AppState>, Authed(me): Authed) -> ApiResult<Response> {
    Ok(reply(
        200,
        TaxSettings {
            tax_rate_bps: tenant_tax_rate_bps(&st.db, me.tenant_id).await?,
        },
    ))
}

/// Owner/manager only. The POS never supplies a tax rate; the server applies this policy.
pub async fn update_tax_settings(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(input): Js<TaxSettings>,
) -> ApiResult<Response> {
    if !(0..=100_000).contains(&input.tax_rate_bps) {
        return Err(err(422, "tax_rate_bps must be between 0 and 100000"));
    }
    sqlx::query(
        "INSERT INTO tenant_tax_settings(tenant_id, tax_rate_bps, updated_at) VALUES ($1, $2, $3)
         ON CONFLICT (tenant_id) DO UPDATE SET tax_rate_bps = EXCLUDED.tax_rate_bps, updated_at = EXCLUDED.updated_at",
    )
    .bind(me.tenant_id)
    .bind(input.tax_rate_bps)
    .bind(now_ts())
    .execute(&st.db)
    .await?;
    Ok(reply(200, input))
}

// ================================================================ POS catalog snapshot

#[derive(Serialize)]
struct CatalogSnapshot {
    branch: Branch,
    products: Vec<Product>,
    stock: Vec<StockOut>,
}

/// Tenant-scoped, read-only view of one active branch for external POS clients.
pub async fn pos_catalog_snapshot(
    State(st): State<AppState>,
    Authed(me): Authed,
    Extension(pos_branch): Extension<crate::pos_sso::PosBranch>,
    mut p: Params,
) -> ApiResult<Response> {
    // The branch comes from the server-validated POS credential, never from
    // a query parameter supplied by the browser.
    let branch_id = pos_branch.0;
    let (limit, offset) = p.page(500, 500);
    p.check()?;
    let branch = active_branch(&st.db, branch_id, me.tenant_id).await?;
    let products: Vec<Product> = sqlx::query_as(&format!(
        "SELECT {PRODUCT_COLS} FROM products WHERE tenant_id = $1 AND is_active = 1 ORDER BY name, id LIMIT $2 OFFSET $3"
    ))
    .bind(me.tenant_id)
    .bind(limit)
    .bind(offset)
    .fetch_all(&st.db)
    .await?;
    let stock: Vec<StockOut> = sqlx::query_as(&format!(
        "SELECT {STOCK_OUT_COLS} FROM stock s JOIN products p ON p.id = s.product_id
         WHERE s.tenant_id = $1 AND p.tenant_id = $1 AND s.branch_id = $2 AND p.is_active = 1
         ORDER BY p.name, p.id LIMIT $3 OFFSET $4"
    ))
    .bind(me.tenant_id)
    .bind(branch_id)
    .bind(limit)
    .bind(offset)
    .fetch_all(&st.db)
    .await?;
    Ok(reply(
        200,
        CatalogSnapshot {
            branch,
            products,
            stock,
        },
    ))
}

// ================================================================ Cashier shifts

#[derive(FromRow)]
struct ShiftRow {
    id: i64,
    branch_id: i64,
    user_id: i64,
    status: String,
    opening_float_cents: i64,
    closing_count_cents: Option<i64>,
    opened_at: String,
    closed_at: Option<String>,
}

#[derive(Serialize)]
pub struct CashierShift {
    id: i64,
    branch_id: i64,
    user_id: i64,
    status: String,
    opening_float: f64,
    #[serde(skip_serializing_if = "Option::is_none")]
    closing_count: Option<f64>,
    cash_sales: f64,
    mpesa_sales: f64,
    card_sales: f64,
    expected_cash: f64,
    #[serde(rename = "cash_difference", skip_serializing_if = "Option::is_none")]
    difference: Option<f64>,
    opened_at: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    closed_at: Option<String>,
}

const SHIFT_COLS: &str =
    "id, branch_id, user_id, status, opening_float_cents, closing_count_cents, opened_at, closed_at";

async fn load_shift(db: &PgPool, tenant: i64, where_sql: &str, extra: Vec<Arg>) -> ApiResult<Option<CashierShift>> {
    let mut q = Q::new(&format!("SELECT {SHIFT_COLS} FROM cashier_shifts WHERE tenant_id = ?"));
    q.tap_args(args![tenant]);
    q.push(where_sql, extra);
    let Some(row) = q.opt::<ShiftRow, _>(db).await? else {
        return Ok(None);
    };

    let (cash, mpesa, card): (i64, i64, i64) = sqlx::query_as(
        "SELECT COALESCE(SUM(CASE WHEN p.method = 'cash' THEN p.amount_cents ELSE 0 END), 0)::BIGINT,
                COALESCE(SUM(CASE WHEN p.method = 'mpesa' THEN p.amount_cents ELSE 0 END), 0)::BIGINT,
                COALESCE(SUM(CASE WHEN p.method = 'card' THEN p.amount_cents ELSE 0 END), 0)::BIGINT
         FROM sale_payments p JOIN sales s ON s.id = p.sale_id AND s.tenant_id = p.tenant_id
         WHERE p.tenant_id = $1 AND p.cashier_shift_id = $2 AND s.status = 'completed'",
    )
    .bind(tenant)
    .bind(row.id)
    .fetch_one(db)
    .await?;
    let expected = row.opening_float_cents + cash;
    Ok(Some(CashierShift {
        id: row.id,
        branch_id: row.branch_id,
        user_id: row.user_id,
        status: row.status,
        opening_float: money(row.opening_float_cents),
        closing_count: row.closing_count_cents.map(money),
        cash_sales: money(cash),
        mpesa_sales: money(mpesa),
        card_sales: money(card),
        expected_cash: money(expected),
        difference: row.closing_count_cents.map(|c| money(c - expected)),
        opened_at: row.opened_at,
        closed_at: row.closed_at,
    }))
}

fn cashier(me: &Identity) -> ApiResult<i64> {
    if me.user_id <= 0 {
        return Err(err(401, "a signed-in cashier account is required"));
    }
    Ok(me.user_id)
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct OpenShiftIn {
    branch_id: i64,
    opening_float: f64,
}

pub async fn open_cashier_shift(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(input): Js<OpenShiftIn>,
) -> ApiResult<Response> {
    if input.branch_id <= 0 || !valid_money(input.opening_float) {
        return Err(err(422, "branch_id and a non-negative opening_float are required"));
    }
    let user = cashier(&me)?;
    let tenant = me.tenant_id;
    let already = || err(409, "you already have an open cashier shift");

    let mut tx = st.db.begin().await?;
    active_branch(&mut *tx, input.branch_id, tenant).await?;
    let existing =
        sqlx::query("SELECT id FROM cashier_shifts WHERE tenant_id = $1 AND user_id = $2 AND status = 'open' LIMIT 1")
            .bind(tenant)
            .bind(user)
            .fetch_optional(&mut *tx)
            .await?;
    if existing.is_some() {
        return Err(already());
    }
    // The partial unique index is the final authority when two devices race;
    // the losing insert becomes a stable 409.
    let inserted = sqlx::query_scalar::<_, i64>(
        "INSERT INTO cashier_shifts(tenant_id, branch_id, user_id, status, opening_float_cents, opened_at)
         VALUES ($1, $2, $3, 'open', $4, $5) RETURNING id",
    )
    .bind(tenant)
    .bind(input.branch_id)
    .bind(user)
    .bind(to_cents(input.opening_float))
    .bind(now_ts())
    .fetch_one(&mut *tx)
    .await;
    let id = match inserted {
        Ok(id) => id,
        Err(e) if crate::error::is_unique_violation(&e) => return Err(already()),
        Err(e) => return Err(e.into()),
    };
    tx.commit().await?;
    let shift = load_shift(&st.db, tenant, " AND id = ?", args![id]).await?;
    Ok(reply(201, shift))
}

pub async fn current_cashier_shift(State(st): State<AppState>, Authed(me): Authed) -> ApiResult<Response> {
    let user = cashier(&me)?;
    let shift = load_shift(
        &st.db,
        me.tenant_id,
        " AND user_id = ? AND status = 'open' ORDER BY id DESC LIMIT 1",
        args![user],
    )
    .await?;
    Ok(reply(200, serde_json::json!({ "shift": shift })))
}

pub async fn cashier_shift_report(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    let tenant = me.tenant_id;
    let shift = if matches!(me.role.as_str(), "owner" | "manager") {
        load_shift(&st.db, tenant, " AND id = ?", args![id]).await?
    } else {
        load_shift(&st.db, tenant, " AND id = ? AND user_id = ?", args![id, me.user_id]).await?
    }
    .ok_or_else(|| err(404, "cashier shift not found"))?;
    let q = Q::new(&format!(
        "SELECT {SALE_COLS} FROM sales s WHERE s.tenant_id = ? AND EXISTS
           (SELECT 1 FROM sale_payments p WHERE p.tenant_id = s.tenant_id AND p.sale_id = s.id AND p.cashier_shift_id = ?)
         ORDER BY s.id DESC"
    ))
    .tap(args![tenant, id]);
    let sales = load_sales(&st.db, tenant, q).await?;
    Ok(reply(
        200,
        serde_json::json!({ "shift": shift, "transaction_count": sales.len(), "sales": sales }),
    ))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct CloseShiftIn {
    closing_count: f64,
}

pub async fn close_cashier_shift(
    State(st): State<AppState>,
    Authed(me): Authed,
    Id(id): Id,
    Js(input): Js<CloseShiftIn>,
) -> ApiResult<Response> {
    if !valid_money(input.closing_count) {
        return Err(err(422, "closing_count must be non-negative"));
    }
    let n = sqlx::query(
        "UPDATE cashier_shifts SET status = 'closed', closing_count_cents = $1, closed_at = $2
         WHERE id = $3 AND tenant_id = $4 AND user_id = $5 AND status = 'open'",
    )
    .bind(to_cents(input.closing_count))
    .bind(now_ts())
    .bind(id)
    .bind(me.tenant_id)
    .bind(me.user_id)
    .execute(&st.db)
    .await?
    .rows_affected();
    if n == 0 {
        return Err(err(409, "open cashier shift not found"));
    }
    let shift = load_shift(&st.db, me.tenant_id, " AND id = ?", args![id]).await?;
    Ok(reply(200, shift))
}

// ================================================================ Returns

#[derive(Serialize, FromRow)]
struct ReturnItem {
    id: i64,
    sale_item_id: i64,
    product_id: i64,
    product_name: String,
    sku: String,
    quantity: i64,
    #[serde(rename = "unit_price", serialize_with = "ser_money")]
    unit_price_cents: i64,
    #[serde(rename = "unit_cost", serialize_with = "ser_money")]
    unit_cost_cents: i64,
}

#[derive(Serialize, FromRow)]
pub struct SaleReturn {
    id: i64,
    sale_id: i64,
    branch_id: i64,
    return_number: String,
    reason: String,
    refund_method: String,
    #[serde(rename = "refund_amount", serialize_with = "ser_money")]
    refund_cents: i64,
    #[serde(rename = "restocked")]
    restock: bool,
    created_at: String,
    #[sqlx(skip)]
    items: Vec<ReturnItem>,
}

async fn load_return(db: &PgPool, id: i64, tenant: i64) -> ApiResult<SaleReturn> {
    let mut v: SaleReturn = sqlx::query_as(
        "SELECT id, sale_id, branch_id, return_number, reason, refund_method, refund_cents, (restock = 1) AS restock, created_at
         FROM sale_returns WHERE id = $1 AND tenant_id = $2",
    )
    .bind(id)
    .bind(tenant)
    .fetch_optional(db)
    .await?
    .ok_or_else(|| err(404, "sale return not found"))?;
    v.items = sqlx::query_as(
        "SELECT ri.id, ri.sale_item_id, ri.product_id, p.name AS product_name, p.sku, ri.quantity,
                ri.unit_price_cents, ri.unit_cost_cents
         FROM sale_return_items ri JOIN products p ON p.id = ri.product_id AND p.tenant_id = ri.tenant_id
         WHERE ri.tenant_id = $1 AND ri.return_id = $2 ORDER BY ri.id",
    )
    .bind(tenant)
    .bind(id)
    .fetch_all(db)
    .await?;
    Ok(v)
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
struct ReturnLineIn {
    sale_item_id: i64,
    quantity: i64,
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct ReturnIn {
    reason: String,
    refund_method: String,
    restock: Option<bool>,
    items: Vec<ReturnLineIn>,
}


/// POS returns are restricted to the credential's branch and manager roles.
pub async fn pos_create_sale_return(
    State(st): State<AppState>,
    Authed(me): Authed,
    Extension(branch): Extension<crate::pos_sso::PosBranch>,
    Id(id): Id,
    Js(input): Js<ReturnIn>,
) -> ApiResult<Response> {
    if !matches!(me.role.as_str(), "owner" | "manager") {
        return Err(err(403, "your business role cannot process POS returns"));
    }
    let sale = get_sale_db(&st.db, id, me.tenant_id).await?;
    if sale.branch_id != branch.0 {
        return Err(err(404, "sale not found"));
    }
    create_sale_return(State(st), Authed(me), Id(id), Js(input)).await
}

pub async fn create_sale_return(
    State(st): State<AppState>,
    Authed(me): Authed,
    Id(sale_id): Id,
    Js(input): Js<ReturnIn>,
) -> ApiResult<Response> {
    let reason = input.reason.trim().to_string();
    let method = input.refund_method.trim().to_lowercase();
    if reason.is_empty() || reason.len() > 500 {
        return Err(err(422, "return reason is required (max 500 characters)"));
    }
    if !matches!(method.as_str(), "cash" | "mpesa" | "card") {
        return Err(err(422, "refund_method must be cash, mpesa or card"));
    }
    if input.items.is_empty() || input.items.len() > 100 {
        return Err(err(422, "1 to 100 returned sale lines are required"));
    }
    let restock = input.restock.unwrap_or(true);
    let tenant = me.tenant_id;

    let mut tx = st.db.begin().await?;
    lock_sale(&mut tx, sale_id, tenant).await?;
    let sale = get_sale(&mut tx, sale_id, tenant).await?;
    if sale.status != "completed" {
        return Err(err(409, "only completed sales can be returned"));
    }
    let sold: HashMap<i64, &SaleItem> = sale.items.iter().map(|i| (i.id, i)).collect();
    let mut seen = std::collections::HashSet::new();
    let mut lines: Vec<(&SaleItem, i64)> = Vec::with_capacity(input.items.len());
    let mut total: i64 = 0;
    for line in &input.items {
        if line.sale_item_id < 1 || line.quantity < 1 || line.quantity > 10_000_000 {
            return Err(err(422, "sale_item_id and positive quantity are required"));
        }
        if !seen.insert(line.sale_item_id) {
            return Err(err(422, "a sale line may only appear once per return"));
        }
        let item = *sold
            .get(&line.sale_item_id)
            .ok_or_else(|| err(404, "sale item does not belong to this sale"))?;
        let returned: i64 = sqlx::query_scalar(
            "SELECT COALESCE(SUM(ri.quantity), 0)::BIGINT FROM sale_return_items ri
             JOIN sale_returns sr ON sr.id = ri.return_id AND sr.tenant_id = ri.tenant_id
             WHERE sr.tenant_id = $1 AND sr.sale_id = $2 AND ri.sale_item_id = $3",
        )
        .bind(tenant)
        .bind(sale_id)
        .bind(line.sale_item_id)
        .fetch_one(&mut *tx)
        .await?;
        if line.quantity > item.quantity - returned {
            return Err(err(409, "return quantity exceeds the unreturned sold quantity"));
        }
        let refund = item
            .unit_price_cents
            .checked_mul(line.quantity)
            .ok_or_else(|| err(422, "refund total is too large"))?;
        total = total
            .checked_add(refund)
            .ok_or_else(|| err(422, "refund total is too large"))?;
        lines.push((item, line.quantity));
    }

    let number = format!("RET-{}-{}", chrono::Utc::now().format("%Y%m%d"), nanos());
    let return_id: i64 = sqlx::query_scalar(
        "INSERT INTO sale_returns(tenant_id, sale_id, branch_id, return_number, reason, refund_method, refund_cents, restock, created_at)
         VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id",
    )
    .bind(tenant)
    .bind(sale_id)
    .bind(sale.branch_id)
    .bind(&number)
    .bind(&reason)
    .bind(&method)
    .bind(total)
    .bind(bool_int(restock))
    .bind(now_ts())
    .fetch_one(&mut *tx)
    .await?;
    for (item, quantity) in lines {
        sqlx::query(
            "INSERT INTO sale_return_items(tenant_id, return_id, sale_item_id, product_id, quantity, unit_price_cents, unit_cost_cents)
             VALUES ($1, $2, $3, $4, $5, $6, $7)",
        )
        .bind(tenant)
        .bind(return_id)
        .bind(item.id)
        .bind(item.product_id)
        .bind(quantity)
        .bind(item.unit_price_cents)
        .bind(item.unit_cost_cents)
        .execute(&mut *tx)
        .await?;
        if restock {
            let note = format!("Customer return: {reason}");
            change_stock(
                &mut tx,
                tenant,
                sale.branch_id,
                item.product_id,
                quantity,
                "sale_return",
                &number,
                Some(&note),
            )
            .await?;
        }
    }
    tx.commit().await?;
    Ok(reply(201, load_return(&st.db, return_id, tenant).await?))
}

pub async fn get_sale_returns(State(st): State<AppState>, Authed(me): Authed, Id(sale_id): Id) -> ApiResult<Response> {
    let tenant = me.tenant_id;
    get_sale_db(&st.db, sale_id, tenant).await?;
    let ids: Vec<(i64,)> =
        sqlx::query_as("SELECT id FROM sale_returns WHERE tenant_id = $1 AND sale_id = $2 ORDER BY id DESC")
            .bind(tenant)
            .bind(sale_id)
            .fetch_all(&st.db)
            .await?;
    let mut out = Vec::with_capacity(ids.len());
    for (id,) in ids {
        out.push(load_return(&st.db, id, tenant).await?);
    }
    Ok(reply(200, out))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn request_hash_is_stable_and_sensitive() {
        let a = SaleIn {
            branch_id: 1,
            items: Some(vec![SaleLineIn {
                product_id: 2,
                quantity: 3,
            }]),
            payments: Some(vec![SalePaymentIn {
                method: "cash".into(),
                amount: 12.5,
                reference: None,
            }]),
            ..Default::default()
        };
        let mut b = SaleIn {
            branch_id: 1,
            items: Some(vec![SaleLineIn {
                product_id: 2,
                quantity: 4,
            }]),
            ..Default::default()
        };
        b.payments = a.payments.as_ref().map(|p| {
            p.iter()
                .map(|x| SalePaymentIn {
                    method: x.method.clone(),
                    amount: x.amount,
                    reference: None,
                })
                .collect()
        });
        assert_eq!(request_hash(&a), request_hash(&a));
        assert_ne!(request_hash(&a), request_hash(&b));
        // Layout used by the previous implementation: fixed field order, null for absent values.
        let digest = hex::encode(Sha256::digest(
            br#"{"branch_id":1,"customer":null,"customer_id":null,"items":[{"product_id":2,"quantity":3}],"payments":[{"method":"cash","amount":12.5,"reference":null}],"shift_id":0,"discount_cents":0}"#,
        ));
        assert_eq!(request_hash(&a), digest);
    }
}
