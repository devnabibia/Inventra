//! Runtime configuration, read once from the environment at startup.

use std::time::Duration;

#[derive(Clone, Debug, Default)]
pub struct MpesaConfig {
    pub production: bool,
    pub consumer_key: String,
    pub consumer_secret: String,
    pub shortcode: String,
    pub passkey: String,
    pub transaction_type: String,
    pub callback_base_url: String,
    pub callback_token: String,
}

#[derive(Clone, Debug, Default)]
pub struct StripeConfig {
    pub secret_key: String,
    pub webhook_secret: String,
    pub success_url: String,
    pub cancel_url: String,
}

#[derive(Clone, Debug, Default)]
pub struct ResendConfig {
    pub api_key: String,
    pub from: String,
    pub reset_password_url: String,
}

#[derive(Clone, Debug)]
pub struct PoolConfig {
    pub max_connections: u32,
    pub max_lifetime: Duration,
    pub idle_timeout: Duration,
}

impl Default for PoolConfig {
    fn default() -> Self {
        Self {
            max_connections: 10,
            max_lifetime: Duration::from_secs(30 * 60),
            idle_timeout: Duration::from_secs(5 * 60),
        }
    }
}

#[derive(Clone, Debug, Default)]
pub struct Config {
    pub addr: String,
    pub database_url: String,
    pub cors_origins: Vec<String>,
    pub platform_admin_emails: Vec<String>,
    pub pool: PoolConfig,
    pub mpesa: MpesaConfig,
    pub stripe: StripeConfig,
    pub resend: ResendConfig,
}

pub fn split_csv(value: &str) -> Vec<String> {
    value
        .split(',')
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(String::from)
        .collect()
}

/// Parses durations such as `30m`, `5m`, `90s`, `1h`, `1h30m`.
pub fn parse_duration(raw: &str) -> Option<Duration> {
    let raw = raw.trim();
    if raw.is_empty() {
        return None;
    }
    let (mut total, mut digits) = (0u64, String::new());
    for ch in raw.chars() {
        if ch.is_ascii_digit() {
            digits.push(ch);
            continue;
        }
        let n: u64 = digits.parse().ok()?;
        digits.clear();
        total += match ch {
            's' => n,
            'm' => n * 60,
            'h' => n * 3600,
            _ => return None,
        };
    }
    if !digits.is_empty() || total == 0 {
        return None;
    }
    Some(Duration::from_secs(total))
}

impl Config {
    /// Builds the configuration from an environment lookup function.
    pub fn from_lookup(get: impl Fn(&str) -> Option<String>) -> Result<Config, String> {
        let var = |k: &str| get(k).map(|v| v.trim().to_string()).unwrap_or_default();

        let database_url = var("DATABASE_URL");
        if database_url.is_empty() {
            return Err("DATABASE_URL is required (PostgreSQL connection string)".into());
        }

        let mut pool = PoolConfig::default();
        let raw = var("DB_MAX_OPEN_CONNS");
        if !raw.is_empty() {
            pool.max_connections = raw
                .parse::<u32>()
                .ok()
                .filter(|n| (1..=500).contains(n))
                .ok_or("DB_MAX_OPEN_CONNS must be an integer between 1 and 500")?;
        }
        for (key, slot) in [
            ("DB_CONN_MAX_LIFETIME", &mut pool.max_lifetime),
            ("DB_CONN_MAX_IDLE_TIME", &mut pool.idle_timeout),
        ] {
            let raw = var(key);
            if !raw.is_empty() {
                *slot = parse_duration(&raw)
                    .ok_or_else(|| format!("{key} must be a positive duration such as 30m or 5m"))?;
            }
        }

        let mut transaction_type = var("MPESA_TRANSACTION_TYPE");
        if transaction_type.is_empty() {
            transaction_type = "CustomerPayBillOnline".into();
        }

        Ok(Config {
            addr: Some(var("ADDR"))
                .filter(|s| !s.is_empty())
                .unwrap_or_else(|| "0.0.0.0:8080".into()),
            database_url,
            cors_origins: split_csv(&var("CORS_ORIGINS")),
            platform_admin_emails: split_csv(&var("PLATFORM_ADMIN_EMAILS")),
            pool,
            mpesa: MpesaConfig {
                production: var("MPESA_ENV").eq_ignore_ascii_case("production"),
                consumer_key: var("MPESA_CONSUMER_KEY"),
                consumer_secret: var("MPESA_CONSUMER_SECRET"),
                shortcode: var("MPESA_SHORTCODE"),
                passkey: var("MPESA_PASSKEY"),
                transaction_type,
                callback_base_url: var("MPESA_CALLBACK_BASE_URL").trim_end_matches('/').to_string(),
                callback_token: var("MPESA_CALLBACK_TOKEN"),
            },
            stripe: StripeConfig {
                secret_key: var("STRIPE_SECRET_KEY"),
                webhook_secret: var("STRIPE_WEBHOOK_SECRET"),
                success_url: var("STRIPE_SUCCESS_URL"),
                cancel_url: var("STRIPE_CANCEL_URL"),
            },
            resend: ResendConfig {
                api_key: var("RESEND_API_KEY"),
                from: var("RESEND_FROM"),
                reset_password_url: var("RESET_PASSWORD_URL"),
            },
        })
    }

    pub fn from_env() -> Result<Config, String> {
        Self::from_lookup(|k| std::env::var(k).ok())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::HashMap;

    fn cfg(pairs: &[(&str, &str)]) -> Result<Config, String> {
        let map: HashMap<String, String> = pairs.iter().map(|(k, v)| (k.to_string(), v.to_string())).collect();
        Config::from_lookup(|k| map.get(k).cloned())
    }

    #[test]
    fn database_url_is_required() {
        assert!(cfg(&[]).unwrap_err().contains("DATABASE_URL"));
    }

    #[test]
    fn pool_defaults_and_overrides() {
        let c = cfg(&[("DATABASE_URL", "postgres://x")]).unwrap();
        assert_eq!(c.pool.max_connections, 10);
        assert_eq!(c.pool.max_lifetime, Duration::from_secs(1800));
        let c = cfg(&[
            ("DATABASE_URL", "postgres://x"),
            ("DB_MAX_OPEN_CONNS", "25"),
            ("DB_CONN_MAX_IDLE_TIME", "90s"),
        ])
        .unwrap();
        assert_eq!(c.pool.max_connections, 25);
        assert_eq!(c.pool.idle_timeout, Duration::from_secs(90));
    }

    #[test]
    fn unsafe_pool_values_are_rejected_with_variable_name() {
        let e = cfg(&[("DATABASE_URL", "postgres://x"), ("DB_MAX_OPEN_CONNS", "0")]).unwrap_err();
        assert!(e.contains("DB_MAX_OPEN_CONNS"));
        let e = cfg(&[("DATABASE_URL", "postgres://x"), ("DB_CONN_MAX_LIFETIME", "soon")]).unwrap_err();
        assert!(e.contains("DB_CONN_MAX_LIFETIME"));
    }

    #[test]
    fn durations_parse() {
        assert_eq!(parse_duration("1h30m"), Some(Duration::from_secs(5400)));
        assert_eq!(parse_duration("0s"), None);
        assert_eq!(parse_duration("10"), None);
    }
}
