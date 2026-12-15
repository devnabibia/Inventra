//! End-to-end API tests against a real PostgreSQL server.
//!
//! Set `INVENTRA_TEST_POSTGRES_URL` (any database on a server where the role may
//! CREATE DATABASE). Each test provisions its own throw-away database and applies
//! every file in `migrations/`. Without the variable the tests are skipped.

use axum::body::Body;
use axum::http::{Request, StatusCode};
use axum::Router;
use hmac::{Hmac, Mac};
use http_body_util::BodyExt;
use inventra::config::Config;
use inventra::routes::router;
use inventra::state::AppState;
use serde_json::{json, Value};
use sha2::Sha256;
use sqlx::postgres::PgPoolOptions;
use sqlx::PgPool;
use std::sync::atomic::{AtomicU32, Ordering};
use tower::ServiceExt;

static COUNTER: AtomicU32 = AtomicU32::new(1);

struct Ctx {
    app: Router,
    st: AppState,
    admin: PgPool,
    db_name: String,
}

struct Resp {
    status: u16,
    text: String,
    headers: axum::http::HeaderMap,
}
impl Resp {
    fn json(&self) -> Value {
        serde_json::from_str(&self.text).unwrap_or(Value::Null)
    }
}

impl Ctx {
    async fn new() -> Option<Ctx> {
        Self::with(|_| {}).await
    }

    async fn with(tweak: impl FnOnce(&mut Config)) -> Option<Ctx> {
        let base = std::env::var("INVENTRA_TEST_POSTGRES_URL").ok()?;
        let db_name = format!(
            "inventra_t_{}_{}",
            std::process::id(),
            COUNTER.fetch_add(1, Ordering::SeqCst)
        );
        let admin = PgPoolOptions::new()
            .max_connections(2)
            .connect(&base)
            .await
            .expect("connect admin");
        sqlx::query(&format!("CREATE DATABASE {db_name}"))
            .execute(&admin)
            .await
            .unwrap();

        let mut url = url::Url::parse(&base).unwrap();
        url.set_path(&format!("/{db_name}"));
        let pool = PgPoolOptions::new()
            .max_connections(20)
            .connect(url.as_str())
            .await
            .unwrap();
        let mut files: Vec<_> = std::fs::read_dir(concat!(env!("CARGO_MANIFEST_DIR"), "/migrations"))
            .unwrap()
            .map(|e| e.unwrap().path())
            .filter(|p| p.extension().is_some_and(|e| e == "sql"))
            .collect();
        files.sort();
        for f in files {
            sqlx::raw_sql(&std::fs::read_to_string(&f).unwrap())
                .execute(&pool)
                .await
                .unwrap_or_else(|e| panic!("{f:?}: {e}"));
        }
        let mut cfg = Config {
            platform_admin_emails: vec!["root@example.com".into()],
            ..Default::default()
        };
        tweak(&mut cfg);
        let st = AppState::new(pool, cfg);
        Some(Ctx {
            app: router(st.clone()),
            st,
            admin,
            db_name,
        })
    }

    async fn send(
        &self,
        method: &str,
        path: &str,
        token: Option<&str>,
        body: Option<Value>,
        extra: &[(&str, &str)],
    ) -> Resp {
        let mut b = Request::builder().method(method).uri(path);
        if let Some(t) = token {
            b = b.header("authorization", format!("Bearer {t}"));
        }
        let n = COUNTER.fetch_add(1, Ordering::SeqCst);
        if !extra.iter().any(|(k, _)| *k == "x-forwarded-for") {
            b = b.header("x-forwarded-for", format!("10.1.{}.{}", n / 250, n % 250 + 1));
        }
        for (k, v) in extra {
            b = b.header(*k, *v);
        }
        let body = match body {
            Some(v) => Body::from(v.to_string()),
            None => Body::empty(),
        };
        let resp = self.app.clone().oneshot(b.body(body).unwrap()).await.unwrap();
        let (parts, body) = resp.into_parts();
        let bytes = body.collect().await.unwrap().to_bytes();
        Resp {
            status: parts.status.as_u16(),
            text: String::from_utf8_lossy(&bytes).into(),
            headers: parts.headers,
        }
    }

    async fn get(&self, t: &str, path: &str) -> Resp {
        self.send("GET", path, Some(t), None, &[]).await
    }
    async fn post(&self, t: &str, path: &str, body: Value) -> Resp {
        self.send("POST", path, Some(t), Some(body), &[]).await
    }
    async fn patch(&self, t: &str, path: &str, body: Value) -> Resp {
        self.send("PATCH", path, Some(t), Some(body), &[]).await
    }

    /// Registers a business and returns its owner token.
    async fn register(&self, name: &str, email: &str) -> String {
        let r = self
            .send("POST", "/auth/register", None, Some(json!({"business_name": name, "full_name": "Owner", "email": email, "password": "correct-horse-battery"})), &[])
            .await;
        assert_eq!(r.status, 201, "{}", r.text);
        r.json()["token"].as_str().unwrap().to_string()
    }

    async fn branch(&self, t: &str, code: &str) -> i64 {
        let r = self
            .post(t, "/branches", json!({"code": code, "name": format!("Branch {code}")}))
            .await;
        assert_eq!(r.status, 201, "{}", r.text);
        r.json()["id"].as_i64().unwrap()
    }

    async fn product(&self, t: &str, sku: &str, price: f64, cost: f64) -> i64 {
        let r = self
            .post(
                t,
                "/products",
                json!({"sku": sku, "name": format!("Item {sku}"), "unit_price": price, "cost_price": cost}),
            )
            .await;
        assert_eq!(r.status, 201, "{}", r.text);
        r.json()["id"].as_i64().unwrap()
    }

    async fn receive(&self, t: &str, branch: i64, product: i64, qty: i64) {
        let r = self
            .post(
                t,
                "/stock/receive",
                json!({"branch_id": branch, "product_id": product, "quantity": qty}),
            )
            .await;
        assert_eq!(r.status, 201, "{}", r.text);
    }

    async fn stock_of(&self, t: &str, branch: i64, product: i64) -> i64 {
        let r = self
            .get(t, &format!("/stock?branch_id={branch}&product_id={product}"))
            .await;
        r.json()[0]["quantity"].as_i64().unwrap_or(0)
    }

