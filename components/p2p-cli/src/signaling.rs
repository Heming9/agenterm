//! Bounded HTTPS signaling. Only SDP is sent through this service.
use crate::failure::{self, Failure};
use serde::Deserialize;
use std::{
    io::Read,
    path::PathBuf,
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    },
    time::{Duration, Instant, SystemTime},
};

#[derive(Clone, Deserialize, serde::Serialize)]
#[serde(deny_unknown_fields)]
pub struct Config {
    pub signal_url: String,
    pub session: String,
    pub token: String,
    #[serde(default = "default_stun")]
    pub stun: String,
    #[serde(default = "default_timeout")]
    pub timeout_seconds: u64,
    #[serde(default = "default_limit")]
    pub max_bytes: u64,
    pub cancel_file: Option<PathBuf>,
    pub bind_ip: Option<std::net::Ipv4Addr>,
    pub offerer: Option<bool>,
    pub client_id: Option<String>,
    #[serde(default = "register_by_default")]
    pub register: bool,
}
fn register_by_default() -> bool {
    true
}
fn default_stun() -> String {
    "stun.l.google.com:19302".into()
}
fn default_timeout() -> u64 {
    600
}
fn default_limit() -> u64 {
    10 * 1024 * 1024 * 1024
}

impl Config {
    pub fn load(path: &str) -> Result<Self, Box<dyn std::error::Error>> {
        let config: Self = if path == "-" {
            serde_json::from_reader(std::io::stdin().lock().take(16 * 1024))?
        } else {
            serde_json::from_reader(std::fs::File::open(path)?.take(16 * 1024))?
        };
        config.validate()?;
        Ok(config)
    }
    pub fn validate(&self) -> Result<(), Box<dyn std::error::Error>> {
        let config = self;
        let url = ureq::http::Uri::try_from(config.signal_url.as_str())?;
        let local = matches!(url.host(), Some("127.0.0.1" | "localhost" | "[::1]"));
        if url.scheme_str() != Some("https") && !(local && url.scheme_str() == Some("http")) {
            return Err("signaling requires HTTPS (HTTP is allowed only on loopback)".into());
        }
        if url.authority().is_some_and(|a| a.as_str().contains('@')) || url.query().is_some() {
            return Err("signaling URL must not contain credentials or query parameters".into());
        }
        if ![&config.token, &config.session]
            .iter()
            .all(|s| s.len() >= 32 && s.len() <= 128 && s.bytes().all(|b| b.is_ascii_hexdigit()))
        {
            return Err("session and token must each be 32..128 hex characters".into());
        }
        if !(1..=3600).contains(&config.timeout_seconds) {
            return Err("timeout must be 1..3600 seconds".into());
        }
        if config.client_id.as_ref().is_some_and(|id| {
            id.is_empty()
                || id.len() > 64
                || !id
                    .bytes()
                    .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
        }) {
            return Err("invalid client ID".into());
        }
        Ok(())
    }
    pub fn canceled(&self, flag: &AtomicBool) -> bool {
        flag.load(Ordering::Relaxed) || self.cancel_file.as_ref().is_some_and(|p| p.exists())
    }
}

pub(crate) fn agent() -> ureq::Agent {
    let builder = ureq::Agent::config_builder()
        .timeout_global(Some(Duration::from_secs(4)))
        .max_redirects(0)
        .http_status_as_error(false);
    #[cfg(any(target_os = "macos", windows))]
    let builder = builder.tls_config(
        ureq::tls::TlsConfig::builder()
            .provider(ureq::tls::TlsProvider::NativeTls)
            .root_certs(ureq::tls::RootCerts::PlatformVerifier)
            .build(),
    );
    builder.build().into()
}

type SignalResult<T> = Result<T, Failure>;

