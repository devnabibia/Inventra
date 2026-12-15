//! API error type. Every error is rendered as `{"error": "..."}`.

use axum::http::StatusCode;
use axum::response::{IntoResponse, Response};
use axum::Json;
use serde_json::json;

#[derive(Debug)]
pub enum ApiError {
    /// An error with a client-visible message and a specific HTTP status.
    Status(StatusCode, String),
    /// An unexpected failure. Details are logged, never returned to the client.
    Internal(String),
}

pub type ApiResult<T> = Result<T, ApiError>;

/// Shorthand: `err(404, "branch not found")`.
pub fn err(status: u16, msg: impl Into<String>) -> ApiError {
    ApiError::Status(StatusCode::from_u16(status).expect("valid status"), msg.into())
}

impl ApiError {
    pub fn internal(msg: impl std::fmt::Display) -> Self {
        ApiError::Internal(msg.to_string())
    }
}

/// True when the database rejected a statement because of a UNIQUE constraint.
pub fn is_unique_violation(e: &sqlx::Error) -> bool {
    matches!(e, sqlx::Error::Database(d) if d.code().as_deref() == Some("23505"))
}

impl From<sqlx::Error> for ApiError {
    fn from(e: sqlx::Error) -> Self {
        if let sqlx::Error::Database(db) = &e {
            // unique, foreign-key and check violations are caller conflicts
            if matches!(db.code().as_deref(), Some("23505" | "23503" | "23514")) {
                return err(409, "conflict: duplicate value or constraint violation");
            }
        }
        ApiError::Internal(e.to_string())
    }
}

impl IntoResponse for ApiError {
    fn into_response(self) -> Response {
        match self {
            ApiError::Status(status, msg) => (status, Json(json!({ "error": msg }))).into_response(),
            ApiError::Internal(detail) => {
                tracing::error!("internal error: {detail}");
                (
                    StatusCode::INTERNAL_SERVER_ERROR,
                    Json(json!({ "error": "internal server error" })),
                )
                    .into_response()
            }
        }
    }
}