    async fn cleanup(self) {
        self.st.db.close().await;
        let _ = sqlx::query(&format!("DROP DATABASE IF EXISTS {} WITH (FORCE)", self.db_name))
            .execute(&self.admin)
            .await;
    }
}

macro_rules! ctx {
    () => {
        match Ctx::new().await {
            Some(c) => c,
            None => {
                eprintln!("skipped: INVENTRA_TEST_POSTGRES_URL is not set");
                return;
            }
        }
    };
}

#[tokio::test]
async fn health_cors_and_security_headers() {
    let c = ctx!();
    let r = c.send("GET", "/health", None, None, &[]).await;
    assert_eq!(r.status, 200);
    assert_eq!(r.json()["status"], "ok");
    assert_eq!(r.headers["x-content-type-options"], "nosniff");
    assert_eq!(r.headers["x-frame-options"], "DENY");

    let r = c
        .send("GET", "/health", None, None, &[("origin", "https://evil.example")])
        .await;
    assert_eq!(r.status, 403);
    let r = c
        .send("OPTIONS", "/products", None, None, &[("origin", "https://localhost")])
        .await;
    assert_eq!(r.status, 204);
    assert_eq!(r.headers["access-control-allow-origin"], "https://localhost");

    assert_eq!(c.send("GET", "/products", None, None, &[]).await.status, 401);
    assert_eq!(
        c.send("GET", "/products", Some(&"a".repeat(64)), None, &[])
            .await
            .status,
        401
    );
    c.cleanup().await;
}

#[tokio::test]
async fn registration_login_sessions_and_logout() {
    let c = ctx!();
    let token = c.register("Acme", "Owner@Example.com").await;

    let me = c.get(&token, "/auth/me").await;
    assert_eq!(
        (me.status, me.json()["email"].clone(), me.json()["role"].clone()),
        (200, json!("owner@example.com"), json!("owner"))
    );

    let dup = c.send("POST", "/auth/register", None, Some(json!({"business_name": "X", "full_name": "Y", "email": "owner@example.com", "password": "correct-horse-battery"})), &[]).await;
    assert_eq!(dup.status, 409);
    let weak = c
        .send(
            "POST",
            "/auth/register",
            None,
            Some(json!({"business_name": "X", "full_name": "Y", "email": "a@b.co", "password": "short"})),
            &[],
        )
        .await;
    assert_eq!(weak.status, 422);
    let unknown = c
        .send("POST", "/auth/register", None, Some(json!({"nope": 1})), &[])
        .await;
    assert_eq!(unknown.status, 400);

    let bad = c
        .send(
            "POST",
            "/auth/login",
            None,
            Some(json!({"email": "owner@example.com", "password": "wrong-password"})),
            &[],
        )
        .await;
    assert_eq!(bad.status, 401);
    let ok = c
        .send(
            "POST",
            "/auth/login",
            None,
            Some(json!({"email": "OWNER@example.com", "password": "correct-horse-battery"})),
            &[],
        )
        .await;
    assert_eq!(ok.status, 200);
    let second = ok.json()["token"].as_str().unwrap().to_string();

    let sessions = c.get(&token, "/auth/sessions").await.json();
    assert_eq!(sessions.as_array().unwrap().len(), 2);
    assert!(sessions.as_array().unwrap().iter().any(|s| s["current"] == true));
    assert!(
        !sessions.to_string().contains(&token),
        "raw tokens must never be returned"
    );

    let id = sessions
        .as_array()
        .unwrap()
        .iter()
        .find(|s| s["current"] == false)
        .unwrap()["id"]
        .as_i64()
        .unwrap();
    assert_eq!(
        c.send("DELETE", &format!("/auth/sessions/{id}"), Some(&token), None, &[])
            .await
            .status,
        204
    );
    assert_eq!(c.get(&second, "/auth/me").await.status, 401);

    assert_eq!(
        c.send("POST", "/auth/logout", Some(&token), None, &[]).await.status,
        204
    );
    assert_eq!(c.get(&token, "/auth/me").await.status, 401);
    c.cleanup().await;
}

#[tokio::test]
async fn auth_attempts_are_rate_limited_per_client() {
    let c = ctx!();
    let mut last = 0;
    for i in 0..6 {
        let r = c
            .send("POST", "/auth/register", None, Some(json!({"business_name": "B", "full_name": "N", "email": format!("u{i}@example.com"), "password": "correct-horse-battery"})), &[("x-forwarded-for", "203.0.113.9")])
            .await;
        last = r.status;
    }
    assert_eq!(last, 429);
    c.cleanup().await;
}