fn status_failure(response: &ureq::http::Response<ureq::Body>, operation: &str) -> Failure {
    let status = response.status().as_u16();
    let fallback = match status {
        401 => "unauthorized",
        403 => "forbidden",
        404 => "not_found",
        405 => "method_not_allowed",
        408 | 504 => "request_timeout",
        409 => "p2p_signal_conflict",
        413 => "payload_too_large",
        429 => "rate_limited",
        502 => "invalid_response",
        503 => "service_unavailable",
        500..=599 => "internal_error",
        _ => "invalid_request",
    };
    let code = response
        .headers()
        .get("x-agenterm-error-code")
        .and_then(|value| value.to_str().ok())
        .map_or_else(
            || fallback.to_owned(),
            |value| failure::wire_code(value, fallback),
        );
    Failure::new(code, format!("{operation} rejected (HTTP {status})"))
}

fn retry_transport(error: &ureq::Error) -> bool {
    matches!(
        error,
        ureq::Error::Io(_)
            | ureq::Error::Timeout(_)
            | ureq::Error::HostNotFound
            | ureq::Error::ConnectionFailed
    )
}

fn transport_failure(error: ureq::Error) -> Failure {
    let code = match error {
        ureq::Error::Protocol(_) | ureq::Error::Http(_) => "invalid_response",
        ureq::Error::Timeout(_) => "request_timeout",
        ureq::Error::Tls(_) => "tls_handshake_failed",
        #[cfg(any(target_os = "macos", windows))]
        ureq::Error::NativeTls(_) => "tls_handshake_failed",
        #[cfg(not(any(target_os = "macos", windows)))]
        ureq::Error::Rustls(_) => "tls_handshake_failed",
        _ => "network_error",
    };
    Failure::new(code, error.to_string())
}

fn canceled() -> Failure {
    Failure::new("request_canceled", "signaling canceled")
}

fn attempt(
    config: &Config,
    stop: &AtomicBool,
    deadline: Instant,
    operation: &str,
    mut send: impl FnMut() -> Result<ureq::http::Response<ureq::Body>, ureq::Error>,
    ready: impl Fn(u16) -> bool,
    polls: bool,
) -> SignalResult<ureq::http::Response<ureq::Body>> {
    let mut last_failure = None;
    loop {
        if config.canceled(stop) {
            return Err(canceled());
        }
        if Instant::now() >= deadline {
            return Err(last_failure.unwrap_or_else(|| {
                Failure::new("request_timeout", format!("{operation} timed out"))
            }));
        }
        let wait = match send() {
            Ok(response) if ready(response.status().as_u16()) => return Ok(response),
            Ok(response) => {
                let status = response.status().as_u16();
                if polls && status == 204 {
                    last_failure = None;
                    Duration::from_millis(200)
                } else {
                    let failure = status_failure(&response, operation);
                    if !matches!(status, 408 | 429 | 500..=599) {
                        return Err(failure);
                    }
                    last_failure = Some(failure);
                    let delay = response
                        .headers()
                        .get("retry-after")
                        .and_then(|value| value.to_str().ok())
                        .and_then(|value| {
                            let value = value.trim();
                            value.parse().ok().map(Duration::from_secs).or_else(|| {
                                httpdate::parse_http_date(value)
                                    .ok()?
                                    .duration_since(SystemTime::now())
                                    .ok()
                            })
                        })
                        .unwrap_or_default();
                    delay.max(if status == 429 {
                        Duration::from_secs(1)
                    } else {
                        Duration::from_millis(200)
                    })
                }
            }
            Err(error) => {
                let transient = retry_transport(&error);
                let failure = transport_failure(error);
                if !transient {
                    return Err(failure);
                }
                last_failure = Some(failure);
                Duration::from_millis(200)
            }
        };
        let until = Instant::now() + wait.min(deadline.saturating_duration_since(Instant::now()));
        while Instant::now() < until {
            if config.canceled(stop) {
                return Err(canceled());
            }
            std::thread::sleep(
                Duration::from_millis(50).min(until.saturating_duration_since(Instant::now())),
            );
        }
    }
}

