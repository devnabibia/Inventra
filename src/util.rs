//! Shared helpers: dynamic SQL building, money/time handling, request extractors.

use crate::error::{err, ApiError, ApiResult};
use axum::extract::{FromRequest, FromRequestParts, RawPathParams, Request};
use axum::http::request::Parts;
use chrono::{DateTime, Duration, NaiveDate, NaiveDateTime, Utc};
use rand::RngCore;
use serde::de::DeserializeOwned;
use serde::Serializer;
use sha2::{Digest, Sha256};
use sqlx::postgres::{PgArguments, PgRow};
use sqlx::{Arguments, FromRow, PgExecutor};
use std::collections::HashMap;
use std::convert::Infallible;
use std::net::{IpAddr, SocketAddr};

// ------------------------------------------------------------ money & time

/// Money is stored as integer cents to avoid floating-point drift in sums.
pub fn to_cents(f: f64) -> i64 {
    (f * 100.0).round() as i64
}
pub fn money(cents: i64) -> f64 {
    cents as f64 / 100.0
}
pub fn valid_money(f: f64) -> bool {
    (0.0..1e12).contains(&f)
}
pub fn bool_int(v: bool) -> i32 {
    i32::from(v)
}

/// Timestamps are stored as fixed-width UTC strings so they sort lexicographically.
pub fn ts(t: DateTime<Utc>) -> String {
    t.format("%Y-%m-%dT%H:%M:%S%.3fZ").to_string()
}
pub fn now_ts() -> String {
    ts(Utc::now())
}
pub fn nanos() -> i64 {
    Utc::now().timestamp_nanos_opt().unwrap_or_default()
}

/// Empty string -> NULL.
pub fn nz(s: &str) -> Option<String> {
    if s.is_empty() {
        None
    } else {
        Some(s.to_string())
    }
}

pub fn ser_money<S: Serializer>(cents: &i64, s: S) -> Result<S::Ok, S::Error> {
    s.serialize_f64(money(*cents))
}
pub fn ser_money_opt<S: Serializer>(cents: &Option<i64>, s: S) -> Result<S::Ok, S::Error> {
    match cents {
        Some(c) => s.serialize_f64(money(*c)),
        None => s.serialize_none(),
    }
}

// ------------------------------------------------------------ crypto-ish

pub fn random_hex(n: usize) -> String {
    let mut b = vec![0u8; n];
    rand::rngs::OsRng.fill_bytes(&mut b);
    hex::encode(b)
}
pub fn sha256_hex(value: &str) -> String {
    hex::encode(Sha256::digest(value.as_bytes()))
}
/// Bearer and reset tokens are stored only as SHA-256 hashes.
pub fn token_hash(token: &str) -> String {
    sha256_hex(token)
}

pub fn escape_like(s: &str) -> String {
    s.replace('\\', "\\\\").replace('%', "\\%").replace('_', "\\_")
}

/// Neutralises spreadsheet formula injection in CSV cells.
pub fn csv_safe(value: &str) -> String {
    let trimmed = value.trim_start_matches([' ', '\t', '\r', '\n']);
    match trimmed.chars().next() {
        Some('=' | '+' | '-' | '@') => format!("'{value}"),
        _ => value.to_string(),
    }
}

// ------------------------------------------------------------ dynamic SQL

#[derive(Clone, Debug)]
pub enum Arg {
    I64(i64),
    I32(i32),
    Str(String),
    OptStr(Option<String>),
    OptI64(Option<i64>),
}
impl From<i64> for Arg {
    fn from(v: i64) -> Self {
        Arg::I64(v)
    }
}
impl From<i32> for Arg {
    fn from(v: i32) -> Self {
        Arg::I32(v)
    }
}
impl From<String> for Arg {
    fn from(v: String) -> Self {
        Arg::Str(v)
    }
}
impl From<&str> for Arg {
    fn from(v: &str) -> Self {
        Arg::Str(v.to_string())
    }
}
impl From<Option<String>> for Arg {
    fn from(v: Option<String>) -> Self {
        Arg::OptStr(v)
    }
}
impl From<Option<i64>> for Arg {
    fn from(v: Option<i64>) -> Self {
        Arg::OptI64(v)
    }
}

/// `args![a, b]` builds a `Vec<Arg>` from anything convertible.
#[macro_export]
macro_rules! args {
    ($($x:expr),* $(,)?) => { vec![$($crate::util::Arg::from($x)),*] };
}