#[tokio::test]
async fn tenants_are_isolated_and_roles_enforced() {
    let c = ctx!();
    let a = c.register("A", "a@example.com").await;
    let b = c.register("B", "b@example.com").await;
    let branch_a = c.branch(&a, "MAIN").await;
    let product_a = c.product(&a, "SKU1", 10.0, 4.0).await;
    c.receive(&a, branch_a, product_a, 5).await;

    // Tenant B sees none of A's data and cannot touch it.
    assert_eq!(c.get(&b, "/branches").await.json().as_array().unwrap().len(), 0);
    assert_eq!(c.get(&b, &format!("/products/{product_a}")).await.status, 404);
    assert_eq!(c.get(&b, &format!("/branches/{branch_a}")).await.status, 404);
    let branch_b = c.branch(&b, "MAIN").await; // same code is fine in another tenant
    let cross = c
        .post(
            &b,
            "/stock/receive",
            json!({"branch_id": branch_b, "product_id": product_a, "quantity": 1}),
        )
        .await;
    assert_eq!(cross.status, 404);
    let sale = c
        .post(
            &b,
            "/sales",
            json!({"branch_id": branch_a, "items": [{"product_id": product_a, "quantity": 1}]}),
        )
        .await;
    assert_eq!(sale.status, 404);

    // Duplicate branch code inside one tenant is a conflict, not a 500.
    assert_eq!(
        c.post(&a, "/branches", json!({"code": "MAIN", "name": "again"}))
            .await
            .status,
        409
    );

    // Staff: can read/receive/sell, cannot change catalog or see the audit log.
    let staff_email = "staff@example.com";
    let staff_owner = c.register("Staff Co", staff_email).await;
    let added = c
        .post(&a, "/team/members", json!({"email": staff_email, "role": "staff"}))
        .await;
    assert_eq!(added.status, 201, "{}", added.text);
    let switched = c
        .post(
            &staff_owner,
            "/auth/switch",
            json!({"tenant_id": c.get(&a, "/auth/me").await.json()["tenant_id"]}),
        )
        .await;
    assert_eq!(switched.status, 200, "{}", switched.text);
    let staff = switched.json()["token"].as_str().unwrap().to_string();
    assert_eq!(c.get(&staff, "/branches").await.status, 200);
    assert_eq!(c.get(&staff, "/products").await.status, 200);
    assert_eq!(
        c.post(&staff, "/products", json!({"sku": "Z", "name": "Z"}))
            .await
            .status,
        403
    );
    assert_eq!(
        c.patch(&staff, &format!("/products/{product_a}"), json!({"name": "hax"}))
            .await
            .status,
        403
    );
    assert_eq!(
        c.post(
            &staff,
            "/stock/adjust",
            json!({"branch_id": branch_a, "product_id": product_a, "quantity_change": -1, "note": "x"})
        )
        .await
        .status,
        403
    );
    assert_eq!(c.get(&staff, "/audit").await.status, 403);
    assert_eq!(c.get(&staff, "/team/members").await.status, 403);
    c.receive(&staff, branch_a, product_a, 1).await;
    let sold = c
        .post(
            &staff,
            "/sales",
            json!({"branch_id": branch_a, "items": [{"product_id": product_a, "quantity": 1}]}),
        )
        .await;
    assert_eq!(sold.status, 201, "{}", sold.text);

    // Owner audit log records state changes, scoped to the tenant, without bodies.
    let audit = c.get(&a, "/audit").await;
    assert_eq!(audit.status, 200);
    let events = audit.json();
    assert!(events
        .as_array()
        .unwrap()
        .iter()
        .any(|e| e["path"] == "/sales" && e["status"] == 201));
    assert!(
        c.get(&b, "/audit")
            .await
            .json()
            .as_array()
            .unwrap()
            .iter()
            .all(|e| !(e["path"] == "/sales" && e["status"] == 201)),
        "other tenants' events are not visible"
    );

    // Team management rules.
    let team = c.get(&a, "/team/members").await.json();
    assert_eq!(team.as_array().unwrap().len(), 2);
    let me_id = c.get(&a, "/auth/me").await.json()["user_id"].as_i64().unwrap();
    assert_eq!(
        c.send("DELETE", &format!("/team/members/{me_id}"), Some(&a), None, &[])
            .await
            .status,
        409
    );
    assert_eq!(
        c.post(&a, "/team/members", json!({"email": staff_email, "role": "staff"}))
            .await
            .status,
        409
    );
    c.cleanup().await;
}

#[tokio::test]
async fn full_sales_flow_stock_tax_idempotency_and_reports() {
    let c = ctx!();
    let t = c.register("Shop", "shop@example.com").await;
    let br = c.branch(&t, "MAIN").await;
    let p1 = c.product(&t, "A1", 10.0, 4.0).await;
    let p2 = c.product(&t, "B2", 2.5, 1.0).await;
    c.receive(&t, br, p1, 10).await;
    c.receive(&t, br, p2, 4).await;

    // 10% tax is applied server-side.
    assert_eq!(
        c.patch(&t, "/settings/tax", json!({"tax_rate_bps": 1000})).await.status,
        200
    );
    assert_eq!(c.get(&t, "/settings/tax").await.json()["tax_rate_bps"], 1000);

    let body = json!({"branch_id": br, "items": [{"product_id": p1, "quantity": 2}, {"product_id": p1, "quantity": 1}, {"product_id": p2, "quantity": 2}], "discount_cents": 500});
    // subtotal 30.00 + 5.00 = 35.00; minus 5.00 discount = 30.00; +10% tax = 33.00
    let sale = c.post(&t, "/sales", body.clone()).await;
    assert_eq!(sale.status, 201, "{}", sale.text);
    let s = sale.json();
    assert_eq!(
        (
            s["subtotal"].as_f64(),
            s["discount"].as_f64(),
            s["tax"].as_f64(),
            s["total"].as_f64()
        ),
        (Some(35.0), Some(5.0), Some(3.0), Some(33.0))
    );
    assert_eq!(s["items"].as_array().unwrap().len(), 2, "duplicate lines are merged");
    assert_eq!(s["payments"][0]["method"], "cash");
    assert_eq!(c.stock_of(&t, br, p1).await, 7);
    let sale_id = s["id"].as_i64().unwrap();

    // Oversell is rejected atomically: nothing is saved, stock is unchanged.
    let over = c
        .post(
            &t,
            "/sales",
            json!({"branch_id": br, "items": [{"product_id": p1, "quantity": 1}, {"product_id": p2, "quantity": 99}]}),
        )
        .await;
    assert_eq!(over.status, 409);
    assert_eq!(c.stock_of(&t, br, p1).await, 7);
    assert_eq!(c.get(&t, "/sales").await.json().as_array().unwrap().len(), 1);

    // Payments must add up exactly; split tender works.
    let bad = c.post(&t, "/sales", json!({"branch_id": br, "items": [{"product_id": p1, "quantity": 1}], "payments": [{"method": "cash", "amount": 1.0}]})).await;
    assert_eq!(bad.status, 422);
    let split = c.post(&t, "/sales", json!({"branch_id": br, "items": [{"product_id": p1, "quantity": 1}], "payments": [{"method": "cash", "amount": 5.5}, {"method": "card", "amount": 5.5, "reference": "AUTH1"}]})).await;
    assert_eq!(split.status, 201, "{}", split.text);
    assert_eq!(split.json()["payments"].as_array().unwrap().len(), 2);

    // Void restores stock exactly once.
    assert_eq!(
        c.post(&t, &format!("/sales/{sale_id}/void"), json!({})).await.json()["status"],
        "voided"
    );
    assert_eq!(
        c.post(&t, &format!("/sales/{sale_id}/void"), json!({})).await.status,
        409
    );
    assert_eq!(c.stock_of(&t, br, p1).await, 9);

    // Ledger.
    let moves = c.get(&t, "/stock/movements?type=void").await.json();
    assert_eq!(moves.as_array().unwrap().len(), 2);

    // Reports: every aggregate must decode (SUM over BIGINT is NUMERIC in PostgreSQL).
    for path in [
        "/reports/sales-summary",
        "/reports/sales-summary?group_by=month",
        "/reports/top-products?by=units&limit=5",
        "/reports/top-products?by=profit",
        "/reports/branch-performance",
        "/reports/low-stock",
        "/reports/inventory-valuation",
        "/reports/financial-summary",
        "/stock?low_only=true",
        "/customers",
        "/products?q=item",
        "/integrations/pos/catalog?branch_id=1",
    ] {
        let path = path.replace("branch_id=1", &format!("branch_id={br}"));
        let r = c.get(&t, &path).await;
        assert_eq!(r.status, 200, "{path}: {}", r.text);
    }
    let summary = c.get(&t, "/reports/sales-summary").await.json();
    assert_eq!(summary["totals"]["orders"], 1, "voided sale excluded");
    let inv = c.get(&t, "/reports/inventory-valuation").await.json();
    assert_eq!(inv["totals"]["units"], 13);
    let fin = c.get(&t, "/reports/financial-summary").await.json();
    assert_eq!(fin["orders"], 1);

    // Bad query parameters are 400s.
    assert_eq!(c.get(&t, "/sales?limit=0").await.status, 400);
    assert_eq!(c.get(&t, "/sales?status=bogus").await.status, 400);
    assert_eq!(c.get(&t, "/sales?date_from=yesterday").await.status, 400);
    assert_eq!(c.get(&t, "/products/abc").await.status, 400);

    // Idempotency: same key + same body replays; different body conflicts.
    let first = c
        .send(
            "POST",
            "/sales",
            Some(&t),
            Some(body.clone()),
            &[("idempotency-key", "k-1")],
        )
        .await;
    assert_eq!(first.status, 201, "{}", first.text);
    let stock_after = c.stock_of(&t, br, p1).await;
    let replay = c
        .send(
            "POST",
            "/sales",
            Some(&t),
            Some(body.clone()),
            &[("idempotency-key", "k-1")],
        )
        .await;
    assert_eq!(replay.status, 200);
    assert_eq!(replay.json()["id"], first.json()["id"]);
    assert_eq!(c.stock_of(&t, br, p1).await, stock_after);
    let other = c
        .send(
            "POST",
            "/sales",
            Some(&t),
            Some(json!({"branch_id": br, "items": [{"product_id": p2, "quantity": 1}]})),
            &[("idempotency-key", "k-1")],
        )
        .await;
    assert_eq!(other.status, 409);
    assert_eq!(c.get(&t, "/pos/idempotency/k-1").await.json()["id"], first.json()["id"]);
    assert_eq!(c.get(&t, "/pos/idempotency/unknown").await.status, 404);
    c.cleanup().await;
}