fn read_json(
    mut response: ureq::http::Response<ureq::Body>,
    limit: u64,
) -> SignalResult<serde_json::Value> {
    let invalid = || {
        Failure::new(
            "invalid_response",
            "invalid or oversized signaling response",
        )
    };
    let body = response
        .body_mut()
        .with_config()
        .limit(limit)
        .read_to_string()
        .map_err(|_| invalid())?;
    serde_json::from_str(&body).map_err(|_| invalid())
}

pub fn register(config: &mut Config, stop: &AtomicBool) -> SignalResult<()> {
    if !config.register {
        return Ok(());
    }
    let url = format!(
        "{}/v1/{}/register",
        config.signal_url.trim_end_matches('/'),
        config.session
    );
    let client = agent();
    // Registering the same room and role repeatedly is idempotent.
    let response = attempt(
        config,
        stop,
        Instant::now() + Duration::from_secs(config.timeout_seconds.min(12)),
        "registration",
        || {
            client
                .post(&url)
                .header("Authorization", format!("Bearer {}", config.token))
                .header("Content-Type", "application/json")
                .send(b"{}")
        },
        |status| status == 200,
        false,
    )?;
    let data = read_json(response, 16384)?;
    let missing = |field| Failure::new("invalid_response", format!("registration missing {field}"));
    config.offerer = Some(
        data["offerer"]
            .as_bool()
            .ok_or_else(|| missing("offerer"))?,
    );
    config.client_id = Some(
        data["client_id"]
            .as_str()
            .ok_or_else(|| missing("client ID"))?
            .into(),
    );
    config.stun = data["stun"]
        .as_str()
        .ok_or_else(|| missing("STUN configuration"))?
        .into();
    config
        .validate()
        .map_err(|e| Failure::new("invalid_response", e.to_string()))
}

pub fn publish(config: &Config, kind: &str, sdp: &str, stop: &AtomicBool) -> SignalResult<()> {
    let body = serde_json::to_vec(&serde_json::json!({"type":kind,"sdp":sdp}))
        .map_err(|e| Failure::new("invalid_request", e.to_string()))?;
    let url = format!(
        "{}/v1/{}/{}",
        config.signal_url.trim_end_matches('/'),
        config.session,
        kind
    );
    let client = agent();
    // Retries replay the exact same byte sequence. The server rejects different SDP.
    attempt(
        config,
        stop,
        Instant::now() + Duration::from_secs(config.timeout_seconds),
        "signaling publish",
        || {
            client
                .put(&url)
                .header("Authorization", format!("Bearer {}", config.token))
                .header("Content-Type", "application/json")
                .send(&body)
        },
        |status| matches!(status, 200 | 201),
        false,
    )?;
    Ok(())
}

pub fn fetch(config: &Config, kind: &str, stop: &AtomicBool) -> SignalResult<String> {
    let url = format!(
        "{}/v1/{}/{}",
        config.signal_url.trim_end_matches('/'),
        config.session,
        kind
    );
    let client = agent();
    let response = attempt(
        config,
        stop,
        Instant::now() + Duration::from_secs(config.timeout_seconds),
        "signaling fetch",
        || {
            client
                .get(&url)
                .header("Authorization", format!("Bearer {}", config.token))
                .call()
        },
        |status| status == 200,
        true,
    )?;
    let data = read_json(response, 128 * 1024)?;
    if data["type"] != kind {
        return Err(Failure::new(
            "invalid_response",
            "unexpected signaling type",
        ));
    }
    data["sdp"]
        .as_str()
        .map(String::from)
        .ok_or_else(|| Failure::new("invalid_response", "missing SDP"))
}

