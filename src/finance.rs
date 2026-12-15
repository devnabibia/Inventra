//! Expenses, financial summary, sales/stock reports and CSV exports.

#![allow(clippy::type_complexity)]

use crate::args;
use crate::auth::Authed;
use crate::catalog::active_branch;
use crate::error::{err, ApiResult};
use crate::state::AppState;
use crate::util::*;
use axum::extract::State;
use axum::http::{header, StatusCode};
use axum::response::{IntoResponse, Response};
use chrono::NaiveDate;
use serde::{Deserialize, Serialize};
use serde_json::json;
use sqlx::{FromRow, PgPool};

// ================================================================ Expenses

#[derive(Serialize, FromRow)]
pub struct Expense {
    id: i64,
    branch_id: Option<i64>,
    branch_name: Option<String>,
    category: String,
    description: String,
    #[serde(rename = "amount", serialize_with = "ser_money")]
    amount_cents: i64,
    spent_at: String,
    created_at: String,
    voided_at: Option<String>,
}

const EXPENSE_SELECT: &str =
    "SELECT e.id, e.branch_id, b.name AS branch_name, e.category, e.description, e.amount_cents,
    e.spent_at, e.created_at, e.voided_at
    FROM expenses e LEFT JOIN branches b ON b.id = e.branch_id AND b.tenant_id = e.tenant_id";

async fn get_expense(db: &PgPool, id: i64, tenant: i64) -> ApiResult<Expense> {
    sqlx::query_as(&format!("{EXPENSE_SELECT} WHERE e.id = $1 AND e.tenant_id = $2"))
        .bind(id)
        .bind(tenant)
        .fetch_optional(db)
        .await?
        .ok_or_else(|| err(404, "expense not found"))
}

#[derive(Deserialize, Default)]
#[serde(default, deny_unknown_fields)]
pub struct ExpenseIn {
    branch_id: Option<i64>,
    category: String,
    description: String,
    amount: f64,
    spent_at: String,
}

pub async fn create_expense(
    State(st): State<AppState>,
    Authed(me): Authed,
    Js(input): Js<ExpenseIn>,
) -> ApiResult<Response> {
    let (category, description) = (input.category.trim(), input.description.trim());
    if category.is_empty() || category.len() > 60 {
        return Err(err(422, "expense category is required (max 60 characters)"));
    }
    if description.is_empty() || description.len() > 500 {
        return Err(err(422, "description is required (max 500 characters)"));
    }
    if !valid_money(input.amount) || input.amount <= 0.0 {
        return Err(err(422, "amount must be greater than zero"));
    }
    let spent = if input.spent_at.is_empty() {
        now_ts()
    } else {
        let d = NaiveDate::parse_from_str(&input.spent_at, "%Y-%m-%d")
            .map_err(|_| err(422, "spent_at must use YYYY-MM-DD"))?;
        ts(d.and_hms_opt(0, 0, 0).expect("midnight").and_utc())
    };
    if let Some(b) = input.branch_id {
        if b < 1 {
            return Err(err(422, "branch_id must be positive"));
        }
        active_branch(&st.db, b, me.tenant_id).await?;
    }
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO expenses(tenant_id, branch_id, category, description, amount_cents, spent_at, created_at)
         VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id",
    )
    .bind(me.tenant_id)
    .bind(input.branch_id)
    .bind(category)
    .bind(description)
    .bind(to_cents(input.amount))
    .bind(spent)
    .bind(now_ts())
    .fetch_one(&st.db)
    .await?;
    Ok(reply(201, get_expense(&st.db, id, me.tenant_id).await?))
}