#[tokio::test]
async fn concurrent_checkouts_never_oversell_and_retries_are_idempotent() {
    let c = ctx!();
    let t = c.register("Rush", "rush@example.com").await;
    let br = c.branch(&t, "MAIN").await;
    let p = c.product(&t, "HOT", 1.0, 0.5).await;
    c.receive(&t, br, p, 5).await;

    let mut handles = vec![];
    for _ in 0..12 {
        let app = c.app.clone();
        let t = t.clone();
        handles.push(tokio::spawn(async move {
            let req = Request::builder()
                .method("POST")
                .uri("/sales")
                .header("authorization", format!("Bearer {t}"))
                .body(Body::from(
                    json!({"branch_id": br, "items": [{"product_id": p, "quantity": 1}]}).to_string(),
                ))
                .unwrap();
            app.oneshot(req).await.unwrap().status()
        }));
    }
    let mut created = 0;
    for h in handles {
        if h.await.unwrap() == StatusCode::CREATED {
            created += 1;
        }
    }
    assert_eq!(created, 5);
    assert_eq!(c.stock_of(&t, br, p).await, 0);

    // Concurrent retries with one key produce one sale.
    c.receive(&t, br, p, 3).await;
    let mut handles = vec![];
    for _ in 0..6 {
        let app = c.app.clone();
        let t = t.clone();
        handles.push(tokio::spawn(async move {
            let req = Request::builder()
                .method("POST")
                .uri("/sales")
                .header("authorization", format!("Bearer {t}"))
                .header("idempotency-key", "same-key")
                .body(Body::from(
                    json!({"branch_id": br, "items": [{"product_id": p, "quantity": 1}]}).to_string(),
                ))
                .unwrap();
            let resp = app.oneshot(req).await.unwrap();
            let status = resp.status();
            let bytes = resp.into_body().collect().await.unwrap().to_bytes();
            (status, serde_json::from_slice::<Value>(&bytes).unwrap())
        }));
    }
    let mut ids = std::collections::HashSet::new();
    for h in handles {
        let (status, body) = h.await.unwrap();
        assert!(
            status == StatusCode::CREATED || status == StatusCode::OK,
            "{status} {body}"
        );
        ids.insert(body["id"].as_i64().unwrap());
    }
    assert_eq!(ids.len(), 1);
    assert_eq!(c.stock_of(&t, br, p).await, 2);
    c.cleanup().await;
}

