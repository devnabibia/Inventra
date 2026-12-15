//! Suppliers and purchase orders.

use crate::args;
use crate::auth::Authed;
use crate::catalog::{active_branch, active_product};
use crate::error::{err, ApiResult};
use crate::state::AppState;
use crate::stock::change_stock;
use crate::util::*;
use axum::extract::State;
use axum::response::Response;
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, PgExecutor, PgPool};
use std::collections::HashSet;

#[derive(Serialize, FromRow)]
pub struct Supplier {
    id: i64,
    name: String,
    contact_name: Option<String>,
    email: Option<String>,
    phone: Option<String>,
    address: Option<String>,
    tax_number: Option<String>,
    notes: Option<String>,
    is_active: bool,
    created_at: String,
    updated_at: String,
}

const SUPPLIER_COLS: &str =
    "id, name, contact_name, email, phone, address, tax_number, notes, (is_active = 1) AS is_active, created_at, updated_at";

async fn get_supplier(ex: impl PgExecutor<'_>, id: i64, tenant: i64) -> ApiResult<Supplier> {
    sqlx::query_as(&format!(
        "SELECT {SUPPLIER_COLS} FROM suppliers WHERE id = $1 AND tenant_id = $2"
    ))
    .bind(id)
    .bind(tenant)
    .fetch_optional(ex)
    .await?
    .ok_or_else(|| err(404, "supplier not found"))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct SupplierIn {
    name: String,
    contact_name: Option<String>,
    email: Option<String>,
    phone: Option<String>,
    address: Option<String>,
    tax_number: Option<String>,
    notes: Option<String>,
}

pub async fn create_supplier(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(input): Js<SupplierIn>,
) -> ApiResult<Response> {
    let name = input.name.trim();
    if name.is_empty() || name.len() > 120 {
        return Err(err(422, "supplier name is required (max 120 characters)"));
    }
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO suppliers(tenant_id, name, contact_name, email, phone, address, tax_number, notes, is_active, created_at, updated_at)
         VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, $9, $9) RETURNING id",
    )
    .bind(me.tenant_id)
    .bind(name)
    .bind(&input.contact_name)
    .bind(&input.email)
    .bind(&input.phone)
    .bind(&input.address)
    .bind(&input.tax_number)
    .bind(&input.notes)
    .bind(now_ts())
    .fetch_one(&st.db)
    .await?;
    Ok(reply(201, get_supplier(&st.db, id, me.tenant_id).await?))
}

