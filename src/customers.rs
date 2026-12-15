//! Customer directory linked to sales.

use crate::args;
use crate::auth::Authed;
use crate::error::{err, ApiResult};
use crate::sales::{load_sales, SALE_COLS};
use crate::state::AppState;
use crate::util::*;
use axum::extract::State;
use axum::response::Response;
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, PgExecutor};

#[derive(Serialize, FromRow)]
pub struct Customer {
    pub id: i64,
    pub name: String,
    pub phone: Option<String>,
    pub email: Option<String>,
    pub address: Option<String>,
    pub tax_number: Option<String>,
    pub notes: Option<String>,
    pub is_active: bool,
    pub sales_count: i64,
    #[serde(rename = "total_spent", serialize_with = "ser_money")]
    pub total_spent_cents: i64,
    pub created_at: String,
    pub updated_at: String,
}

pub async fn get_customer(ex: impl PgExecutor<'_>, id: i64, tenant: i64) -> ApiResult<Customer> {
    sqlx::query_as(
        "SELECT id, name, phone, email, address, tax_number, notes, (is_active = 1) AS is_active,
                0::BIGINT AS sales_count, 0::BIGINT AS total_spent_cents, created_at, updated_at
         FROM customers WHERE id = $1 AND tenant_id = $2",
    )
    .bind(id)
    .bind(tenant)
    .fetch_optional(ex)
    .await?
    .ok_or_else(|| err(404, "customer not found"))
}

fn clean(v: Option<String>) -> Option<String> {
    v.map(|s| s.trim().to_string()).filter(|s| !s.is_empty())
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct CustomerIn {
    name: String,
    phone: Option<String>,
    email: Option<String>,
    address: Option<String>,
    tax_number: Option<String>,
    notes: Option<String>,
}

pub async fn create_customer(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(input): Js<CustomerIn>,
) -> ApiResult<Response> {
    let name = input.name.trim();
    if name.is_empty() || name.len() > 120 {
        return Err(err(422, "customer name is required (max 120 characters)"));
    }
    let now = now_ts();
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO customers(tenant_id, name, phone, email, address, tax_number, notes, is_active, created_at, updated_at)
         VALUES ($1, $2, $3, $4, $5, $6, $7, 1, $8, $8) RETURNING id",
    )
    .bind(me.tenant_id)
    .bind(name)
    .bind(clean(input.phone))
    .bind(clean(input.email))
    .bind(&input.address)
    .bind(&input.tax_number)
    .bind(&input.notes)
    .bind(&now)
    .fetch_one(&st.db)
    .await?;
    Ok(reply(201, get_customer(&st.db, id, me.tenant_id).await?))
}

pub async fn list_customers(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let q = p.str("q");
    let active = p.boolean("active_only", true);
    let (limit, offset) = p.page(50, 500);
    p.check()?;
    let mut wh = Where::default();
    wh.add("c.tenant_id = ?", args![me.tenant_id]);
    if !q.is_empty() {
        let like = format!("%{}%", escape_like(&q));
        wh.add(
            r"(c.name ILIKE ? ESCAPE '\' OR c.phone ILIKE ? ESCAPE '\' OR c.email ILIKE ? ESCAPE '\')",
            args![like.clone(), like.clone(), like],
        );
    }
    if active {
        wh.add("c.is_active = 1", vec![]);
    }
    let mut query = Q::new(
        "SELECT c.id, c.name, c.phone, c.email, c.address, c.tax_number, c.notes, (c.is_active = 1) AS is_active,
                COUNT(s.id) AS sales_count,
                COALESCE(SUM(CASE WHEN s.status = 'completed' THEN s.total_cents ELSE 0 END), 0)::BIGINT AS total_spent_cents,
                c.created_at, c.updated_at
         FROM customers c LEFT JOIN sales s ON s.customer_id = c.id AND s.tenant_id = c.tenant_id",
    );
    query
        .filter(&wh)
        .push(" GROUP BY c.id ORDER BY c.name LIMIT ? OFFSET ?", args![limit, offset]);
    let out: Vec<Customer> = query.all(&st.db).await?;
    Ok(reply(200, out))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct CustomerPatch {
    name: Option<String>,
    phone: Option<String>,
    email: Option<String>,
    address: Option<String>,
    tax_number: Option<String>,
    notes: Option<String>,
    is_active: Option<bool>,
}

pub async fn update_customer(
    State(st): State<AppState>,
    Authed(me): Authed,
    Id(id): Id,
    Js(input): Js<CustomerPatch>,
) -> ApiResult<Response> {
    get_customer(&st.db, id, me.tenant_id).await?;
    let mut set = Setter::default();
    if let Some(name) = &input.name {
        let v = name.trim();
        if v.is_empty() || v.len() > 120 {
            return Err(err(422, "customer name is required (max 120 characters)"));
        }
        set.add("name", v);
    }
    if let Some(v) = &input.phone {
        set.add("phone", nz(v.trim()));
    }
    if let Some(v) = &input.email {
        set.add("email", nz(v.trim()));
    }
    if let Some(v) = input.address {
        set.add("address", v);
    }
    if let Some(v) = input.tax_number {
        set.add("tax_number", v);
    }
    if let Some(v) = input.notes {
        set.add("notes", v);
    }
    if let Some(v) = input.is_active {
        set.add("is_active", bool_int(v));
    }
    set.add("updated_at", now_ts());
    set.apply(&st.db, "customers", id, me.tenant_id).await?;
    Ok(reply(200, get_customer(&st.db, id, me.tenant_id).await?))
}

pub async fn customer_sales(
    State(st): State<AppState>,
    Authed(me): Authed,
    Id(id): Id,
    mut p: Params,
) -> ApiResult<Response> {
    get_customer(&st.db, id, me.tenant_id).await?;
    let (limit, offset) = p.page(50, 500);
    p.check()?;
    let q = Q::new(&format!(
        "SELECT {SALE_COLS} FROM sales WHERE tenant_id = ? AND customer_id = ? ORDER BY id DESC LIMIT ? OFFSET ?"
    ))
    .tap(args![me.tenant_id, id, limit, offset]);
    Ok(reply(200, load_sales(&st.db, me.tenant_id, q).await?))
}