#[tokio::test]
async fn shifts_customers_returns_and_expenses() {
    let c = ctx!();
    let t = c.register("Cafe", "cafe@example.com").await;
    let br = c.branch(&t, "MAIN").await;
    let p = c.product(&t, "LATTE", 4.0, 1.0).await;
    c.receive(&t, br, p, 20).await;

    assert!(c.get(&t, "/pos/shifts/current").await.json()["shift"].is_null());
    let shift = c
        .post(&t, "/pos/shifts", json!({"branch_id": br, "opening_float": 50.0}))
        .await;
    assert_eq!(shift.status, 201, "{}", shift.text);
    let shift_id = shift.json()["id"].as_i64().unwrap();
    assert_eq!(
        c.post(&t, "/pos/shifts", json!({"branch_id": br, "opening_float": 1.0}))
            .await
            .status,
        409
    );

    let cust = c
        .post(&t, "/customers", json!({"name": "Wanjiru", "phone": " 0712345678 "}))
        .await;
    assert_eq!(cust.status, 201);
    let cust_id = cust.json()["id"].as_i64().unwrap();

    let sale = c.post(&t, "/sales", json!({"branch_id": br, "customer_id": cust_id, "shift_id": shift_id, "items": [{"product_id": p, "quantity": 5}], "payments": [{"method": "cash", "amount": 12.0}, {"method": "mpesa", "amount": 8.0}]})).await;
    assert_eq!(sale.status, 201, "{}", sale.text);
    let sale = sale.json();
    assert_eq!(sale["customer"], "Wanjiru");
    let item_id = sale["items"][0]["id"].as_i64().unwrap();
    assert_eq!(
        c.post(
            &t,
            "/sales",
            json!({"branch_id": br, "shift_id": 9999, "items": [{"product_id": p, "quantity": 1}]})
        )
        .await
        .status,
        409
    );

    let current = c.get(&t, "/pos/shifts/current").await.json();
    assert_eq!(
        (
            current["shift"]["cash_sales"].as_f64(),
            current["shift"]["mpesa_sales"].as_f64(),
            current["shift"]["expected_cash"].as_f64()
        ),
        (Some(12.0), Some(8.0), Some(62.0))
    );
    let closed = c
        .post(
            &t,
            &format!("/pos/shifts/{shift_id}/close"),
            json!({"closing_count": 60.0}),
        )
        .await
        .json();
    assert_eq!(closed["status"], "closed");
    assert_eq!(closed["cash_difference"].as_f64(), Some(-2.0));
    let report = c.get(&t, &format!("/pos/shifts/{shift_id}/report")).await.json();
    assert_eq!(report["transaction_count"], 1);

    let cust = c.get(&t, "/customers").await.json();
    assert_eq!(
        (cust[0]["sales_count"].as_i64(), cust[0]["total_spent"].as_f64()),
        (Some(1), Some(20.0))
    );
    assert_eq!(
        c.get(&t, &format!("/customers/{cust_id}/sales"))
            .await
            .json()
            .as_array()
            .unwrap()
            .len(),
        1
    );

    // Partial returns: quantity limits, restock and refund ledger.
    let sale_id = sale["id"].as_i64().unwrap();
    let ret = c
        .post(
            &t,
            &format!("/sales/{sale_id}/returns"),
            json!({"reason": "cold", "refund_method": "cash", "items": [{"sale_item_id": item_id, "quantity": 2}]}),
        )
        .await;
    assert_eq!(ret.status, 201, "{}", ret.text);
    assert_eq!(ret.json()["refund_amount"].as_f64(), Some(8.0));
    assert_eq!(c.stock_of(&t, br, p).await, 17);
    let too_many = c
        .post(
            &t,
            &format!("/sales/{sale_id}/returns"),
            json!({"reason": "again", "refund_method": "cash", "items": [{"sale_item_id": item_id, "quantity": 4}]}),
        )
        .await;
    assert_eq!(too_many.status, 409);
    assert_eq!(
        c.post(&t, &format!("/sales/{sale_id}/void"), json!({})).await.status,
        409,
        "sales with returns cannot be voided"
    );
    assert_eq!(
        c.get(&t, &format!("/sales/{sale_id}/returns"))
            .await
            .json()
            .as_array()
            .unwrap()
            .len(),
        1
    );

    // Expenses and net profit.
    let exp = c
        .post(
            &t,
            "/expenses",
            json!({"category": "Rent", "description": "Shop rent", "amount": 5.0, "branch_id": br}),
        )
        .await;
    assert_eq!(exp.status, 201, "{}", exp.text);
    let fin = c.get(&t, "/reports/financial-summary").await.json();
    // revenue 20 - refunds 8 = 12; cost 5 - restocked 2 = 3; gross 9; expenses 5; net 4
    assert_eq!(
        (
            fin["revenue"].as_f64(),
            fin["gross_profit"].as_f64(),
            fin["expenses"].as_f64(),
            fin["net_profit"].as_f64()
        ),
        (Some(12.0), Some(9.0), Some(5.0), Some(4.0))
    );
    let exp_id = exp.json()["id"].as_i64().unwrap();
    assert!(c.post(&t, &format!("/expenses/{exp_id}/void"), json!({})).await.json()["voided_at"].is_string());
    assert_eq!(
        c.post(&t, &format!("/expenses/{exp_id}/void"), json!({})).await.status,
        409
    );
    assert_eq!(c.get(&t, "/expenses").await.json().as_array().unwrap().len(), 0);

    // CSV exports neutralise formula injection.
    c.post(&t, "/customers", json!({"name": "=HYPERLINK(\"x\")"})).await;
    let evil = c
        .post(
            &t,
            "/sales",
            json!({"branch_id": br, "customer": "=cmd|x", "items": [{"product_id": p, "quantity": 1}]}),
        )
        .await;
    assert_eq!(evil.status, 201);
    let csv = c.get(&t, "/exports/sales.csv").await;
    assert_eq!(csv.headers["content-type"], "text/csv; charset=utf-8");
    assert!(csv
        .text
        .starts_with("sale_id,branch,customer,status,total_kes,created_at"));
    assert!(csv.text.contains("'=cmd|x"));
    for path in ["/exports/stock.csv", "/exports/expenses.csv"] {
        assert_eq!(c.get(&t, path).await.status, 200);
    }
    c.cleanup().await;
}

