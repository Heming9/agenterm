use std::{error::Error, fmt, io};

#[derive(Debug)]
pub struct Failure {
    pub code: String,
    pub message: String,
}

impl Failure {
    pub fn new(code: impl Into<String>, message: impl Into<String>) -> Self {
        Self {
            code: code.into(),
            message: message.into(),
        }
    }
}

impl fmt::Display for Failure {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.message)
    }
}

impl Error for Failure {}

pub fn code(error: &(dyn Error + 'static), fallback: &str) -> String {
    if let Some(error) = error.downcast_ref::<Failure>() {
        return error.code.clone();
    }
    let reason = match error.downcast_ref::<io::Error>().map(io::Error::kind) {
        Some(io::ErrorKind::NotFound) => "not_found",
        Some(io::ErrorKind::PermissionDenied) => "forbidden",
        Some(io::ErrorKind::AlreadyExists) => "conflict",
        Some(io::ErrorKind::TimedOut) => "request_timeout",
        Some(io::ErrorKind::InvalidInput) => "invalid_request",
        _ => fallback,
    };
    reason.into()
}

pub fn wire_code(value: &str, fallback: &str) -> String {
    if !value.is_empty()
        && value.len() <= 64
        && value
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_')
    {
        value.into()
    } else {
        fallback.into()
    }
}
