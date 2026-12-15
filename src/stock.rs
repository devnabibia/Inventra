//! Stock ledger, movements, branch transfers and physical stocktakes.

#![allow(clippy::type_complexity)]

use crate::args;
use crate::auth::Authed;
use crate::catalog::{active_branch, active_product, get_product};
use crate::error::{err, ApiResult};
use crate::state::AppState;
use crate::util::*;
use axum::extract::State;
use axum::response::Response;
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, PgConnection, PgPool};
use std::collections::HashSet;

#[derive(Serialize, FromRow, Clone)]
pub struct StockOut {
    pub branch_id: i64,
    pub product_id: i64,
    pub sku: String,
    pub product_name: String,
    pub quantity: i64,
    pub reorder_level: i64,
    pub low_stock: bool,
}

pub const STOCK_OUT_COLS: &str = "s.branch_id, p.id AS product_id, p.sku, p.name AS product_name, s.quantity,
    p.reorder_level, (s.quantity <= p.reorder_level) AS low_stock";

#[derive(Serialize, FromRow)]
pub struct Movement {
    pub id: i64,
    pub branch_id: i64,
    pub product_id: i64,
    /// receive | adjust | sale | void | sale_return | transfer_in | transfer_out | purchase_receive | stocktake_adjust
    #[serde(rename = "type")]
    #[sqlx(rename = "type")]
    pub kind: String,
    pub quantity_change: i64,
    pub reference: Option<String>,
    pub note: Option<String>,
    pub created_at: String,
}

const MOVEMENT_COLS: &str = "id, branch_id, product_id, type, quantity_change, reference, note, created_at";

/// Applies a stock delta and appends a ledger row, returning the movement id.
/// Decrements are one conditional UPDATE, so quantity can never go negative
/// (a CHECK constraint backs this up). Call inside a transaction.
#[allow(clippy::too_many_arguments)]
pub async fn change_stock(
    c: &mut PgConnection,
    tenant: i64,
    branch: i64,
    product: i64,
    delta: i64,
    kind: &str,
    reference: &str,
    note: Option<&str>,
) -> ApiResult<i64> {
    if delta > 0 {
        sqlx::query(
            "INSERT INTO stock(branch_id, product_id, quantity, tenant_id) VALUES ($1, $2, $3, $4)
             ON CONFLICT (branch_id, product_id) DO UPDATE SET quantity = stock.quantity + EXCLUDED.quantity",
        )
        .bind(branch)
        .bind(product)
        .bind(delta)
        .bind(tenant)
        .execute(&mut *c)
        .await?;
    } else {
        let n = sqlx::query(
            "UPDATE stock SET quantity = quantity + $1
             WHERE branch_id = $2 AND product_id = $3 AND tenant_id = $4 AND quantity >= $5",
        )
        .bind(delta)
        .bind(branch)
        .bind(product)
        .bind(tenant)
        .bind(-delta)
        .execute(&mut *c)
        .await?
        .rows_affected();
        if n == 0 {
            return Err(err(
                409,
                format!("insufficient stock for product {product} at branch {branch}"),
            ));
        }
    }
    let id = sqlx::query_scalar(
        "INSERT INTO stock_movements(branch_id, product_id, type, quantity_change, reference, note, created_at, tenant_id)
         VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id",
    )
    .bind(branch)
    .bind(product)
    .bind(kind)
    .bind(delta)
    .bind(nz(reference))
    .bind(note)
    .bind(now_ts())
    .bind(tenant)
    .fetch_one(&mut *c)
    .await?;
    Ok(id)
}

async fn movements_by_id(db: &PgPool, tenant: i64, ids: Vec<i64>) -> ApiResult<Vec<Movement>> {
    Ok(sqlx::query_as(&format!(
        "SELECT {MOVEMENT_COLS} FROM stock_movements WHERE tenant_id = $1 AND id = ANY($2) ORDER BY id"
    ))
    .bind(tenant)
    .bind(ids)
    .fetch_all(db)
    .await?)
}