#[tokio::test]
async fn transfers_stocktakes_and_purchase_orders() {
    let c = ctx!();
    let t = c.register("Chain", "chain@example.com").await;
    let (b1, b2) = (c.branch(&t, "B1").await, c.branch(&t, "B2").await);
    let p = c.product(&t, "WIDGET", 9.0, 3.0).await;
    c.receive(&t, b1, p, 10).await;

    // Transfer workflow with partial receipt.
    let tr = c
        .post(
            &t,
            "/stock/transfers",
            json!({"from_branch_id": b1, "to_branch_id": b2, "product_id": p, "quantity": 6}),
        )
        .await;
    assert_eq!(tr.status, 201, "{}", tr.text);
    let id = tr.json()["id"].as_i64().unwrap();
    assert_eq!(
        c.post(&t, &format!("/stock/transfers/{id}/dispatch"), json!({}))
            .await
            .status,
        409,
        "must be approved first"
    );
    assert_eq!(
        c.post(&t, &format!("/stock/transfers/{id}/approve"), json!({}))
            .await
            .json()["status"],
        "approved"
    );
    assert_eq!(
        c.post(&t, &format!("/stock/transfers/{id}/dispatch"), json!({}))
            .await
            .json()["status"],
        "in_transit"
    );
    assert_eq!(c.stock_of(&t, b1, p).await, 4);
    let part = c
        .post(&t, &format!("/stock/transfers/{id}/receive"), json!({"quantity": 4}))
        .await
        .json();
    assert_eq!(part["status"], "partially_received");
    assert_eq!(
        c.post(&t, &format!("/stock/transfers/{id}/receive"), json!({"quantity": 3}))
            .await
            .status,
        422
    );
    assert_eq!(
        c.post(&t, &format!("/stock/transfers/{id}/receive"), json!({"quantity": 2}))
            .await
            .json()["status"],
        "received"
    );
    assert_eq!(c.stock_of(&t, b2, p).await, 6);
    let too_much = c
        .post(
            &t,
            "/stock/transfers",
            json!({"from_branch_id": b1, "to_branch_id": b2, "product_id": p, "quantity": 99}),
        )
        .await;
    assert_eq!(too_much.status, 409);
    assert_eq!(
        c.get(&t, "/stock/transfers?status=received")
            .await
            .json()
            .as_array()
            .unwrap()
            .len(),
        1
    );

    // Instant transfer and adjustment.
    let inst = c
        .post(
            &t,
            "/stock/transfer",
            json!({"from_branch_id": b2, "to_branch_id": b1, "product_id": p, "quantity": 1}),
        )
        .await;
    assert_eq!(inst.status, 201);
    assert_eq!(inst.json().as_array().unwrap().len(), 2);
    assert_eq!(
        c.post(
            &t,
            "/stock/adjust",
            json!({"branch_id": b1, "product_id": p, "quantity_change": -100, "note": "loss"})
        )
        .await
        .status,
        409
    );

    // Stocktake applies variance against live stock.
    let st = c
        .post(
            &t,
            "/stocktakes",
            json!({"branch_id": b1, "items": [{"product_id": p, "counted_quantity": 2}]}),
        )
        .await;
    assert_eq!(st.status, 201, "{}", st.text);
    let st_id = st.json()["id"].as_i64().unwrap();
    c.receive(&t, b1, p, 3).await; // live stock moves after the count was drafted
    let applied = c
        .post(&t, &format!("/stocktakes/{st_id}/apply"), json!({}))
        .await
        .json();
    assert_eq!(applied["status"], "applied");
    assert_eq!(
        applied["items"][0]["variance"], -6,
        "variance is recomputed against live stock (counted 2, live 8)"
    );
    assert_eq!(c.stock_of(&t, b1, p).await, 2);
    assert_eq!(
        c.post(&t, &format!("/stocktakes/{st_id}/apply"), json!({}))
            .await
            .status,
        409
    );

    // Purchase orders: draft -> ordered -> partial -> received.
    let sup = c.post(&t, "/suppliers", json!({"name": "Acme Supplies"})).await;
    assert_eq!(sup.status, 201);
    let sup_id = sup.json()["id"].as_i64().unwrap();
    let po = c.post(&t, "/purchase-orders", json!({"supplier_id": sup_id, "branch_id": b1, "items": [{"product_id": p, "quantity": 10, "unit_cost": 2.5}]})).await;
    assert_eq!(po.status, 201, "{}", po.text);
    let po_id = po.json()["id"].as_i64().unwrap();
    let item_id = po.json()["items"][0]["id"].as_i64().unwrap();
    assert_eq!(po.json()["subtotal"].as_f64(), Some(25.0));
    assert_eq!(
        c.post(
            &t,
            &format!("/purchase-orders/{po_id}/receive"),
            json!({"items": [{"item_id": item_id, "quantity": 1}]})
        )
        .await
        .status,
        409
    );
    let edited = c.patch(&t, &format!("/purchase-orders/{po_id}"), json!({"supplier_id": sup_id, "branch_id": b1, "items": [{"product_id": p, "quantity": 12, "unit_cost": 2.0}]})).await;
    assert_eq!(edited.status, 200, "{}", edited.text);
    let item_id = edited.json()["items"][0]["id"].as_i64().unwrap();
    assert_eq!(
        c.post(&t, &format!("/purchase-orders/{po_id}/submit"), json!({}))
            .await
            .json()["status"],
        "ordered"
    );
    assert_eq!(c.patch(&t, &format!("/purchase-orders/{po_id}"), json!({"supplier_id": sup_id, "branch_id": b1, "items": [{"product_id": p, "quantity": 1, "unit_cost": 1.0}]})).await.status, 409);
    let r1 = c
        .post(
            &t,
            &format!("/purchase-orders/{po_id}/receive"),
            json!({"items": [{"item_id": item_id, "quantity": 5}], "reference": "GRN-1"}),
        )
        .await;
    assert_eq!(r1.json()["status"], "partially_received");
    assert_eq!(
        c.post(&t, &format!("/purchase-orders/{po_id}/cancel"), json!({}))
            .await
            .status,
        409
    );
    let r2 = c
        .post(
            &t,
            &format!("/purchase-orders/{po_id}/receive"),
            json!({"items": [{"item_id": item_id, "quantity": 7}]}),
        )
        .await;
    assert_eq!(r2.json()["status"], "received");
    assert_eq!(c.stock_of(&t, b1, p).await, 14);
    c.cleanup().await;
}