/// A small SQL builder. Fragments use `?` placeholders which are rewritten to
/// PostgreSQL's `$n` as they are appended.
#[derive(Default)]
pub struct Q {
    sql: String,
    args: Vec<Arg>,
    placeholders: usize,
}

impl Q {
    pub fn new(sql: &str) -> Self {
        let mut q = Q::default();
        q.push(sql, vec![]);
        q
    }

    pub fn push(&mut self, frag: &str, args: Vec<Arg>) -> &mut Self {
        let mut n = self.placeholders;
        for ch in frag.chars() {
            if ch == '?' {
                n += 1;
                self.sql.push('$');
                self.sql.push_str(&n.to_string());
            } else {
                self.sql.push(ch);
            }
        }
        self.placeholders = n;
        self.args.extend(args);
        self
    }

    /// Binds arguments for placeholders already present in the SQL given to `new`:
    /// `Q::new("... WHERE a = ? AND b = ?").tap(args![a, b])`.
    pub fn tap(mut self, args: Vec<Arg>) -> Self {
        self.args.extend(args);
        self
    }

    /// In-place variant of `tap`.
    pub fn tap_args(&mut self, args: Vec<Arg>) -> &mut Self {
        self.args.extend(args);
        self
    }

    pub fn filter(&mut self, w: &Where) -> &mut Self {
        if !w.clauses.is_empty() {
            self.push(&format!(" WHERE {}", w.clauses.join(" AND ")), w.args.clone());
        }
        self
    }

    fn arguments(&self) -> PgArguments {
        debug_assert_eq!(
            self.placeholders,
            self.args.len(),
            "placeholder/argument mismatch in: {}",
            self.sql
        );
        let mut a = PgArguments::default();
        for x in &self.args {
            let r = match x {
                Arg::I64(v) => a.add(*v),
                Arg::I32(v) => a.add(*v),
                Arg::Str(v) => a.add(v.clone()),
                Arg::OptStr(v) => a.add(v.clone()),
                Arg::OptI64(v) => a.add(*v),
            };
            r.expect("bind argument");
        }
        a
    }

    pub async fn all<'e, T, E>(&self, ex: E) -> Result<Vec<T>, sqlx::Error>
    where
        E: PgExecutor<'e>,
        T: for<'r> FromRow<'r, PgRow> + Send + Unpin,
    {
        sqlx::query_as_with::<_, T, _>(&self.sql, self.arguments())
            .fetch_all(ex)
            .await
    }

    pub async fn opt<'e, T, E>(&self, ex: E) -> Result<Option<T>, sqlx::Error>
    where
        E: PgExecutor<'e>,
        T: for<'r> FromRow<'r, PgRow> + Send + Unpin,
    {
        sqlx::query_as_with::<_, T, _>(&self.sql, self.arguments())
            .fetch_optional(ex)
            .await
    }

    pub async fn exec<'e, E: PgExecutor<'e>>(&self, ex: E) -> Result<u64, sqlx::Error> {
        Ok(sqlx::query_with(&self.sql, self.arguments())
            .execute(ex)
            .await?
            .rows_affected())
    }
}

/// AND-joined WHERE clause builder with `?` placeholders.
#[derive(Default)]
pub struct Where {
    clauses: Vec<String>,
    args: Vec<Arg>,
}
impl Where {
    pub fn add(&mut self, clause: &str, args: Vec<Arg>) {
        self.clauses.push(clause.to_string());
        self.args.extend(args);
    }
    pub fn opt_id(&mut self, col: &str, v: Option<i64>) {
        if let Some(v) = v {
            self.add(&format!("{col} = ?"), args![v]);
        }
    }
}

/// Dynamic `UPDATE ... SET` list for PATCH endpoints.
#[derive(Default)]
pub struct Setter {
    cols: Vec<String>,
    args: Vec<Arg>,
}
impl Setter {
    pub fn add(&mut self, col: &str, v: impl Into<Arg>) {
        self.cols.push(format!("{col} = ?"));
        self.args.push(v.into());
    }
    pub async fn apply<'e, E: PgExecutor<'e>>(
        &self,
        ex: E,
        table: &str,
        id: i64,
        tenant: i64,
    ) -> Result<(), sqlx::Error> {
        if self.cols.is_empty() {
            return Ok(());
        }
        let mut q = Q::new(&format!("UPDATE {table} SET "));
        q.push(&self.cols.join(", "), self.args.clone());
        q.push(" WHERE id = ? AND tenant_id = ?", args![id, tenant]);
        q.exec(ex).await?;
        Ok(())
    }
}