pub async fn list_expenses(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let branch = p.id("branch_id");
    let category = p.str("category");
    let include_voided = p.boolean("include_voided", false);
    let (lo, hi) = p.date_range();
    let (limit, offset) = p.page(50, 500);
    p.check()?;
    let mut wh = Where::default();
    wh.add("e.tenant_id = ?", args![me.tenant_id]);
    wh.add("e.spent_at >= ? AND e.spent_at < ?", args![lo, hi]);
    wh.opt_id("e.branch_id", branch);
    if !category.is_empty() {
        wh.add("e.category = ?", args![category]);
    }
    if !include_voided {
        wh.add("e.voided_at IS NULL", vec![]);
    }
    let mut q = Q::new(EXPENSE_SELECT);
    q.filter(&wh).push(
        " ORDER BY e.spent_at DESC, e.id DESC LIMIT ? OFFSET ?",
        args![limit, offset],
    );
    let out: Vec<Expense> = q.all(&st.db).await?;
    Ok(reply(200, out))
}

pub async fn void_expense(State(st): State<AppState>, Authed(me): Authed, Id(id): Id) -> ApiResult<Response> {
    let n = sqlx::query("UPDATE expenses SET voided_at = $1 WHERE id = $2 AND tenant_id = $3 AND voided_at IS NULL")
        .bind(now_ts())
        .bind(id)
        .bind(me.tenant_id)
        .execute(&st.db)
        .await?
        .rows_affected();
    if n == 0 {
        get_expense(&st.db, id, me.tenant_id).await?;
        return Err(err(409, "expense is already voided"));
    }
    Ok(reply(200, get_expense(&st.db, id, me.tenant_id).await?))
}

async fn scalar_i64(db: &PgPool, q: Q) -> ApiResult<i64> {
    Ok(q.opt::<(i64,), _>(db).await?.map_or(0, |r| r.0))
}

pub async fn financial_summary(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let branch = p.id("branch_id");
    let (lo, hi) = p.date_range();
    p.check()?;
    let t = me.tenant_id;

    let mut w = Where::default();
    w.add(
        "tenant_id = ? AND status = 'completed' AND created_at >= ? AND created_at < ?",
        args![t, lo.clone(), hi.clone()],
    );
    w.opt_id("branch_id", branch);
    let mut q = Q::new("SELECT COALESCE(SUM(total_cents), 0)::BIGINT, COUNT(*) FROM sales");
    q.filter(&w);
    let (revenue, orders): (i64, i64) = q.opt(&st.db).await?.unwrap_or((0, 0));

    let mut w = Where::default();
    w.add(
        "s.tenant_id = ? AND s.status = 'completed' AND s.created_at >= ? AND s.created_at < ?",
        args![t, lo.clone(), hi.clone()],
    );
    w.opt_id("s.branch_id", branch);
    let mut q = Q::new("SELECT COALESCE(SUM(si.quantity * si.unit_cost_cents), 0)::BIGINT FROM sale_items si JOIN sales s ON s.id = si.sale_id AND s.tenant_id = si.tenant_id");
    q.filter(&w);
    let cost = scalar_i64(&st.db, q).await?;

    let mut w = Where::default();
    w.add(
        "tenant_id = ? AND voided_at IS NULL AND spent_at >= ? AND spent_at < ?",
        args![t, lo.clone(), hi.clone()],
    );
    w.opt_id("branch_id", branch);
    let mut q = Q::new("SELECT COALESCE(SUM(amount_cents), 0)::BIGINT, COUNT(*) FROM expenses");
    q.filter(&w);
    let (expenses, expense_count): (i64, i64) = q.opt(&st.db).await?.unwrap_or((0, 0));

    let mut w = Where::default();
    w.add(
        "tenant_id = ? AND created_at >= ? AND created_at < ?",
        args![t, lo.clone(), hi.clone()],
    );
    w.opt_id("branch_id", branch);
    let mut q = Q::new("SELECT COALESCE(SUM(refund_cents), 0)::BIGINT FROM sale_returns");
    q.filter(&w);
    let refunds = scalar_i64(&st.db, q).await?;

    let mut w = Where::default();
    w.add(
        "sr.tenant_id = ? AND sr.restock = 1 AND sr.created_at >= ? AND sr.created_at < ?",
        args![t, lo.clone(), hi.clone()],
    );
    w.opt_id("sr.branch_id", branch);
    let mut q = Q::new("SELECT COALESCE(SUM(ri.quantity * ri.unit_cost_cents), 0)::BIGINT FROM sale_return_items ri JOIN sale_returns sr ON sr.id = ri.return_id AND sr.tenant_id = ri.tenant_id");
    q.filter(&w);
    let returned_cost = scalar_i64(&st.db, q).await?;

    let (revenue, cost) = (revenue - refunds, cost - returned_cost);
    let gross = revenue - cost;
    Ok(reply(
        200,
        json!({
            "date_from": lo, "date_to": hi, "orders": orders, "revenue": money(revenue),
            "cost_of_goods": money(cost), "gross_profit": money(gross), "refunds": money(refunds),
            "expenses": money(expenses), "net_profit": money(gross - expenses), "expense_count": expense_count,
        }),
    ))
}