#[tokio::test]
async fn catalog_rules_barcodes_and_soft_delete() {
    let c = ctx!();
    let t = c.register("Cat", "cat@example.com").await;
    let br = c.branch(&t, "MAIN").await;
    let r = c
        .post(
            &t,
            "/products",
            json!({"sku": "S1", "name": "One", "barcode": " 123456 ", "unit_price": 1.0}),
        )
        .await;
    assert_eq!(r.status, 201);
    assert_eq!(r.json()["barcode"], "123456");
    let id = r.json()["id"].as_i64().unwrap();
    assert_eq!(
        c.post(
            &t,
            "/products",
            json!({"sku": "S2", "name": "Two", "barcode": "123456"})
        )
        .await
        .status,
        409
    );
    assert_eq!(
        c.post(&t, "/products", json!({"sku": "S1", "name": "ONE"}))
            .await
            .status,
        409,
        "same sku + name (case-insensitive)"
    );
    assert_eq!(
        c.post(&t, "/products", json!({"sku": "S1", "name": "Another"}))
            .await
            .status,
        201,
        "sku may be reused for a different name"
    );
    assert_eq!(
        c.post(&t, "/products", json!({"sku": "S3", "name": "N", "unit_price": -1.0}))
            .await
            .status,
        422
    );
    assert_eq!(
        c.patch(&t, &format!("/products/{id}"), json!({"barcode": ""}))
            .await
            .json()["barcode"],
        Value::Null
    );
    assert_eq!(
        c.get(&t, "/products?q=ONE").await.json().as_array().unwrap().len(),
        1,
        "search is case-insensitive"
    );
    assert_eq!(
        c.get(&t, "/products?q=%25").await.json().as_array().unwrap().len(),
        0,
        "wildcards are escaped"
    );

    c.receive(&t, br, id, 3).await;
    assert_eq!(
        c.send("DELETE", &format!("/products/{id}"), Some(&t), None, &[])
            .await
            .status,
        204
    );
    assert_eq!(c.get(&t, "/products").await.json().as_array().unwrap().len(), 1);
    assert_eq!(
        c.get(&t, "/products?active_only=false")
            .await
            .json()
            .as_array()
            .unwrap()
            .len(),
        2
    );
    let sale = c
        .post(
            &t,
            "/sales",
            json!({"branch_id": br, "items": [{"product_id": id, "quantity": 1}]}),
        )
        .await;
    assert_eq!(sale.status, 409, "inactive products cannot be sold");

    assert_eq!(
        c.patch(&t, &format!("/branches/{br}"), json!({"is_active": false}))
            .await
            .status,
        200
    );
    assert_eq!(
        c.get(&t, "/branches?active_only=true")
            .await
            .json()
            .as_array()
            .unwrap()
            .len(),
        0
    );
    c.cleanup().await;
}

#[tokio::test]
async fn password_reset_is_single_use_and_revokes_sessions() {
    let c = ctx!();
    let t = c.register("Reset", "reset@example.com").await;
    let unknown = c
        .send(
            "POST",
            "/auth/password-reset/request",
            None,
            Some(json!({"email": "nobody@example.com"})),
            &[],
        )
        .await;
    let known = c
        .send(
            "POST",
            "/auth/password-reset/request",
            None,
            Some(json!({"email": "reset@example.com"})),
            &[],
        )
        .await;
    assert_eq!((unknown.status, known.status), (202, 202));
    assert_eq!(unknown.text, known.text, "must not reveal whether an account exists");

    // Mail delivery is not configured in tests; plant a token the way the handler stores it.
    let token = "ab".repeat(32);
    let hash = inventra::util::token_hash(&token);
    sqlx::query("INSERT INTO password_reset_tokens(token_hash, user_id, expires_at, created_at) SELECT $1, id, '2999-01-01T00:00:00.000Z', '2024-01-01T00:00:00.000Z' FROM users WHERE email = 'reset@example.com' ON CONFLICT (token_hash) DO NOTHING")
        .bind(&hash)
        .execute(&c.st.db)
        .await
        .unwrap();
    let ok = c
        .send(
            "POST",
            "/auth/password-reset/confirm",
            None,
            Some(json!({"token": token, "password": "a-brand-new-password"})),
            &[],
        )
        .await;
    assert_eq!(ok.status, 200, "{}", ok.text);
    let again = c
        .send(
            "POST",
            "/auth/password-reset/confirm",
            None,
            Some(json!({"token": token, "password": "another-password-1"})),
            &[],
        )
        .await;
    assert_eq!(again.status, 400);
    assert_eq!(c.get(&t, "/auth/me").await.status, 401, "old sessions are revoked");
    let login = c
        .send(
            "POST",
            "/auth/login",
            None,
            Some(json!({"email": "reset@example.com", "password": "a-brand-new-password"})),
            &[],
        )
        .await;
    assert_eq!(login.status, 200);
    c.cleanup().await;
}

#[tokio::test]
async fn platform_admin_is_separate_from_business_roles() {
    let c = ctx!();
    let root = c.register("Root Co", "root@example.com").await;
    let other = c.register("Other", "other@example.com").await;
    assert_eq!(c.get(&other, "/platform/overview").await.status, 403);
    assert_eq!(c.get(&root, "/platform/me").await.status, 200);
    // two registered businesses plus the default tenant seeded by migration 004
    assert_eq!(c.get(&root, "/platform/overview").await.json()["businesses"], 3);
    assert_eq!(
        c.get(&root, "/platform/businesses")
            .await
            .json()
            .as_array()
            .unwrap()
            .len(),
        3
    );
    let users = c.get(&root, "/platform/users").await.json();
    let other_id = users
        .as_array()
        .unwrap()
        .iter()
        .find(|u| u["email"] == "other@example.com")
        .unwrap()["id"]
        .as_i64()
        .unwrap();
    let me_id = c.get(&root, "/auth/me").await.json()["user_id"].as_i64().unwrap();
    assert_eq!(
        c.patch(
            &root,
            &format!("/platform/users/{me_id}/status"),
            json!({"is_active": false})
        )
        .await
        .status,
        409
    );
    assert_eq!(
        c.patch(
            &root,
            &format!("/platform/users/{other_id}/status"),
            json!({"is_active": false})
        )
        .await
        .status,
        200
    );
    assert_eq!(
        c.get(&other, "/auth/me").await.status,
        401,
        "deactivation revokes sessions"
    );
    let login = c
        .send(
            "POST",
            "/auth/login",
            None,
            Some(json!({"email": "other@example.com", "password": "correct-horse-battery"})),
            &[],
        )
        .await;
    assert_eq!(login.status, 401);
    assert_eq!(
        c.patch(&root, "/platform/users/99999/status", json!({"is_active": true}))
            .await
            .status,
        404
    );
    c.cleanup().await;
}