// Keep worker lifetime bounded and join on every exit, including cancellation.
pub struct Worker {
    handle: Option<std::thread::JoinHandle<SignalResult<String>>>,
    stop: Arc<AtomicBool>,
}
impl Worker {
    fn spawn(task: impl FnOnce(&AtomicBool) -> SignalResult<String> + Send + 'static) -> Self {
        let stop = Arc::new(AtomicBool::new(false));
        let flag = stop.clone();
        Self {
            handle: Some(std::thread::spawn(move || task(&flag))),
            stop,
        }
    }
    pub fn start(config: Config, own: Option<String>) -> Self {
        Self::spawn(move |stop| {
            if let Some(sdp) = own {
                publish(&config, "offer", &sdp, stop)?;
                fetch(&config, "answer", stop)
            } else {
                fetch(&config, "offer", stop)
            }
        })
    }
    pub fn answer(config: Config, sdp: String) -> Self {
        Self::spawn(move |stop| publish(&config, "answer", &sdp, stop).map(|_| String::new()))
    }
    pub fn receive_candidate(config: Config, local: Option<String>) -> Self {
        Self::spawn(move |stop| {
            if let Some(sdp) = local {
                publish(&config, "candidate", &sdp, stop)?;
            }
            fetch(&config, "candidate", stop)
        })
    }
    pub fn publish_candidate(config: Config, sdp: String) -> Self {
        Self::spawn(move |stop| publish(&config, "candidate", &sdp, stop).map(|_| String::new()))
    }
    pub fn cancel(&self) {
        self.stop.store(true, Ordering::Relaxed);
    }
    pub fn result(&mut self) -> Option<SignalResult<String>> {
        if !self.handle.as_ref()?.is_finished() {
            return None;
        }
        Some(
            self.handle.take().unwrap().join().unwrap_or_else(|_| {
                Err(Failure::new("internal_error", "signaling worker panicked"))
            }),
        )
    }
}
impl Drop for Worker {
    fn drop(&mut self) {
        if let Some(handle) = self.handle.take() {
            self.stop.store(true, Ordering::Relaxed);
            let _ = handle.join();
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::cell::Cell;

    fn config() -> Config {
        Config {
            signal_url: "http://127.0.0.1".into(),
            session: "00".repeat(16),
            token: "11".repeat(32),
            stun: "none".into(),
            timeout_seconds: 2,
            max_bytes: default_limit(),
            cancel_file: None,
            bind_ip: None,
            offerer: None,
            client_id: None,
            register: true,
        }
    }

    #[test]
    fn signaling_honors_rate_limit_and_preserves_permanent_reason() {
        let calls = Cell::new(0);
        let start = Instant::now();
        let result = attempt(
            &config(),
            &AtomicBool::new(false),
            start + Duration::from_secs(3),
            "registration",
            || {
                calls.set(calls.get() + 1);
                let response = if calls.get() == 1 {
                    ureq::http::Response::builder()
                        .status(429)
                        .header("retry-after", "1")
                        .header("x-agenterm-error-code", "auth_rate_limited")
                } else {
                    ureq::http::Response::builder()
                        .status(403)
                        .header("x-agenterm-error-code", "p2p_wrong_role")
                };
                Ok(response
                    .body(ureq::Body::builder().data(Vec::new()))
                    .unwrap())
            },
            |status| status == 200,
            false,
        );
        let Err(failure) = result else {
            panic!("registration unexpectedly succeeded")
        };
        assert_eq!(failure.code, "p2p_wrong_role");
        assert_eq!(calls.get(), 2);
        assert!(start.elapsed() >= Duration::from_secs(1));
    }

    #[test]
    fn signaling_does_not_wait_past_deadline_for_a_retry() {
        let calls = Cell::new(0);
        let result = attempt(
            &config(),
            &AtomicBool::new(false),
            Instant::now() + Duration::from_millis(80),
            "fetch",
            || {
                calls.set(calls.get() + 1);
                Ok(ureq::http::Response::builder()
                    .status(429)
                    .header("retry-after", "600")
                    .header("x-agenterm-error-code", "auth_rate_limited")
                    .body(ureq::Body::builder().data(Vec::new()))
                    .unwrap())
            },
            |status| status == 200,
            true,
        );
        let Err(failure) = result else {
            panic!("fetch unexpectedly succeeded")
        };
        assert_eq!(calls.get(), 1);
        assert_eq!(failure.code, "auth_rate_limited");
    }
}
