use crate::config::Config;
use sqlx::PgPool;
use std::collections::HashMap;
use std::sync::{Arc, Mutex};
use std::time::Instant;

#[derive(Clone)]
pub struct AppState {
    pub db: PgPool,
    pub cfg: Arc<Config>,
    pub started: Instant,
    pub http: reqwest::Client,
    /// Per-client sliding window for login/registration attempts.
    pub auth_attempts: Arc<Mutex<HashMap<String, (Instant, u32)>>>,
}

impl AppState {
    pub fn new(db: PgPool, cfg: Config) -> Self {
        Self {
            db,
            cfg: Arc::new(cfg),
            started: Instant::now(),
            http: reqwest::Client::builder()
                .timeout(std::time::Duration::from_secs(20))
                .build()
                .expect("http client"),
            auth_attempts: Arc::new(Mutex::new(HashMap::new())),
        }
    }
}