// ================================================================ Reports

// Aggregates over completed sales only, computed in integer cents.
// SUM over BIGINT yields NUMERIC in PostgreSQL, so every aggregate is cast back.
const UNITS: &str = "COALESCE(SUM(si.quantity), 0)::BIGINT";
const REV: &str = "COALESCE(SUM(si.quantity * si.unit_price_cents), 0)::BIGINT";
const COGS: &str = "COALESCE(SUM(si.quantity * si.unit_cost_cents), 0)::BIGINT";

#[derive(Serialize, FromRow)]
struct SummaryRow {
    period: String,
    orders: i64,
    units_sold: i64,
    #[serde(rename = "revenue", serialize_with = "ser_money")]
    revenue_cents: i64,
    #[serde(rename = "cogs", serialize_with = "ser_money")]
    cogs_cents: i64,
    #[serde(rename = "profit", serialize_with = "ser_money")]
    profit_cents: i64,
}

pub async fn sales_summary(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let branch = p.id("branch_id");
    let (lo, hi) = p.date_range();
    let group_by = p.enum_("group_by", "day", &["day", "month"]);
    p.check()?;
    // Whitelisted literal, never user input.
    let format = if group_by == "month" { "YYYY-MM" } else { "YYYY-MM-DD" };
    let mut wh = Where::default();
    wh.add(
        "s.tenant_id = ? AND si.tenant_id = ?",
        args![me.tenant_id, me.tenant_id],
    );
    wh.add("s.status = 'completed'", vec![]);
    wh.add("s.created_at >= ? AND s.created_at < ?", args![lo, hi]);
    wh.opt_id("s.branch_id", branch);
    let mut q = Q::new(&format!(
        "SELECT to_char(s.created_at::timestamp, '{format}') AS period, COUNT(DISTINCT s.id) AS orders, {UNITS} AS units_sold,
                {REV} AS revenue_cents, {COGS} AS cogs_cents, ({REV} - {COGS}) AS profit_cents
         FROM sales s JOIN sale_items si ON si.sale_id = s.id"
    ));
    q.filter(&wh).push(" GROUP BY 1 ORDER BY 1", vec![]);
    let series: Vec<SummaryRow> = q.all(&st.db).await?;

    let orders: i64 = series.iter().map(|r| r.orders).sum();
    let revenue: i64 = series.iter().map(|r| r.revenue_cents).sum();
    let cogs: i64 = series.iter().map(|r| r.cogs_cents).sum();
    let avg = if orders > 0 {
        (revenue as f64 / orders as f64).round() / 100.0
    } else {
        0.0
    };
    Ok(reply(
        200,
        json!({
            "totals": { "orders": orders, "revenue": money(revenue), "profit": money(revenue - cogs), "avg_order_value": avg },
            "series": series,
        }),
    ))
}