pub async fn list_stock(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let (branch_id, product_id) = (p.id("branch_id"), p.id("product_id"));
    let low_only = p.boolean("low_only", false);
    let (limit, offset) = p.page(500, 5000);
    p.check()?;
    let mut wh = Where::default();
    wh.add("s.tenant_id = ? AND p.tenant_id = ?", args![me.tenant_id, me.tenant_id]);
    wh.opt_id("s.branch_id", branch_id);
    wh.opt_id("s.product_id", product_id);
    if low_only {
        wh.add("s.quantity <= p.reorder_level", vec![]);
    }
    let mut q = Q::new(&format!(
        "SELECT {STOCK_OUT_COLS} FROM stock s JOIN products p ON p.id = s.product_id"
    ));
    q.filter(&wh)
        .push(" ORDER BY p.name, s.branch_id LIMIT ? OFFSET ?", args![limit, offset]);
    let out: Vec<StockOut> = q.all(&st.db).await?;
    Ok(reply(200, out))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct ReceiveIn {
    branch_id: i64,
    product_id: i64,
    quantity: i64,
    reference: String,
    note: Option<String>,
}

pub async fn receive_stock(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(input): Js<ReceiveIn>,
) -> ApiResult<Response> {
    if input.quantity <= 0 {
        return Err(err(422, "quantity must be > 0"));
    }
    let mut tx = st.db.begin().await?;
    active_branch(&mut *tx, input.branch_id, me.tenant_id).await?;
    active_product(&mut *tx, input.product_id, me.tenant_id).await?;
    let id = change_stock(
        &mut tx,
        me.tenant_id,
        input.branch_id,
        input.product_id,
        input.quantity,
        "receive",
        &input.reference,
        input.note.as_deref(),
    )
    .await?;
    tx.commit().await?;
    Ok(reply(201, movements_by_id(&st.db, me.tenant_id, vec![id]).await?))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct AdjustIn {
    branch_id: i64,
    product_id: i64,
    quantity_change: i64,
    note: String,
}

pub async fn adjust_stock(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(input): Js<AdjustIn>,
) -> ApiResult<Response> {
    if input.quantity_change == 0 {
        return Err(err(422, "quantity_change must be non-zero"));
    }
    if input.note.trim().is_empty() {
        return Err(err(422, "note (reason) is required"));
    }
    let mut tx = st.db.begin().await?;
    active_branch(&mut *tx, input.branch_id, me.tenant_id).await?;
    get_product(&mut *tx, input.product_id, me.tenant_id).await?;
    let id = change_stock(
        &mut tx,
        me.tenant_id,
        input.branch_id,
        input.product_id,
        input.quantity_change,
        "adjust",
        "",
        Some(&input.note),
    )
    .await?;
    tx.commit().await?;
    Ok(reply(201, movements_by_id(&st.db, me.tenant_id, vec![id]).await?))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct InstantTransferIn {
    from_branch_id: i64,
    to_branch_id: i64,
    product_id: i64,
    quantity: i64,
    note: Option<String>,
}

/// Immediate branch-to-branch move. The approval workflow lives under `/stock/transfers`.
pub async fn transfer_stock(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(input): Js<InstantTransferIn>,
) -> ApiResult<Response> {
    if input.quantity <= 0 {
        return Err(err(422, "quantity must be > 0"));
    }
    if input.from_branch_id == input.to_branch_id {
        return Err(err(422, "source and destination branch must differ"));
    }
    let reference = format!("TRF-{}", nanos());
    let note = input.note.as_deref();
    let mut tx = st.db.begin().await?;
    active_branch(&mut *tx, input.from_branch_id, me.tenant_id).await?;
    active_branch(&mut *tx, input.to_branch_id, me.tenant_id).await?;
    active_product(&mut *tx, input.product_id, me.tenant_id).await?;
    let out_id = change_stock(
        &mut tx,
        me.tenant_id,
        input.from_branch_id,
        input.product_id,
        -input.quantity,
        "transfer_out",
        &reference,
        note,
    )
    .await?;
    let in_id = change_stock(
        &mut tx,
        me.tenant_id,
        input.to_branch_id,
        input.product_id,
        input.quantity,
        "transfer_in",
        &reference,
        note,
    )
    .await?;
    tx.commit().await?;
    Ok(reply(
        201,
        movements_by_id(&st.db, me.tenant_id, vec![out_id, in_id]).await?,
    ))
}

pub async fn list_movements(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let (branch_id, product_id) = (p.id("branch_id"), p.id("product_id"));
    let kind = p.str("type");
    let (limit, offset) = p.page(100, 1000);
    p.check()?;
    let mut wh = Where::default();
    wh.add("tenant_id = ?", args![me.tenant_id]);
    wh.opt_id("branch_id", branch_id);
    wh.opt_id("product_id", product_id);
    if !kind.is_empty() {
        wh.add("type = ?", args![kind]);
    }
    let mut q = Q::new(&format!("SELECT {MOVEMENT_COLS} FROM stock_movements"));
    q.filter(&wh)
        .push(" ORDER BY id DESC LIMIT ? OFFSET ?", args![limit, offset]);
    let out: Vec<Movement> = q.all(&st.db).await?;
    Ok(reply(200, out))
}

// ================================================================ Transfer workflow

#[derive(Serialize, FromRow)]
pub struct StockTransfer {
    id: i64,
    transfer_number: String,
    from_branch_id: i64,
    from_branch_name: String,
    to_branch_id: i64,
    to_branch_name: String,
    product_id: i64,
    product_name: String,
    sku: String,
    quantity_requested: i64,
    quantity_dispatched: i64,
    quantity_received: i64,
    status: String,
    notes: Option<String>,
    created_at: String,
    updated_at: String,
    approved_at: Option<String>,
    dispatched_at: Option<String>,
    completed_at: Option<String>,
}

const TRANSFER_SELECT: &str = "SELECT t.id, t.transfer_number, t.from_branch_id, fb.name AS from_branch_name,
    t.to_branch_id, tb.name AS to_branch_name, t.product_id, p.name AS product_name, p.sku,
    t.quantity_requested, t.quantity_dispatched, t.quantity_received, t.status, t.notes,
    t.created_at, t.updated_at, t.approved_at, t.dispatched_at, t.completed_at
    FROM stock_transfers t
    JOIN branches fb ON fb.id = t.from_branch_id AND fb.tenant_id = t.tenant_id
    JOIN branches tb ON tb.id = t.to_branch_id AND tb.tenant_id = t.tenant_id
    JOIN products p ON p.id = t.product_id AND p.tenant_id = t.tenant_id";

async fn load_transfer(db: &PgPool, tenant: i64, id: i64) -> ApiResult<StockTransfer> {
    sqlx::query_as(&format!("{TRANSFER_SELECT} WHERE t.tenant_id = $1 AND t.id = $2"))
        .bind(tenant)
        .bind(id)
        .fetch_optional(db)
        .await?
        .ok_or_else(|| err(404, "stock transfer not found"))
}

const TRANSFER_STATUSES: [&str; 7] = [
    "requested",
    "approved",
    "in_transit",
    "partially_received",
    "received",
    "rejected",
    "cancelled",
];

pub async fn list_stock_transfers(
    State(st): State<AppState>,
    Authed(me): Authed,
    mut p: Params,
) -> ApiResult<Response> {
    let status = p.str("status");
    let (limit, offset) = p.page(100, 500);
    if !status.is_empty() && !TRANSFER_STATUSES.contains(&status.as_str()) {
        return Err(err(400, "invalid transfer status"));
    }
    p.check()?;
    let mut q = Q::new(TRANSFER_SELECT);
    q.push(" WHERE t.tenant_id = ?", args![me.tenant_id]);
    if !status.is_empty() {
        q.push(" AND t.status = ?", args![status]);
    }
    q.push(" ORDER BY t.id DESC LIMIT ? OFFSET ?", args![limit, offset]);
    let out: Vec<StockTransfer> = q.all(&st.db).await?;
    Ok(reply(200, out))
}

pub async fn get_stock_transfer(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    Ok(reply(200, load_transfer(&st.db, me.tenant_id, id).await?))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct TransferIn {
    from_branch_id: i64,
    to_branch_id: i64,
    product_id: i64,
    quantity: i64,
    notes: String,
}

/// Any role may request a transfer; owners and managers approve, dispatch and receive.
pub async fn create_stock_transfer(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(input): Js<TransferIn>,
) -> ApiResult<Response> {
    if input.quantity <= 0 {
        return Err(err(422, "quantity must be greater than zero"));
    }
    if input.from_branch_id == input.to_branch_id {
        return Err(err(422, "source and destination branches must differ"));
    }
    let (now, number) = (now_ts(), format!("TR-{}", nanos()));
    let mut tx = st.db.begin().await?;
    active_branch(&mut *tx, input.from_branch_id, me.tenant_id).await?;
    active_branch(&mut *tx, input.to_branch_id, me.tenant_id).await?;
    active_product(&mut *tx, input.product_id, me.tenant_id).await?;
    let available: Option<i64> =
        sqlx::query_scalar("SELECT quantity FROM stock WHERE tenant_id = $1 AND branch_id = $2 AND product_id = $3")
            .bind(me.tenant_id)
            .bind(input.from_branch_id)
            .bind(input.product_id)
            .fetch_optional(&mut *tx)
            .await?;
    let available = available.unwrap_or(0);
    if input.quantity > available {
        return Err(err(
            409,
            format!("requested quantity exceeds the source branch's available stock ({available})"),
        ));
    }
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO stock_transfers(tenant_id, transfer_number, from_branch_id, to_branch_id, product_id,
             quantity_requested, status, notes, created_at, updated_at)
         VALUES ($1, $2, $3, $4, $5, $6, 'requested', $7, $8, $8) RETURNING id",
    )
    .bind(me.tenant_id)
    .bind(&number)
    .bind(input.from_branch_id)
    .bind(input.to_branch_id)
    .bind(input.product_id)
    .bind(input.quantity)
    .bind(nz(&input.notes))
    .bind(&now)
    .fetch_one(&mut *tx)
    .await?;
    tx.commit().await?;
    Ok(reply(201, load_transfer(&st.db, me.tenant_id, id).await?))
}

async fn update_transfer_status(
    st: AppState,
    me: crate::auth::Identity,
    id: i64,
    action: &'static str,
) -> ApiResult<Response> {
    let (tenant, now) = (me.tenant_id, now_ts());
    let mut tx = st.db.begin().await?;
    let status: String = sqlx::query_scalar("SELECT status FROM stock_transfers WHERE id = $1 AND tenant_id = $2")
        .bind(id)
        .bind(tenant)
        .fetch_optional(&mut *tx)
        .await?
        .ok_or_else(|| err(404, "stock transfer not found"))?;

    let changed = match action {
        "approve" | "reject" | "cancel" => {
            let next = match action {
                "approve" => "approved",
                "reject" => "rejected",
                _ => "cancelled",
            };
            if status != "requested" {
                return Err(err(409, format!("only requested transfers can be {next}")));
            }
            let approved = (action == "approve").then(|| now.clone());
            sqlx::query(
                "UPDATE stock_transfers SET status = $1, approved_at = COALESCE($2, approved_at), updated_at = $3
                 WHERE id = $4 AND tenant_id = $5 AND status = 'requested'",
            )
            .bind(next)
            .bind(approved)
            .bind(&now)
            .bind(id)
            .bind(tenant)
            .execute(&mut *tx)
            .await?
            .rows_affected()
        }
        "dispatch" => {
            if status != "approved" {
                return Err(err(409, "only approved transfers can be dispatched"));
            }
            let (from, product, qty, number, note): (i64, i64, i64, String, Option<String>) = sqlx::query_as(
                "SELECT from_branch_id, product_id, quantity_requested, transfer_number, notes
                 FROM stock_transfers WHERE id = $1 AND tenant_id = $2",
            )
            .bind(id)
            .bind(tenant)
            .fetch_one(&mut *tx)
            .await?;
            change_stock(
                &mut tx,
                tenant,
                from,
                product,
                -qty,
                "transfer_out",
                &number,
                note.as_deref(),
            )
            .await?;
            sqlx::query(
                "UPDATE stock_transfers SET status = 'in_transit', quantity_dispatched = $1, dispatched_at = $2, updated_at = $2
                 WHERE id = $3 AND tenant_id = $4 AND status = 'approved'",
            )
            .bind(qty)
            .bind(&now)
            .bind(id)
            .bind(tenant)
            .execute(&mut *tx)
            .await?
            .rows_affected()
        }
        _ => return Err(err(400, "unsupported transfer action")),
    };
    if changed == 0 {
        return Err(err(409, "transfer status changed; refresh and try again"));
    }
    tx.commit().await?;
    Ok(reply(200, load_transfer(&st.db, tenant, id).await?))
}

pub async fn approve_transfer(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    update_transfer_status(st, me, id, "approve").await
}
pub async fn reject_transfer(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    update_transfer_status(st, me, id, "reject").await
}
pub async fn cancel_transfer(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    update_transfer_status(st, me, id, "cancel").await
}
pub async fn dispatch_transfer(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    update_transfer_status(st, me, id, "dispatch").await
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct TransferReceiveIn {
    quantity: i64,
    notes: String,
}

pub async fn receive_stock_transfer(
    State(st): State<AppState>,
    Authed(me): Authed,
    Id(id): Id,
    Js(input): Js<TransferReceiveIn>,
) -> ApiResult<Response> {
    if input.quantity <= 0 {
        return Err(err(422, "received quantity must be greater than zero"));
    }
    let (tenant, now) = (me.tenant_id, now_ts());
    let mut tx = st.db.begin().await?;
    let row: Option<(String, String, i64, i64, i64, i64, Option<String>)> = sqlx::query_as(
        "SELECT status, transfer_number, to_branch_id, product_id, quantity_dispatched, quantity_received, notes
         FROM stock_transfers WHERE id = $1 AND tenant_id = $2 FOR UPDATE",
    )
    .bind(id)
    .bind(tenant)
    .fetch_optional(&mut *tx)
    .await?;
    let (status, number, to, product, dispatched, received, mut note) =
        row.ok_or_else(|| err(404, "stock transfer not found"))?;
    if status != "in_transit" && status != "partially_received" {
        return Err(err(409, "only dispatched transfers can be received"));
    }
    if input.quantity > dispatched - received {
        return Err(err(
            422,
            "received quantity exceeds the outstanding dispatched quantity",
        ));
    }
    if !input.notes.is_empty() {
        note = Some(input.notes.clone());
    }
    change_stock(
        &mut tx,
        tenant,
        to,
        product,
        input.quantity,
        "transfer_in",
        &number,
        note.as_deref(),
    )
    .await?;
    let total = received + input.quantity;
    let (next, completed) = if total == dispatched {
        ("received", Some(now.clone()))
    } else {
        ("partially_received", None)
    };
    let n = sqlx::query(
        "UPDATE stock_transfers SET quantity_received = $1, status = $2, completed_at = $3, updated_at = $4
         WHERE id = $5 AND tenant_id = $6 AND status IN ('in_transit', 'partially_received') AND quantity_received = $7",
    )
    .bind(total)
    .bind(next)
    .bind(completed)
    .bind(&now)
    .bind(id)
    .bind(tenant)
    .bind(received)
    .execute(&mut *tx)
    .await?
    .rows_affected();
    if n == 0 {
        return Err(err(409, "transfer changed while receiving; refresh and try again"));
    }
    tx.commit().await?;
    Ok(reply(200, load_transfer(&st.db, tenant, id).await?))
}

// ================================================================ Stocktakes

#[derive(Serialize, FromRow)]
struct StocktakeItem {
    id: i64,
    product_id: i64,
    product_name: String,
    sku: String,
    expected_quantity: i64,
    counted_quantity: i64,
    variance: i64,
}

#[derive(Serialize, FromRow)]
pub struct Stocktake {
    id: i64,
    count_number: String,
    branch_id: i64,
    branch_name: String,
    status: String,
    notes: Option<String>,
    created_at: String,
    applied_at: Option<String>,
    #[sqlx(skip)]
    items: Vec<StocktakeItem>,
}

async fn load_stocktake(db: &PgPool, id: i64, tenant: i64) -> ApiResult<Stocktake> {
    let mut v: Stocktake = sqlx::query_as(
        "SELECT st.id, st.count_number, st.branch_id, b.name AS branch_name, st.status, st.notes, st.created_at, st.applied_at
         FROM stocktakes st JOIN branches b ON b.id = st.branch_id AND b.tenant_id = st.tenant_id
         WHERE st.id = $1 AND st.tenant_id = $2",
    )
    .bind(id)
    .bind(tenant)
    .fetch_optional(db)
    .await?
    .ok_or_else(|| err(404, "stocktake not found"))?;
    v.items = sqlx::query_as(
        "SELECT si.id, si.product_id, p.name AS product_name, p.sku, si.expected_quantity, si.counted_quantity,
                (si.counted_quantity - si.expected_quantity) AS variance
         FROM stocktake_items si JOIN products p ON p.id = si.product_id AND p.tenant_id = si.tenant_id
         WHERE si.tenant_id = $1 AND si.stocktake_id = $2 ORDER BY p.name",
    )
    .bind(tenant)
    .bind(id)
    .fetch_all(db)
    .await?;
    Ok(v)
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
struct CountLine {
    product_id: i64,
    counted_quantity: i64,
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct StocktakeIn {
    branch_id: i64,
    notes: Option<String>,
    items: Vec<CountLine>,
}

pub async fn create_stocktake(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(input): Js<StocktakeIn>,
) -> ApiResult<Response> {
    if input.branch_id < 1 || input.items.is_empty() || input.items.len() > 2000 {
        return Err(err(422, "branch_id and 1 to 2000 counted products are required"));
    }
    let tenant = me.tenant_id;
    let mut tx = st.db.begin().await?;
    active_branch(&mut *tx, input.branch_id, tenant).await?;
    let number = format!("ST-{}-{}", chrono::Utc::now().format("%Y%m%d"), nanos());
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO stocktakes(tenant_id, branch_id, count_number, status, notes, created_at)
         VALUES ($1, $2, $3, 'draft', $4, $5) RETURNING id",
    )
    .bind(tenant)
    .bind(input.branch_id)
    .bind(&number)
    .bind(&input.notes)
    .bind(now_ts())
    .fetch_one(&mut *tx)
    .await?;
    let mut seen = HashSet::new();
    for line in &input.items {
        if line.product_id < 1 || !(0..=10_000_000).contains(&line.counted_quantity) {
            return Err(err(
                422,
                "product_id must be valid and counted_quantity between 0 and 10000000",
            ));
        }
        if !seen.insert(line.product_id) {
            return Err(err(422, "each product may only appear once in a stocktake"));
        }
        active_product(&mut *tx, line.product_id, tenant).await?;
        let expected: i64 = sqlx::query_scalar(
            "SELECT quantity FROM stock WHERE tenant_id = $1 AND branch_id = $2 AND product_id = $3",
        )
        .bind(tenant)
        .bind(input.branch_id)
        .bind(line.product_id)
        .fetch_optional(&mut *tx)
        .await?
        .unwrap_or(0);
        sqlx::query(
            "INSERT INTO stocktake_items(tenant_id, stocktake_id, product_id, expected_quantity, counted_quantity)
             VALUES ($1, $2, $3, $4, $5)",
        )
        .bind(tenant)
        .bind(id)
        .bind(line.product_id)
        .bind(expected)
        .bind(line.counted_quantity)
        .execute(&mut *tx)
        .await?;
    }
    tx.commit().await?;
    Ok(reply(201, load_stocktake(&st.db, id, tenant).await?))
}

pub async fn list_stocktakes(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let status = p.str("status");
    let (limit, offset) = p.page(50, 200);
    p.check()?;
    if !matches!(status.as_str(), "" | "draft" | "applied" | "cancelled") {
        return Err(err(400, "invalid stocktake status"));
    }
    let mut wh = Where::default();
    wh.add("tenant_id = ?", args![me.tenant_id]);
    if !status.is_empty() {
        wh.add("status = ?", args![status]);
    }
    let mut q = Q::new("SELECT id FROM stocktakes");
    q.filter(&wh)
        .push(" ORDER BY id DESC LIMIT ? OFFSET ?", args![limit, offset]);
    let ids: Vec<(i64,)> = q.all(&st.db).await?;
    let mut out = Vec::with_capacity(ids.len());
    for (id,) in ids {
        out.push(load_stocktake(&st.db, id, me.tenant_id).await?);
    }
    Ok(reply(200, out))
}

pub async fn get_stocktake(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    Ok(reply(200, load_stocktake(&st.db, id, me.tenant_id).await?))
}

pub async fn apply_stocktake(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    let tenant = me.tenant_id;
    let mut tx = st.db.begin().await?;
    // Claim the draft in this transaction so concurrent applies cannot both adjust stock.
    let claimed = sqlx::query("UPDATE stocktakes SET status = 'applied', applied_at = $1 WHERE id = $2 AND tenant_id = $3 AND status = 'draft'")
        .bind(now_ts())
        .bind(id)
        .bind(tenant)
        .execute(&mut *tx)
        .await?
        .rows_affected();
    if claimed == 0 {
        let exists = sqlx::query("SELECT 1 FROM stocktakes WHERE id = $1 AND tenant_id = $2")
            .bind(id)
            .bind(tenant)
            .fetch_optional(&mut *tx)
            .await?;
        return Err(if exists.is_none() {
            err(404, "stocktake not found")
        } else {
            err(409, "only draft stocktakes can be applied")
        });
    }
    let (branch, number): (i64, String) =
        sqlx::query_as("SELECT branch_id, count_number FROM stocktakes WHERE id = $1 AND tenant_id = $2")
            .bind(id)
            .bind(tenant)
            .fetch_one(&mut *tx)
            .await?;
    let lines: Vec<(i64, i64)> = sqlx::query_as("SELECT product_id, counted_quantity FROM stocktake_items WHERE tenant_id = $1 AND stocktake_id = $2 ORDER BY id")
        .bind(tenant)
        .bind(id)
        .fetch_all(&mut *tx)
        .await?;
    for (product, counted) in lines {
        let current: i64 = sqlx::query_scalar(
            "SELECT quantity FROM stock WHERE tenant_id = $1 AND branch_id = $2 AND product_id = $3",
        )
        .bind(tenant)
        .bind(branch)
        .bind(product)
        .fetch_optional(&mut *tx)
        .await?
        .unwrap_or(0);
        let delta = counted - current;
        sqlx::query("UPDATE stocktake_items SET expected_quantity = $1 WHERE tenant_id = $2 AND stocktake_id = $3 AND product_id = $4")
            .bind(current)
            .bind(tenant)
            .bind(id)
            .bind(product)
            .execute(&mut *tx)
            .await?;
        if delta != 0 {
            change_stock(
                &mut tx,
                tenant,
                branch,
                product,
                delta,
                "stocktake_adjust",
                &number,
                Some("Physical stocktake variance"),
            )
            .await?;
        }
    }
    tx.commit().await?;
    Ok(reply(200, load_stocktake(&st.db, id, tenant).await?))
}

pub async fn cancel_stocktake(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    let tenant = me.tenant_id;
    let n =
        sqlx::query("UPDATE stocktakes SET status = 'cancelled' WHERE id = $1 AND tenant_id = $2 AND status = 'draft'")
            .bind(id)
            .bind(tenant)
            .execute(&st.db)
            .await?
            .rows_affected();
    if n == 0 {
        load_stocktake(&st.db, id, tenant).await?;
        return Err(err(409, "only draft stocktakes can be cancelled"));
    }
    Ok(reply(200, load_stocktake(&st.db, id, tenant).await?))
}