#[tokio::test]
async fn mpesa_callback_confirms_only_matching_payments() {
    let token = "t".repeat(40);
    let tok = token.clone();
    let Some(c) = Ctx::with(move |cfg| cfg.mpesa.callback_token = tok).await else {
        eprintln!("skipped: INVENTRA_TEST_POSTGRES_URL is not set");
        return;
    };
    let t = c.register("Pay", "pay@example.com").await;
    let tenant: i64 = c.get(&t, "/auth/me").await.json()["tenant_id"].as_i64().unwrap();
    sqlx::query("INSERT INTO payment_intents(id, tenant_id, provider, amount_cents, status, phone, provider_request_id, created_at, updated_at) VALUES ('intent1', $1, 'mpesa', 10000, 'pending', '254712345678', 'CHK1', 'x', 'x')")
        .bind(tenant)
        .execute(&c.st.db)
        .await
        .unwrap();
    let cb = |amount: i64, code: i64, phone: i64| {
        json!({"Body": {"stkCallback": {"CheckoutRequestID": "CHK1", "ResultCode": code, "ResultDesc": "x",
            "CallbackMetadata": {"Item": [{"Name": "Amount", "Value": amount}, {"Name": "MpesaReceiptNumber", "Value": "QWE123"}, {"Name": "PhoneNumber", "Value": phone}]}}}})
    };
    let url = format!("/payments/mpesa/callback/{token}");
    assert_eq!(
        c.send(
            "POST",
            "/payments/mpesa/callback/wrong",
            None,
            Some(cb(100, 0, 254712345678)),
            &[]
        )
        .await
        .status,
        404
    );
    // Wrong amount: acknowledged but not marked paid.
    assert_eq!(
        c.send("POST", &url, None, Some(cb(50, 0, 254712345678)), &[])
            .await
            .status,
        200
    );
    assert_eq!(c.get(&t, "/payments/intent1").await.json()["status"], "pending");
    // Wrong phone: same.
    assert_eq!(
        c.send("POST", &url, None, Some(cb(100, 0, 254799999999)), &[])
            .await
            .status,
        200
    );
    assert_eq!(c.get(&t, "/payments/intent1").await.json()["status"], "pending");
    assert_eq!(
        c.send("POST", &url, None, Some(cb(100, 0, 254712345678)), &[])
            .await
            .status,
        200
    );
    let paid = c.get(&t, "/payments/intent1").await.json();
    assert_eq!(
        (paid["status"].clone(), paid["provider_reference"].clone()),
        (json!("paid"), json!("QWE123"))
    );
    assert_eq!(
        c.send("POST", &url, None, Some(cb(100, 1032, 254712345678)), &[])
            .await
            .status,
        200,
        "duplicate is acknowledged"
    );
    assert_eq!(c.get(&t, "/payments/intent1").await.json()["status"], "paid");

    // A paid intent funds exactly one sale, for the exact amount.
    let br = c.branch(&t, "MAIN").await;
    let p = c.product(&t, "P", 100.0, 10.0).await;
    c.receive(&t, br, p, 5).await;
    let pay = |amount: f64| json!({"branch_id": br, "items": [{"product_id": p, "quantity": 1}], "payments": [{"method": "mpesa", "amount": amount, "reference": "INVENTRA-PAY:intent1"}]});
    assert_eq!(c.post(&t, "/sales", pay(100.0)).await.status, 201);
    assert_eq!(
        c.post(&t, "/sales", pay(100.0)).await.status,
        409,
        "intent already used"
    );
    assert_eq!(c.stock_of(&t, br, p).await, 4);
    // Other tenants cannot read it.
    let other = c.register("Other", "o@example.com").await;
    assert_eq!(c.get(&other, "/payments/intent1").await.status, 404);
    assert_eq!(c.get(&t, "/payments/config").await.json()["mpesa_available"], false);
    c.cleanup().await;
}

#[tokio::test]
async fn stripe_webhook_requires_valid_signature_and_matching_amount() {
    let Some(c) = Ctx::with(|cfg| cfg.stripe.webhook_secret = "whsec_test".into()).await else {
        eprintln!("skipped: INVENTRA_TEST_POSTGRES_URL is not set");
        return;
    };
    let t = c.register("Stripe", "stripe@example.com").await;
    let tenant: i64 = c.get(&t, "/auth/me").await.json()["tenant_id"].as_i64().unwrap();
    sqlx::query("INSERT INTO payment_intents(id, tenant_id, provider, amount_cents, status, provider_request_id, created_at, updated_at) VALUES ('card1', $1, 'card', 2500, 'pending', 'cs_1', 'x', 'x')")
        .bind(tenant)
        .execute(&c.st.db)
        .await
        .unwrap();
    let event = |amount: i64, currency: &str| {
        json!({"type": "checkout.session.completed", "data": {"object": {"id": "cs_1", "client_reference_id": "card1", "payment_status": "paid", "amount_total": amount, "currency": currency}}}).to_string()
    };
    let sign = |payload: &str, ts: i64| {
        let mut mac = Hmac::<Sha256>::new_from_slice(b"whsec_test").unwrap();
        mac.update(format!("{ts}.{payload}").as_bytes());
        format!("t={ts},v1={}", hex::encode(mac.finalize().into_bytes()))
    };
    let send = |payload: String, sig: String| {
        let app = c.app.clone();
        async move {
            let req = Request::builder()
                .method("POST")
                .uri("/payments/stripe/webhook")
                .header("stripe-signature", sig)
                .body(Body::from(payload))
                .unwrap();
            app.oneshot(req).await.unwrap().status().as_u16()
        }
    };
    let now = chrono::Utc::now().timestamp();
    let good = event(2500, "kes");
    assert_eq!(send(good.clone(), "t=1,v1=00".into()).await, 401, "stale timestamp");
    assert_eq!(
        send(good.clone(), format!("t={now},v1={}", "0".repeat(64))).await,
        401,
        "bad signature"
    );
    let wrong_amount = event(999, "kes");
    assert_eq!(send(wrong_amount.clone(), sign(&wrong_amount, now)).await, 409);
    let wrong_currency = event(2500, "usd");
    assert_eq!(send(wrong_currency.clone(), sign(&wrong_currency, now)).await, 400);
    assert_eq!(send(good.clone(), sign(&good, now)).await, 200);
    assert_eq!(c.get(&t, "/payments/card1").await.json()["status"], "paid");
    assert_eq!(send(good.clone(), sign(&good, now)).await, 200, "replay is idempotent");
    c.cleanup().await;
}
