//! Branches and products.

use crate::args;
use crate::auth::Authed;
use crate::error::{err, ApiResult};
use crate::state::AppState;
use crate::util::*;
use axum::extract::State;
use axum::http::StatusCode;
use axum::response::{IntoResponse, Response};
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, PgExecutor};

// ================================================================ Branches

#[derive(Serialize, FromRow, Clone)]
pub struct Branch {
    pub id: i64,
    pub code: String,
    pub name: String,
    pub address: Option<String>,
    pub is_active: bool,
}

const BRANCH_COLS: &str = "id, code, name, address, (is_active = 1) AS is_active";

pub async fn get_branch(ex: impl PgExecutor<'_>, id: i64, tenant: i64) -> ApiResult<Branch> {
    sqlx::query_as(&format!(
        "SELECT {BRANCH_COLS} FROM branches WHERE id = $1 AND tenant_id = $2"
    ))
    .bind(id)
    .bind(tenant)
    .fetch_optional(ex)
    .await?
    .ok_or_else(|| err(404, format!("branch {id} not found")))
}

pub async fn active_branch(ex: impl PgExecutor<'_>, id: i64, tenant: i64) -> ApiResult<Branch> {
    let b = get_branch(ex, id, tenant).await?;
    if !b.is_active {
        return Err(err(409, format!("branch {id} is inactive")));
    }
    Ok(b)
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct BranchIn {
    code: String,
    name: String,
    address: Option<String>,
}

pub async fn create_branch(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(mut input): Js<BranchIn>,
) -> ApiResult<Response> {
    input.code = input.code.trim().to_string();
    input.name = input.name.trim().to_string();
    if input.code.is_empty() || input.code.len() > 20 {
        return Err(err(422, "code is required (max 20 characters)"));
    }
    if input.name.is_empty() {
        return Err(err(422, "name is required"));
    }
    let id: i64 =
        sqlx::query_scalar("INSERT INTO branches(code, name, address, tenant_id) VALUES ($1, $2, $3, $4) RETURNING id")
            .bind(&input.code)
            .bind(&input.name)
            .bind(&input.address)
            .bind(me.tenant_id)
            .fetch_one(&st.db)
            .await?;
    Ok(reply(201, get_branch(&st.db, id, me.tenant_id).await?))
}

pub async fn list_branches(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let active_only = p.boolean("active_only", false);
    p.check()?;
    let mut wh = Where::default();
    wh.add("tenant_id = ?", args![me.tenant_id]);
    if active_only {
        wh.add("is_active = 1", vec![]);
    }
    let mut q = Q::new(&format!("SELECT {BRANCH_COLS} FROM branches"));
    q.filter(&wh).push(" ORDER BY name", vec![]);
    let out: Vec<Branch> = q.all(&st.db).await?;
    Ok(reply(200, out))
}

pub async fn get_branch_h(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    Ok(reply(200, get_branch(&st.db, id, me.tenant_id).await?))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct BranchPatch {
    name: Option<String>,
    address: Option<String>,
    is_active: Option<bool>,
}

pub async fn update_branch(
    State(st): State<AppState>,
    Authed(me): Authed,
    Id(id): Id,
    Js(input): Js<BranchPatch>,
) -> ApiResult<Response> {
    get_branch(&st.db, id, me.tenant_id).await?;
    let mut set = Setter::default();
    if let Some(name) = &input.name {
        let name = name.trim();
        if name.is_empty() {
            return Err(err(422, "name cannot be empty"));
        }
        set.add("name", name);
    }
    if let Some(address) = input.address {
        set.add("address", address);
    }
    if let Some(active) = input.is_active {
        set.add("is_active", bool_int(active));
    }
    set.apply(&st.db, "branches", id, me.tenant_id).await?;
    Ok(reply(200, get_branch(&st.db, id, me.tenant_id).await?))
}

// ================================================================ Products

/// Prices are exposed as decimals but stored as integer cents.
#[derive(Serialize, FromRow, Clone)]
pub struct Product {
    pub id: i64,
    pub sku: String,
    pub barcode: Option<String>,
    pub name: String,
    pub category: Option<String>,
    #[serde(rename = "unit_price", serialize_with = "ser_money")]
    pub unit_price_cents: i64,
    #[serde(rename = "cost_price", serialize_with = "ser_money")]
    pub cost_price_cents: i64,
    pub reorder_level: i64,
    pub is_active: bool,
}

pub const PRODUCT_COLS: &str =
    "id, sku, barcode, name, category, unit_price_cents, cost_price_cents, reorder_level, (is_active = 1) AS is_active";

pub async fn get_product(ex: impl PgExecutor<'_>, id: i64, tenant: i64) -> ApiResult<Product> {
    sqlx::query_as(&format!(
        "SELECT {PRODUCT_COLS} FROM products WHERE id = $1 AND tenant_id = $2"
    ))
    .bind(id)
    .bind(tenant)
    .fetch_optional(ex)
    .await?
    .ok_or_else(|| err(404, format!("product {id} not found")))
}

pub async fn active_product(ex: impl PgExecutor<'_>, id: i64, tenant: i64) -> ApiResult<Product> {
    let p = get_product(ex, id, tenant).await?;
    if !p.is_active {
        return Err(err(409, format!("product {id} is inactive")));
    }
    Ok(p)
}

async fn ensure_barcode_available(
    ex: impl PgExecutor<'_>,
    tenant: i64,
    barcode: &str,
    except_id: i64,
) -> ApiResult<()> {
    let count: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM products WHERE tenant_id = $1 AND lower(barcode) = lower($2) AND id <> $3",
    )
    .bind(tenant)
    .bind(barcode)
    .bind(except_id)
    .fetch_one(ex)
    .await?;
    if count > 0 {
        return Err(err(409, "barcode is already assigned to another product"));
    }
    Ok(())
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct ProductIn {
    sku: String,
    barcode: Option<String>,
    name: String,
    category: Option<String>,
    unit_price: f64,
    cost_price: f64,
    reorder_level: Option<i64>,
}

pub async fn create_product(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(mut input): Js<ProductIn>,
) -> ApiResult<Response> {
    input.sku = input.sku.trim().to_string();
    input.name = input.name.trim().to_string();
    input.barcode = input.barcode.map(|b| b.trim().to_string()).filter(|b| !b.is_empty());
    let reorder = input.reorder_level.unwrap_or(10);
    if input.sku.is_empty() || input.sku.len() > 50 {
        return Err(err(422, "sku is required (max 50 characters)"));
    }
    if input.name.is_empty() {
        return Err(err(422, "name is required"));
    }
    if input.barcode.as_ref().is_some_and(|b| b.len() > 100) {
        return Err(err(422, "barcode must be at most 100 characters"));
    }
    if !valid_money(input.unit_price) || !valid_money(input.cost_price) {
        return Err(err(422, "unit_price and cost_price must be >= 0"));
    }
    if reorder < 0 {
        return Err(err(422, "reorder_level must be >= 0"));
    }
    if let Some(barcode) = &input.barcode {
        ensure_barcode_available(&st.db, me.tenant_id, barcode, 0).await?;
    }
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO products(sku, barcode, name, category, unit_price_cents, cost_price_cents, reorder_level, tenant_id)
         VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id",
    )
    .bind(&input.sku)
    .bind(&input.barcode)
    .bind(&input.name)
    .bind(&input.category)
    .bind(to_cents(input.unit_price))
    .bind(to_cents(input.cost_price))
    .bind(reorder)
    .bind(me.tenant_id)
    .fetch_one(&st.db)
    .await?;
    Ok(reply(201, get_product(&st.db, id, me.tenant_id).await?))
}

pub async fn list_products(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let (q, category) = (p.str("q"), p.str("category"));
    let active_only = p.boolean("active_only", true);
    let (limit, offset) = p.page(50, 500);
    p.check()?;
    let mut wh = Where::default();
    wh.add("tenant_id = ?", args![me.tenant_id]);
    if !q.is_empty() {
        let like = format!("%{}%", escape_like(&q));
        wh.add(
            r"(name ILIKE ? ESCAPE '\' OR sku ILIKE ? ESCAPE '\' OR barcode ILIKE ? ESCAPE '\')",
            args![like.clone(), like.clone(), like],
        );
    }
    if !category.is_empty() {
        wh.add("category = ?", args![category]);
    }
    if active_only {
        wh.add("is_active = 1", vec![]);
    }
    let mut query = Q::new(&format!("SELECT {PRODUCT_COLS} FROM products"));
    query
        .filter(&wh)
        .push(" ORDER BY name LIMIT ? OFFSET ?", args![limit, offset]);
    let out: Vec<Product> = query.all(&st.db).await?;
    Ok(reply(200, out))
}

pub async fn get_product_h(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    Ok(reply(200, get_product(&st.db, id, me.tenant_id).await?))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct ProductPatch {
    name: Option<String>,
    barcode: Option<String>,
    category: Option<String>,
    unit_price: Option<f64>,
    cost_price: Option<f64>,
    reorder_level: Option<i64>,
    is_active: Option<bool>,
}

pub async fn update_product(
    State(st): State<AppState>,
    Authed(me): Authed,
    Id(id): Id,
    Js(input): Js<ProductPatch>,
) -> ApiResult<Response> {
    get_product(&st.db, id, me.tenant_id).await?;
    let mut set = Setter::default();
    if let Some(name) = &input.name {
        let name = name.trim();
        if name.is_empty() {
            return Err(err(422, "name cannot be empty"));
        }
        set.add("name", name);
    }
    if let Some(barcode) = &input.barcode {
        let value = barcode.trim();
        if value.len() > 100 {
            return Err(err(422, "barcode must be at most 100 characters"));
        }
        if value.is_empty() {
            set.add("barcode", Option::<String>::None);
        } else {
            ensure_barcode_available(&st.db, me.tenant_id, value, id).await?;
            set.add("barcode", value);
        }
    }
    if let Some(category) = input.category {
        set.add("category", category);
    }
    if let Some(price) = input.unit_price {
        if !valid_money(price) {
            return Err(err(422, "unit_price must be >= 0"));
        }
        set.add("unit_price_cents", to_cents(price));
    }
    if let Some(cost) = input.cost_price {
        if !valid_money(cost) {
            return Err(err(422, "cost_price must be >= 0"));
        }
        set.add("cost_price_cents", to_cents(cost));
    }
    if let Some(level) = input.reorder_level {
        if level < 0 {
            return Err(err(422, "reorder_level must be >= 0"));
        }
        set.add("reorder_level", level);
    }
    if let Some(active) = input.is_active {
        set.add("is_active", bool_int(active));
    }
    set.apply(&st.db, "products", id, me.tenant_id).await?;
    Ok(reply(200, get_product(&st.db, id, me.tenant_id).await?))
}

/// Soft delete, so historical sales keep their product reference.
pub async fn deactivate_product(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    get_product(&st.db, id, me.tenant_id).await?;
    sqlx::query("UPDATE products SET is_active = 0 WHERE id = $1 AND tenant_id = $2")
        .bind(id)
        .bind(me.tenant_id)
        .execute(&st.db)
        .await?;
    Ok(StatusCode::NO_CONTENT.into_response())
}