// ------------------------------------------------------------ extractors

/// JSON body extractor: 1 MiB limit, unknown fields are the caller's problem
/// (handled by `deny_unknown_fields` on each request type).
pub struct Js<T>(pub T);

impl<S, T> FromRequest<S> for Js<T>
where
    S: Send + Sync,
    T: DeserializeOwned,
{
    type Rejection = ApiError;
    async fn from_request(req: Request, _state: &S) -> Result<Self, Self::Rejection> {
        let bytes = axum::body::to_bytes(req.into_body(), 1 << 20)
            .await
            .map_err(|e| err(400, format!("invalid JSON body: {e}")))?;
        serde_json::from_slice(&bytes)
            .map(Js)
            .map_err(|e| err(400, format!("invalid JSON body: {e}")))
    }
}

/// `{id}` path segment parsed as an integer.
pub struct Id(pub i64);

impl<S: Send + Sync> FromRequestParts<S> for Id {
    type Rejection = ApiError;
    async fn from_request_parts(parts: &mut Parts, state: &S) -> Result<Self, Self::Rejection> {
        let raw = RawPathParams::from_request_parts(parts, state)
            .await
            .map_err(|_| err(400, "invalid path"))?;
        let value = raw
            .iter()
            .find(|(k, _)| *k == "id")
            .map(|(_, v)| v.to_string())
            .unwrap_or_default();
        value
            .parse::<i64>()
            .map(Id)
            .map_err(|_| err(400, format!("invalid id {value:?}")))
    }
}

/// The caller's network address, preferring the last `X-Forwarded-For` entry
/// (appended by the platform's edge proxy) over a caller-controlled first one.
pub struct ClientIp(pub String);

impl<S: Send + Sync> FromRequestParts<S> for ClientIp {
    type Rejection = Infallible;
    async fn from_request_parts(parts: &mut Parts, _: &S) -> Result<Self, Self::Rejection> {
        if let Some(fwd) = parts.headers.get("x-forwarded-for").and_then(|v| v.to_str().ok()) {
            if let Some(last) = fwd.split(',').next_back() {
                if let Ok(ip) = last.trim().parse::<IpAddr>() {
                    return Ok(ClientIp(ip.to_string()));
                }
            }
        }
        let peer = parts
            .extensions
            .get::<axum::extract::ConnectInfo<SocketAddr>>()
            .map(|c| c.0.ip().to_string())
            .unwrap_or_else(|| "unknown".into());
        Ok(ClientIp(peer))
    }
}

/// Query-string reader that remembers the first validation error.
pub struct Params {
    v: HashMap<String, String>,
    err: Option<ApiError>,
}

impl<S: Send + Sync> FromRequestParts<S> for Params {
    type Rejection = Infallible;
    async fn from_request_parts(parts: &mut Parts, _: &S) -> Result<Self, Self::Rejection> {
        let mut v = HashMap::new();
        if let Some(q) = parts.uri.query() {
            for (k, val) in url::form_urlencoded::parse(q.as_bytes()) {
                v.entry(k.into_owned()).or_insert_with(|| val.into_owned());
            }
        }
        Ok(Params { v, err: None })
    }
}