#[derive(Serialize, FromRow)]
struct TopProduct {
    product_id: i64,
    sku: String,
    name: String,
    units_sold: i64,
    #[serde(rename = "revenue", serialize_with = "ser_money")]
    revenue_cents: i64,
    #[serde(rename = "profit", serialize_with = "ser_money")]
    profit_cents: i64,
}

pub async fn top_products(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let branch = p.id("branch_id");
    let (lo, hi) = p.date_range();
    let by = p.enum_("by", "revenue", &["revenue", "units", "profit"]);
    let limit = if p.str("limit").is_empty() {
        10
    } else {
        p.page(10, 100).0
    };
    p.check()?;
    let order_by = match by.as_str() {
        "units" => UNITS.to_string(),
        "profit" => format!("({REV} - {COGS})"),
        _ => REV.to_string(),
    };
    let mut wh = Where::default();
    wh.add(
        "s.tenant_id = ? AND si.tenant_id = ? AND p.tenant_id = ?",
        args![me.tenant_id, me.tenant_id, me.tenant_id],
    );
    wh.add("s.status = 'completed'", vec![]);
    wh.add("s.created_at >= ? AND s.created_at < ?", args![lo, hi]);
    wh.opt_id("s.branch_id", branch);
    let mut q = Q::new(&format!(
        "SELECT p.id AS product_id, p.sku, p.name, {UNITS} AS units_sold, {REV} AS revenue_cents, ({REV} - {COGS}) AS profit_cents
         FROM products p JOIN sale_items si ON si.product_id = p.id JOIN sales s ON s.id = si.sale_id"
    ));
    q.filter(&wh).push(
        &format!(" GROUP BY p.id ORDER BY {order_by} DESC, p.id LIMIT ?"),
        args![limit],
    );
    let out: Vec<TopProduct> = q.all(&st.db).await?;
    Ok(reply(200, out))
}

#[derive(Serialize, FromRow)]
struct BranchPerformance {
    branch_id: i64,
    code: String,
    name: String,
    orders: i64,
    #[serde(rename = "revenue", serialize_with = "ser_money")]
    revenue_cents: i64,
    #[serde(rename = "profit", serialize_with = "ser_money")]
    profit_cents: i64,
}

/// Ranks every branch (including those without sales) by revenue.
pub async fn branch_performance(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let (lo, hi) = p.date_range();
    p.check()?;
    let out: Vec<BranchPerformance> = Q::new(&format!(
        "SELECT b.id AS branch_id, b.code, b.name, COUNT(DISTINCT s.id) AS orders, {REV} AS revenue_cents, ({REV} - {COGS}) AS profit_cents
         FROM branches b
         LEFT JOIN sales s ON s.branch_id = b.id AND s.status = 'completed'
              AND s.created_at >= ? AND s.created_at < ? AND s.tenant_id = b.tenant_id
         LEFT JOIN sale_items si ON si.sale_id = s.id AND si.tenant_id = b.tenant_id
         WHERE b.tenant_id = ?
         GROUP BY b.id ORDER BY {REV} DESC, b.name"
    ))
    .tap(args![lo, hi, me.tenant_id])
    .all(&st.db)
    .await?;
    Ok(reply(200, out))
}

#[derive(Serialize, FromRow)]
struct LowStockRow {
    branch_id: i64,
    branch: String,
    product_id: i64,
    sku: String,
    product: String,
    quantity: i64,
    reorder_level: i64,
    /// Tops stock up to twice the reorder level.
    suggested_reorder: i64,
}