pub async fn list_suppliers(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let q = p.str("q");
    let active = p.boolean("active_only", true);
    let (limit, offset) = p.page(50, 500);
    p.check()?;
    let mut wh = Where::default();
    wh.add("tenant_id = ?", args![me.tenant_id]);
    if !q.is_empty() {
        let like = format!("%{}%", escape_like(&q));
        wh.add(
            r"(name ILIKE ? ESCAPE '\' OR phone ILIKE ? ESCAPE '\' OR email ILIKE ? ESCAPE '\')",
            args![like.clone(), like.clone(), like],
        );
    }
    if active {
        wh.add("is_active = 1", vec![]);
    }
    let mut query = Q::new(&format!("SELECT {SUPPLIER_COLS} FROM suppliers"));
    query
        .filter(&wh)
        .push(" ORDER BY name LIMIT ? OFFSET ?", args![limit, offset]);
    let out: Vec<Supplier> = query.all(&st.db).await?;
    Ok(reply(200, out))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct SupplierPatch {
    name: Option<String>,
    contact_name: Option<String>,
    email: Option<String>,
    phone: Option<String>,
    address: Option<String>,
    tax_number: Option<String>,
    notes: Option<String>,
    is_active: Option<bool>,
}

pub async fn update_supplier(
    State(st): State<AppState>,
    Authed(me): Authed,
    Id(id): Id,
    Js(input): Js<SupplierPatch>,
) -> ApiResult<Response> {
    get_supplier(&st.db, id, me.tenant_id).await?;
    let mut set = Setter::default();
    if let Some(name) = &input.name {
        let v = name.trim();
        if v.is_empty() || v.len() > 120 {
            return Err(err(422, "supplier name is required (max 120 characters)"));
        }
        set.add("name", v);
    }
    for (col, v) in [
        ("contact_name", input.contact_name),
        ("email", input.email),
        ("phone", input.phone),
        ("address", input.address),
        ("tax_number", input.tax_number),
        ("notes", input.notes),
    ] {
        if let Some(v) = v {
            set.add(col, v);
        }
    }
    if let Some(v) = input.is_active {
        set.add("is_active", bool_int(v));
    }
    set.add("updated_at", now_ts());
    set.apply(&st.db, "suppliers", id, me.tenant_id).await?;
    Ok(reply(200, get_supplier(&st.db, id, me.tenant_id).await?))
}

// ================================================================ Purchase orders

#[derive(Serialize, FromRow)]
struct PoItem {
    id: i64,
    product_id: i64,
    product_name: String,
    sku: String,
    quantity_ordered: i64,
    quantity_received: i64,
    #[serde(rename = "unit_cost", serialize_with = "ser_money")]
    unit_cost_cents: i64,
}

#[derive(Serialize, FromRow)]
pub struct PurchaseOrder {
    id: i64,
    supplier_id: i64,
    supplier_name: String,
    branch_id: i64,
    branch_name: String,
    order_number: String,
    status: String,
    notes: Option<String>,
    #[serde(rename = "subtotal", serialize_with = "ser_money")]
    subtotal_cents: i64,
    created_at: String,
    updated_at: String,
    #[sqlx(skip)]
    items: Vec<PoItem>,
}

async fn load_po(db: &PgPool, id: i64, tenant: i64) -> ApiResult<PurchaseOrder> {
    let mut o: PurchaseOrder = sqlx::query_as(
        "SELECT po.id, po.supplier_id, s.name AS supplier_name, po.branch_id, b.name AS branch_name, po.order_number,
                po.status, po.notes, po.subtotal_cents, po.created_at, po.updated_at
         FROM purchase_orders po
         JOIN suppliers s ON s.id = po.supplier_id AND s.tenant_id = po.tenant_id
         JOIN branches b ON b.id = po.branch_id AND b.tenant_id = po.tenant_id
         WHERE po.id = $1 AND po.tenant_id = $2",
    )
    .bind(id)
    .bind(tenant)
    .fetch_optional(db)
    .await?
    .ok_or_else(|| err(404, "purchase order not found"))?;
    o.items = sqlx::query_as(
        "SELECT i.id, i.product_id, p.name AS product_name, p.sku, i.quantity_ordered, i.quantity_received, i.unit_cost_cents
         FROM purchase_order_items i JOIN products p ON p.id = i.product_id AND p.tenant_id = i.tenant_id
         WHERE i.tenant_id = $1 AND i.purchase_order_id = $2 ORDER BY i.id",
    )
    .bind(tenant)
    .bind(id)
    .fetch_all(db)
    .await?;
    Ok(o)
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
struct PoLineIn {
    product_id: i64,
    quantity: i64,
    unit_cost: f64,
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct PoIn {
    supplier_id: i64,
    branch_id: i64,
    notes: Option<String>,
    items: Vec<PoLineIn>,
}

/// Validates every line and returns the order subtotal in cents.
async fn validate_po(c: &mut sqlx::PgConnection, tenant: i64, input: &PoIn) -> ApiResult<i64> {
    if input.supplier_id < 1 || input.branch_id < 1 || input.items.is_empty() || input.items.len() > 200 {
        return Err(err(422, "supplier, branch and 1 to 200 order lines are required"));
    }
    if !get_supplier(&mut *c, input.supplier_id, tenant).await?.is_active {
        return Err(err(409, "supplier is inactive"));
    }
    active_branch(&mut *c, input.branch_id, tenant).await?;
    let mut total: i64 = 0;
    for line in &input.items {
        if line.product_id < 1
            || !(1..=10_000_000).contains(&line.quantity)
            || !valid_money(line.unit_cost)
            || line.unit_cost >= 1e9
        {
            return Err(err(
                422,
                "each line needs a valid product, quantity (1–10000000), and non-negative unit cost",
            ));
        }
        active_product(&mut *c, line.product_id, tenant).await?;
        let too_large = || err(422, "purchase order total is too large");
        let line_total = to_cents(line.unit_cost)
            .checked_mul(line.quantity)
            .ok_or_else(too_large)?;
        total = total.checked_add(line_total).ok_or_else(too_large)?;
    }
    Ok(total)
}

async fn insert_po_items(c: &mut sqlx::PgConnection, tenant: i64, po_id: i64, items: &[PoLineIn]) -> ApiResult<()> {
    for line in items {
        sqlx::query(
            "INSERT INTO purchase_order_items(tenant_id, purchase_order_id, product_id, quantity_ordered, quantity_received, unit_cost_cents)
             VALUES ($1, $2, $3, $4, 0, $5)",
        )
        .bind(tenant)
        .bind(po_id)
        .bind(line.product_id)
        .bind(line.quantity)
        .bind(to_cents(line.unit_cost))
        .execute(&mut *c)
        .await?;
    }
    Ok(())
}

pub async fn create_purchase_order(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(input): Js<PoIn>,
) -> ApiResult<Response> {
    let tenant = me.tenant_id;
    let mut tx = st.db.begin().await?;
    let total = validate_po(&mut tx, tenant, &input).await?;
    let (now, number) = (
        now_ts(),
        format!("PO-{}-{}", chrono::Utc::now().format("%Y%m%d"), nanos()),
    );
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO purchase_orders(tenant_id, supplier_id, branch_id, order_number, status, notes, subtotal_cents, created_at, updated_at)
         VALUES ($1, $2, $3, $4, 'draft', $5, $6, $7, $7) RETURNING id",
    )
    .bind(tenant)
    .bind(input.supplier_id)
    .bind(input.branch_id)
    .bind(&number)
    .bind(&input.notes)
    .bind(total)
    .bind(&now)
    .fetch_one(&mut *tx)
    .await?;
    insert_po_items(&mut tx, tenant, id, &input.items).await?;
    tx.commit().await?;
    Ok(reply(201, load_po(&st.db, id, tenant).await?))
}

pub async fn update_purchase_order(
    State(st): State<AppState>,
    Authed(me): Authed,
    Id(id): Id,
    Js(input): Js<PoIn>,
) -> ApiResult<Response> {
    let tenant = me.tenant_id;
    let mut tx = st.db.begin().await?;
    let status: String =
        sqlx::query_scalar("SELECT status FROM purchase_orders WHERE id = $1 AND tenant_id = $2 FOR UPDATE")
            .bind(id)
            .bind(tenant)
            .fetch_optional(&mut *tx)
            .await?
            .ok_or_else(|| err(404, "purchase order not found"))?;
    if status != "draft" {
        return Err(err(409, "only draft purchase orders can be edited"));
    }
    let total = validate_po(&mut tx, tenant, &input).await?;
    sqlx::query("DELETE FROM purchase_order_items WHERE tenant_id = $1 AND purchase_order_id = $2")
        .bind(tenant)
        .bind(id)
        .execute(&mut *tx)
        .await?;
    insert_po_items(&mut tx, tenant, id, &input.items).await?;
    sqlx::query("UPDATE purchase_orders SET supplier_id = $1, branch_id = $2, notes = $3, subtotal_cents = $4, updated_at = $5 WHERE id = $6 AND tenant_id = $7")
        .bind(input.supplier_id)
        .bind(input.branch_id)
        .bind(&input.notes)
        .bind(total)
        .bind(now_ts())
        .bind(id)
        .bind(tenant)
        .execute(&mut *tx)
        .await?;
    tx.commit().await?;
    Ok(reply(200, load_po(&st.db, id, tenant).await?))
}

pub async fn list_purchase_orders(
    State(st): State<AppState>,
    Authed(me): Authed,
    mut p: Params,
) -> ApiResult<Response> {
    let status = p.str("status");
    let (limit, offset) = p.page(50, 200);
    p.check()?;
    if !matches!(
        status.as_str(),
        "" | "draft" | "ordered" | "partially_received" | "received" | "cancelled"
    ) {
        return Err(err(400, "invalid purchase order status"));
    }
    let mut wh = Where::default();
    wh.add("tenant_id = ?", args![me.tenant_id]);
    if !status.is_empty() {
        wh.add("status = ?", args![status]);
    }
    let mut q = Q::new("SELECT id FROM purchase_orders");
    q.filter(&wh)
        .push(" ORDER BY id DESC LIMIT ? OFFSET ?", args![limit, offset]);
    let ids: Vec<(i64,)> = q.all(&st.db).await?;
    let mut out = Vec::with_capacity(ids.len());
    for (id,) in ids {
        out.push(load_po(&st.db, id, me.tenant_id).await?);
    }
    Ok(reply(200, out))
}

pub async fn get_purchase_order(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    Ok(reply(200, load_po(&st.db, id, me.tenant_id).await?))
}

pub async fn submit_purchase_order(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    let n = sqlx::query("UPDATE purchase_orders SET status = 'ordered', updated_at = $1 WHERE id = $2 AND tenant_id = $3 AND status = 'draft'")
        .bind(now_ts())
        .bind(id)
        .bind(me.tenant_id)
        .execute(&st.db)
        .await?
        .rows_affected();
    if n == 0 {
        load_po(&st.db, id, me.tenant_id).await?;
        return Err(err(409, "only draft purchase orders can be submitted"));
    }
    Ok(reply(200, load_po(&st.db, id, me.tenant_id).await?))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
struct ReceiveLine {
    item_id: i64,
    quantity: i64,
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct PoReceiveIn {
    items: Vec<ReceiveLine>,
    reference: String,
    note: Option<String>,
}

pub async fn receive_purchase_order(
    State(st): State<AppState>,
    Authed(me): Authed,
    Id(id): Id,
    Js(input): Js<PoReceiveIn>,
) -> ApiResult<Response> {
    if input.items.is_empty() || input.items.len() > 200 {
        return Err(err(422, "1 to 200 received order lines are required"));
    }
    let tenant = me.tenant_id;
    let reference = match input.reference.trim() {
        "" => format!("GRN-{}", nanos()),
        r => r.to_string(),
    };
    let mut tx = st.db.begin().await?;
    let (branch, status): (i64, String) =
        sqlx::query_as("SELECT branch_id, status FROM purchase_orders WHERE id = $1 AND tenant_id = $2 FOR UPDATE")
            .bind(id)
            .bind(tenant)
            .fetch_optional(&mut *tx)
            .await?
            .ok_or_else(|| err(404, "purchase order not found"))?;
    if status != "ordered" && status != "partially_received" {
        return Err(err(409, "purchase order must be submitted before receiving"));
    }
    let mut seen = HashSet::new();
    for line in &input.items {
        if line.item_id < 1 || !(1..=10_000_000).contains(&line.quantity) {
            return Err(err(422, "received item and quantity must be positive"));
        }
        if !seen.insert(line.item_id) {
            return Err(err(422, "an order line may only appear once per receipt"));
        }
        let (product, ordered, received): (i64, i64, i64) = sqlx::query_as(
            "SELECT product_id, quantity_ordered, quantity_received FROM purchase_order_items
             WHERE id = $1 AND purchase_order_id = $2 AND tenant_id = $3",
        )
        .bind(line.item_id)
        .bind(id)
        .bind(tenant)
        .fetch_optional(&mut *tx)
        .await?
        .ok_or_else(|| err(404, "purchase order item not found"))?;
        if line.quantity > ordered - received {
            return Err(err(409, "received quantity exceeds outstanding quantity"));
        }
        change_stock(
            &mut tx,
            tenant,
            branch,
            product,
            line.quantity,
            "purchase_receive",
            &reference,
            input.note.as_deref(),
        )
        .await?;
        sqlx::query("UPDATE purchase_order_items SET quantity_received = quantity_received + $1 WHERE id = $2 AND tenant_id = $3")
            .bind(line.quantity)
            .bind(line.item_id)
            .bind(tenant)
            .execute(&mut *tx)
            .await?;
    }
    let remaining: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM purchase_order_items WHERE tenant_id = $1 AND purchase_order_id = $2 AND quantity_received < quantity_ordered",
    )
    .bind(tenant)
    .bind(id)
    .fetch_one(&mut *tx)
    .await?;
    let next = if remaining > 0 {
        "partially_received"
    } else {
        "received"
    };
    sqlx::query("UPDATE purchase_orders SET status = $1, updated_at = $2 WHERE id = $3 AND tenant_id = $4")
        .bind(next)
        .bind(now_ts())
        .bind(id)
        .bind(tenant)
        .execute(&mut *tx)
        .await?;
    tx.commit().await?;
    Ok(reply(200, load_po(&st.db, id, tenant).await?))
}

pub async fn cancel_purchase_order(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    let n = sqlx::query(
        "UPDATE purchase_orders SET status = 'cancelled', updated_at = $1
         WHERE id = $2 AND tenant_id = $3 AND status IN ('draft', 'ordered')
           AND NOT EXISTS (SELECT 1 FROM purchase_order_items i
                           WHERE i.tenant_id = purchase_orders.tenant_id AND i.purchase_order_id = purchase_orders.id AND i.quantity_received > 0)",
    )
    .bind(now_ts())
    .bind(id)
    .bind(me.tenant_id)
    .execute(&st.db)
    .await?
    .rows_affected();
    if n == 0 {
        load_po(&st.db, id, me.tenant_id).await?;
        return Err(err(
            409,
            "purchase order cannot be cancelled after receiving has started",
        ));
    }
    Ok(reply(200, load_po(&st.db, id, me.tenant_id).await?))
}