impl Params {
    fn fail(&mut self, msg: String) {
        if self.err.is_none() {
            self.err = Some(err(400, msg));
        }
    }
    /// Returns the first validation error, if any parameter was malformed.
    pub fn check(&mut self) -> ApiResult<()> {
        match self.err.take() {
            Some(e) => Err(e),
            None => Ok(()),
        }
    }
    pub fn str(&self, k: &str) -> String {
        self.v.get(k).map(|s| s.trim().to_string()).unwrap_or_default()
    }
    pub fn id(&mut self, k: &str) -> Option<i64> {
        let s = self.str(k);
        if s.is_empty() {
            return None;
        }
        match s.parse() {
            Ok(n) => Some(n),
            Err(_) => {
                self.fail(format!("{k} must be an integer"));
                None
            }
        }
    }
    pub fn boolean(&mut self, k: &str, def: bool) -> bool {
        match self.str(k).to_ascii_lowercase().as_str() {
            "" => def,
            "1" | "t" | "true" => true,
            "0" | "f" | "false" => false,
            _ => {
                self.fail(format!("{k} must be true or false"));
                def
            }
        }
    }
    pub fn page(&mut self, def_limit: i64, max_limit: i64) -> (i64, i64) {
        let (mut limit, mut offset) = (def_limit, 0);
        let s = self.str("limit");
        if !s.is_empty() {
            match s.parse::<i64>() {
                Ok(n) if (1..=max_limit).contains(&n) => limit = n,
                _ => self.fail(format!("limit must be between 1 and {max_limit}")),
            }
        }
        let s = self.str("offset");
        if !s.is_empty() {
            match s.parse::<i64>() {
                Ok(n) if n >= 0 => offset = n,
                _ => self.fail("offset must be >= 0".into()),
            }
        }
        (limit, offset)
    }
    pub fn enum_(&mut self, k: &str, def: &str, allowed: &[&str]) -> String {
        let s = self.str(k);
        if s.is_empty() {
            return def.to_string();
        }
        if allowed.contains(&s.as_str()) {
            return s;
        }
        self.fail(format!("{k} must be one of {}", allowed.join(", ")));
        def.to_string()
    }
    /// RFC 3339 or YYYY-MM-DD. A plain-date upper bound includes the whole day.
    fn when(&mut self, k: &str, upper: bool) -> Option<DateTime<Utc>> {
        let s = self.str(k);
        if s.is_empty() {
            return None;
        }
        if let Ok(t) = DateTime::parse_from_rfc3339(&s) {
            return Some(t.with_timezone(&Utc));
        }
        if let Ok(t) = NaiveDateTime::parse_from_str(&s, "%Y-%m-%dT%H:%M:%S") {
            return Some(t.and_utc());
        }
        if let Ok(d) = NaiveDate::parse_from_str(&s, "%Y-%m-%d") {
            let t = d.and_hms_opt(0, 0, 0)?.and_utc();
            return Some(if upper { t + Duration::days(1) } else { t });
        }
        self.fail(format!("{k} must be RFC 3339 or YYYY-MM-DD"));
        None
    }
    /// Returns the `[lo, hi)` bounds as storage-format strings.
    pub fn date_range(&mut self) -> (String, String) {
        let mut lo = ts(DateTime::<Utc>::UNIX_EPOCH);
        let mut hi = ts(Utc::now() + Duration::hours(24));
        if let Some(t) = self.when("date_from", false) {
            lo = ts(t);
        }
        if let Some(t) = self.when("date_to", true) {
            hi = ts(t);
        }
        (lo, hi)
    }
}

/// Builds a JSON response with an explicit status code.
pub fn reply<T: serde::Serialize>(status: u16, v: T) -> axum::response::Response {
    use axum::response::IntoResponse;
    (
        axum::http::StatusCode::from_u16(status).expect("valid status"),
        axum::Json(v),
    )
        .into_response()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn money_round_trips_without_drift() {
        assert_eq!(to_cents(19.99), 1999);
        assert_eq!(to_cents(0.1 + 0.2), 30);
        assert_eq!(money(1999), 19.99);
        assert!(!valid_money(-1.0) && !valid_money(f64::NAN) && !valid_money(1e12));
    }

    #[test]
    fn timestamps_are_fixed_width_utc() {
        let t = DateTime::parse_from_rfc3339("2024-03-05T01:02:03.5Z")
            .unwrap()
            .with_timezone(&Utc);
        assert_eq!(ts(t), "2024-03-05T01:02:03.500Z");
    }

    #[test]
    fn placeholders_are_numbered_across_fragments() {
        let mut q = Q::new("SELECT 1 WHERE a = ?");
        q.push(" AND b = ? AND c = ?", args![1i64, "x", 3i64]);
        assert_eq!(q.placeholders, 3);
        assert_eq!(q.sql, "SELECT 1 WHERE a = $1 AND b = $2 AND c = $3");
    }

    #[test]
    fn like_and_csv_escaping() {
        assert_eq!(escape_like("50%_off\\"), "50\\%\\_off\\\\");
        assert_eq!(csv_safe("=1+1"), "'=1+1");
        assert_eq!(csv_safe("  @cmd"), "'  @cmd");
        assert_eq!(csv_safe("Nairobi"), "Nairobi");
    }
}