pub async fn low_stock(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let branch = p.id("branch_id");
    p.check()?;
    let mut wh = Where::default();
    wh.add(
        "s.tenant_id = ? AND p.tenant_id = ? AND b.tenant_id = ?",
        args![me.tenant_id, me.tenant_id, me.tenant_id],
    );
    wh.add("s.quantity <= p.reorder_level", vec![]);
    wh.add("p.is_active = 1", vec![]);
    wh.opt_id("b.id", branch);
    let mut q = Q::new(
        "SELECT b.id AS branch_id, b.name AS branch, p.id AS product_id, p.sku, p.name AS product, s.quantity, p.reorder_level,
                GREATEST(p.reorder_level * 2 - s.quantity, 0) AS suggested_reorder
         FROM stock s JOIN branches b ON b.id = s.branch_id JOIN products p ON p.id = s.product_id",
    );
    q.filter(&wh).push(" ORDER BY s.quantity, p.name", vec![]);
    let out: Vec<LowStockRow> = q.all(&st.db).await?;
    Ok(reply(200, out))
}

#[derive(Serialize, FromRow)]
struct ValuationRow {
    branch_id: i64,
    branch: String,
    units: i64,
    #[serde(rename = "cost_value", serialize_with = "ser_money")]
    cost_cents: i64,
    #[serde(rename = "retail_value", serialize_with = "ser_money")]
    retail_cents: i64,
}

pub async fn inventory_valuation(State(st): State<AppState>, Authed(me): Authed) -> ApiResult<Response> {
    let t = me.tenant_id;
    let rows: Vec<ValuationRow> = sqlx::query_as(
        "SELECT b.id AS branch_id, b.name AS branch,
                COALESCE(SUM(s.quantity), 0)::BIGINT AS units,
                COALESCE(SUM(s.quantity * p.cost_price_cents), 0)::BIGINT AS cost_cents,
                COALESCE(SUM(s.quantity * p.unit_price_cents), 0)::BIGINT AS retail_cents
         FROM branches b
         LEFT JOIN stock s ON s.branch_id = b.id AND s.tenant_id = $1
         LEFT JOIN products p ON p.id = s.product_id AND p.tenant_id = $1
         WHERE b.tenant_id = $1 GROUP BY b.id ORDER BY b.name",
    )
    .bind(t)
    .fetch_all(&st.db)
    .await?;
    let units: i64 = rows.iter().map(|r| r.units).sum();
    let cost: i64 = rows.iter().map(|r| r.cost_cents).sum();
    let retail: i64 = rows.iter().map(|r| r.retail_cents).sum();
    Ok(reply(
        200,
        json!({ "branches": rows, "totals": { "units": units, "cost_value": money(cost), "retail_value": money(retail) } }),
    ))
}

// ================================================================ CSV exports

fn csv_response(filename: &str, rows: Vec<Vec<String>>) -> ApiResult<Response> {
    let mut w = csv::Writer::from_writer(Vec::new());
    for row in rows {
        w.write_record(row).map_err(crate::error::ApiError::internal)?;
    }
    let body = w.into_inner().map_err(crate::error::ApiError::internal)?;
    Ok((
        StatusCode::OK,
        [
            (header::CONTENT_TYPE, "text/csv; charset=utf-8".to_string()),
            (
                header::CONTENT_DISPOSITION,
                format!("attachment; filename=\"{filename}\""),
            ),
            (header::CACHE_CONTROL, "no-store".to_string()),
        ],
        body,
    )
        .into_response())
}

fn s(v: &str) -> String {
    v.to_string()
}

pub async fn export_sales_csv(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let branch = p.id("branch_id");
    let (lo, hi) = p.date_range();
    p.check()?;
    let mut wh = Where::default();
    wh.add(
        "s.tenant_id = ? AND s.created_at >= ? AND s.created_at < ?",
        args![me.tenant_id, lo, hi],
    );
    wh.opt_id("s.branch_id", branch);
    let mut q = Q::new(
        "SELECT s.id, COALESCE(b.name, '') AS branch, COALESCE(s.customer, '') AS customer, s.status, s.total_cents, s.created_at
         FROM sales s LEFT JOIN branches b ON b.id = s.branch_id AND b.tenant_id = s.tenant_id",
    );
    q.filter(&wh).push(" ORDER BY s.id DESC", vec![]);
    let rows: Vec<(i64, String, String, String, i64, String)> = q.all(&st.db).await?;
    let mut out = vec![["sale_id", "branch", "customer", "status", "total_kes", "created_at"]
        .map(s)
        .to_vec()];
    for (id, branch, customer, status, cents, created) in rows {
        out.push(vec![
            id.to_string(),
            csv_safe(&branch),
            csv_safe(&customer),
            status,
            format!("{:.2}", money(cents)),
            created,
        ]);
    }
    csv_response("inventra-sales.csv", out)
}

pub async fn export_stock_csv(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let branch = p.id("branch_id");
    p.check()?;
    let mut wh = Where::default();
    wh.add(
        "st.tenant_id = ? AND p.tenant_id = ? AND b.tenant_id = ?",
        args![me.tenant_id, me.tenant_id, me.tenant_id],
    );
    wh.opt_id("st.branch_id", branch);
    let mut q = Q::new(
        "SELECT b.name, p.sku, p.name, st.quantity, p.reorder_level, p.cost_price_cents, p.unit_price_cents
         FROM stock st JOIN branches b ON b.id = st.branch_id JOIN products p ON p.id = st.product_id",
    );
    q.filter(&wh).push(" ORDER BY b.name, p.name", vec![]);
    let rows: Vec<(String, String, String, i64, i64, i64, i64)> = q.all(&st.db).await?;
    let mut out = vec![[
        "branch",
        "sku",
        "product",
        "quantity",
        "reorder_level",
        "cost_value_kes",
        "retail_value_kes",
    ]
    .map(s)
    .to_vec()];
    for (branch, sku, name, qty, reorder, cost, price) in rows {
        out.push(vec![
            csv_safe(&branch),
            csv_safe(&sku),
            csv_safe(&name),
            qty.to_string(),
            reorder.to_string(),
            format!("{:.2}", money(cost * qty)),
            format!("{:.2}", money(price * qty)),
        ]);
    }
    csv_response("inventra-stock.csv", out)
}

pub async fn export_expenses_csv(State(st): State<AppState>, Authed(me): Authed, mut p: Params) -> ApiResult<Response> {
    let branch = p.id("branch_id");
    let (lo, hi) = p.date_range();
    let include_voided = p.boolean("include_voided", true);
    p.check()?;
    let mut wh = Where::default();
    wh.add(
        "e.tenant_id = ? AND e.spent_at >= ? AND e.spent_at < ?",
        args![me.tenant_id, lo, hi],
    );
    wh.opt_id("e.branch_id", branch);
    if !include_voided {
        wh.add("e.voided_at IS NULL", vec![]);
    }
    let mut q = Q::new(
        "SELECT e.id, COALESCE(b.name, '') AS branch, e.category, e.description, e.amount_cents, e.spent_at, e.voided_at
         FROM expenses e LEFT JOIN branches b ON b.id = e.branch_id AND b.tenant_id = e.tenant_id",
    );
    q.filter(&wh).push(" ORDER BY e.spent_at DESC, e.id DESC", vec![]);
    let rows: Vec<(i64, String, String, String, i64, String, Option<String>)> = q.all(&st.db).await?;
    let mut out = vec![[
        "expense_id",
        "branch",
        "category",
        "description",
        "amount_kes",
        "spent_at",
        "status",
    ]
    .map(s)
    .to_vec()];
    for (id, branch, category, description, cents, spent, voided) in rows {
        out.push(vec![
            id.to_string(),
            csv_safe(&branch),
            csv_safe(&category),
            csv_safe(&description),
            format!("{:.2}", money(cents)),
            spent,
            if voided.is_some() {
                "voided".into()
            } else {
                "active".into()
            },
        ]);
    }
    csv_response("inventra-expenses.csv", out)
}
