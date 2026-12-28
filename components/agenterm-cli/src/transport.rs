use crate::{
    p2p::{self, Bootstrap},
    protocol::{self, Address, Result, Token, VERSION, WIRE_VERSION, error_code as code},
    terminal::{ApiError, Manager},
    ui,
};
use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD as B64};
use serde_json::{Value, json};
use std::{
    collections::HashMap,
    io::{self, Read, Write},
    net::{TcpStream, ToSocketAddrs},
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
        mpsc,
    },
    time::{Duration, Instant, SystemTime},
};
use tungstenite::{
    client::IntoClientRequest,
    http::HeaderMap,
    protocol::{Message, WebSocketConfig},
    stream::MaybeTlsStream,
};

const CONNECTION_SLOT_RETRY_SECS: u64 = 15;

fn tcp(a: &Address) -> Result<TcpStream> {
    let addresses = (a.host.as_str(), a.port)
        .to_socket_addrs()
        .map_err(|e| e.to_string())?;
    let mut last = "server has no addresses".to_string();
    for address in addresses {
        match TcpStream::connect_timeout(&address, Duration::from_secs(10)) {
            Ok(s) => {
                s.set_read_timeout(Some(Duration::from_secs(15)))
                    .map_err(|e| e.to_string())?;
                s.set_write_timeout(Some(Duration::from_secs(10)))
                    .map_err(|e| e.to_string())?;
                let _ = s.set_nodelay(true);
                return Ok(s);
            }
            Err(e) => last = e.to_string(),
        }
    }
    Err(last)
}
fn stream(a: &Address) -> std::result::Result<MaybeTlsStream<TcpStream>, Failure> {
    let tcp = tcp(a)?;
    if a.secure() {
        let tls_error = |message| Failure::permanent(code::TLS_HANDSHAKE_FAILED, message);
        let mut builder = native_tls::TlsConnector::builder();
        if let Some(path) = std::env::var_os("AGENTERM_CA_FILE") {
            let pem = std::fs::read(path).map_err(|e| tls_error(e.to_string()))?;
            let certificate =
                native_tls::Certificate::from_pem(&pem).map_err(|e| tls_error(e.to_string()))?;
            builder.add_root_certificate(certificate);
        }
        let tls = builder
            .build()
            .map_err(|e| tls_error(e.to_string()))?
            .connect(&a.host, tcp)
            .map_err(|e| tls_error(e.to_string()))?;
        Ok(MaybeTlsStream::NativeTls(tls))
    } else {
        Ok(MaybeTlsStream::Plain(tcp))
    }
}

fn invitation_request<T>(
    a: &Address,
    method: &str,
    decode: impl FnOnce(u16, &[httparse::Header<'_>], &[u8]) -> Result<T>,
) -> Result<T> {
    let mut stream = stream(a).map_err(|failure| failure.describe())?;
    let io_error = |error: io::Error| {
        let reason = match error.kind() {
            io::ErrorKind::TimedOut | io::ErrorKind::WouldBlock => code::REQUEST_TIMEOUT,
            _ => code::NETWORK_ERROR,
        };
        protocol::describe_error(reason, &error.to_string())
    };
    let invalid_response =
        |message: &str| protocol::describe_error(code::INVALID_RESPONSE, message);
    write!(stream,"{method} {} HTTP/1.1\r\nHost: {}\r\nX-Agenterm-Version: {WIRE_VERSION}\r\nX-Agenterm-Release-Version: {VERSION}\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",a.path,a.authority).map_err(io_error)?;
    // The endpoint returns at most a small JSON token. Bound headers and body;
    // redirects are rejected so credentials never follow an untrusted Location.
    let mut bytes = Vec::new();
    let mut block = [0; 2048];
    let metadata_deadline = (method == "HEAD").then(|| Instant::now() + Duration::from_secs(15));
    loop {
        if let Some(deadline) = metadata_deadline {
            let remaining = deadline.saturating_duration_since(Instant::now());
            if remaining.is_zero() {
                return Err(io_error(io::ErrorKind::TimedOut.into()));
            }
            let socket = match &stream {
                MaybeTlsStream::Plain(socket) => socket,
                MaybeTlsStream::NativeTls(tls) => tls.get_ref(),
                _ => unreachable!(),
            };
            socket.set_read_timeout(Some(remaining)).map_err(io_error)?;
        }
        let n = stream.read(&mut block).map_err(io_error)?;
        if n == 0 {
            break;
        }
        let previous = bytes.len();
        bytes.extend_from_slice(&block[..n]);
        if bytes.len() > 65536 {
            return Err(invalid_response("invitation response too large"));
        }
        // HEAD has no body. A server can keep the connection open after
        // sending the headers, so finish metadata validation without EOF.
        if metadata_deadline.is_some()
            && bytes[previous.saturating_sub(3)..]
                .windows(4)
                .any(|w| w == b"\r\n\r\n")
        {
            break;
        }
    }
    let mut headers = [httparse::EMPTY_HEADER; 64];
    let mut response = httparse::Response::new(&mut headers);
    let start = match response
        .parse(&bytes)
        .map_err(|e| invalid_response(&e.to_string()))?
    {
        httparse::Status::Complete(n) => n,
        _ => return Err(invalid_response("incomplete HTTP response")),
    };
    decode(
        response.code.unwrap_or(0),
        response.headers,
        &bytes[start..],
    )
}

fn header_value<'a>(headers: &[httparse::Header<'a>], key: &str) -> &'a str {
    headers
        .iter()
        .find(|h| h.name.eq_ignore_ascii_case(key))
        .and_then(|h| std::str::from_utf8(h.value).ok())
        .unwrap_or("")
}

pub fn invitation_temporary_only(a: &Address) -> Result<bool> {
    // Reading the invitation metadata does not redeem the short code.
    invitation_request(a, "HEAD", |status, headers, _| {
        let header = |key: &str| Some(header_value(headers, key)).filter(|value| !value.is_empty());
        match status {
            200 => {
                if let Some(peer) = header("x-agenterm-version") {
                    check_peer_version(peer)?;
                }
                Ok(header(protocol::CONNECTION_MODE_HEADER)
                    == Some(protocol::TEMPORARY_CONNECTION_MODE))
            }
            // Older invitation endpoints only supported GET and POST.
            405 if header(protocol::ERROR_CODE_HEADER).is_none() => Ok(false),
            _ => Err(http_failure(status, header, true).describe()),
        }
    })
}

pub fn redeem(a: &Address) -> Result<Token> {
    invitation_request(a, "POST", |status, headers, raw| {
        let header = |key: &str| header_value(headers, key);
        if status != 200 {
            return Err(http_failure(
                status,
                |key| Some(header(key)).filter(|v| !v.is_empty()),
                true,
            )
            .describe());
        }
        check_peer_version(header("x-agenterm-version"))?;
        let invalid_response =
            |message: &str| protocol::describe_error(code::INVALID_RESPONSE, message);
        let body = if header("Transfer-Encoding").eq_ignore_ascii_case("chunked") {
            unchunk(raw).map_err(|e| invalid_response(&e))?
        } else {
            if !header("Content-Length").is_empty()
                && header("Content-Length").parse::<usize>().ok() != Some(raw.len())
            {
                return Err(invalid_response("incomplete HTTP body"));
            }
            raw.to_vec()
        };
        if body.len() > 4096 {
            return Err(invalid_response("token response too large"));
        }
        let value: Value =
            serde_json::from_slice(&body).map_err(|e| invalid_response(&e.to_string()))?;
        let token = value["token"]
            .as_str()
            .ok_or_else(|| invalid_response("missing connection token"))?;
        Token::decode(token).map_err(|e| invalid_response(&e))
    })
}
fn unchunk(mut data: &[u8]) -> Result<Vec<u8>> {
    let mut out = vec![];
    loop {
        let end = data
            .windows(2)
            .position(|w| w == b"\r\n")
            .ok_or("invalid chunk header")?;
        let text = std::str::from_utf8(&data[..end])
            .map_err(|_| "invalid chunk size")?
            .split(';')
            .next()
            .unwrap();
        let size = usize::from_str_radix(text, 16).map_err(|_| "invalid chunk size")?;
        data = &data[end + 2..];
        if size == 0 {
            return Ok(out);
        }
        if size > 4096 - out.len() || data.len() < size + 2 || &data[size..size + 2] != b"\r\n" {
            return Err("invalid chunk body".into());
        }
        out.extend_from_slice(&data[..size]);
        data = &data[size + 2..];
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum FailureKind {
    Retry,
    Permanent,
    ConnectionLimit,
}

#[derive(Debug)]
struct Failure {
    code: String,
    message: String,
    kind: FailureKind,
    retry_after: u64,
    online: Duration,
}

impl Failure {
    fn permanent(code: &str, message: impl Into<String>) -> Self {
        Self {
            code: code.into(),
            message: message.into(),
            kind: FailureKind::Permanent,
            retry_after: 0,
            online: Duration::ZERO,
        }
    }

    fn describe(&self) -> String {
        let mut detail = protocol::describe_error(&self.code, &self.message);
        if self.retry_after > 0 {
            detail.push_str(&format!(
                " ({})",
                ui::text(
                    &format!("retry after {}s", self.retry_after),
                    &format!("请在 {} 秒后重试", self.retry_after),
                )
            ));
        }
        detail
    }
}

impl From<String> for Failure {
    fn from(message: String) -> Self {
        Self {
            kind: FailureKind::Retry,
            ..Self::permanent(code::NETWORK_ERROR, message)
        }
    }
}

type Attempt = std::result::Result<(), Failure>;

fn check_peer_version(peer: &str) -> Result<()> {
    protocol::check_version(peer)
        .map_err(|message| protocol::describe_error(code::CLIENT_VERSION_INCOMPATIBLE, &message))
}

fn http_failure<'a>(
    status: u16,
    header: impl Fn(&str) -> Option<&'a str>,
    invitation: bool,
) -> Failure {
    let reason = header(protocol::ERROR_CODE_HEADER)
        .filter(|value| {
            !value.is_empty()
                && value.len() <= 64
                && value
                    .bytes()
                    .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_')
        })
        .unwrap_or_else(|| match status {
            401 if invitation => code::INVALID_INVITATION,
            401 => code::UNAUTHORIZED,
            403 if header(protocol::CONNECTION_MODE_HEADER)
                == Some(protocol::TEMPORARY_CONNECTION_MODE) =>
            {
                code::TEMPORARY_MODE_REQUIRED
            }
            403 => "forbidden",
            404 => "not_found",
            405 => "method_not_allowed",
            408 | 504 => code::REQUEST_TIMEOUT,
            413 => "payload_too_large",
            426 => code::CLIENT_VERSION_INCOMPATIBLE,
            429 => code::RATE_LIMITED,
            502 => code::INVALID_RESPONSE,
            503 => code::SERVICE_UNAVAILABLE,
            500..=599 => "internal_error",
            _ => code::INVALID_REQUEST,
        });
    let kind = match status {
        429 if reason == code::CONNECTION_LIMIT_REACHED => FailureKind::ConnectionLimit,
        408 | 429 | 500..=599 => FailureKind::Retry,
        _ => FailureKind::Permanent,
    };
    let message = match reason {
        code::TEMPORARY_MODE_REQUIRED => ui::tr("connection.mode.temporary.required").into(),
        code::CLIENT_VERSION_INCOMPATIBLE => {
            let peer = header("x-agenterm-version").unwrap_or("");
            protocol::check_version(peer).err().unwrap_or_else(|| {
                format!("server rejected client protocol {WIRE_VERSION} (HTTP {status})")
            })
        }
        code::RUNTIME_INCOMPATIBLE => "Agenterm runtime protocol is incompatible".into(),
        code::RUNTIME_UNAVAILABLE => "Agenterm runtime unavailable".into(),
        code::AUTH_RATE_LIMITED => {
            ui::text("Too many authentication attempts.", "认证尝试过多。").into()
        }
        _ if invitation => format!("invitation or short code rejected (HTTP {status})"),
        _ => format!("server rejected connection (HTTP {status})"),
    };
    Failure {
        code: reason.into(),
        message,
        kind,
        retry_after: header("retry-after")
            .map(retry_after_seconds)
            .unwrap_or_default(),
        online: Duration::ZERO,
    }
}

fn retry_after_seconds(value: &str) -> u64 {
    let value = value.trim();
    value.parse().unwrap_or_else(|_| {
        httpdate::parse_http_date(value)
            .ok()
            .and_then(|date| date.duration_since(SystemTime::now()).ok())
            .map_or(0, |delay| {
                delay.as_secs() + u64::from(delay.subsec_nanos() != 0)
            })
    })
}

fn handshake_failure(status: u16, headers: &HeaderMap) -> Failure {
    http_failure(
        status,
        |name| headers.get(name).and_then(|value| value.to_str().ok()),
        false,
    )
}

fn api_failure(id: &str, error: ApiError) -> Value {
    json!({"type": "api_result", "id": id, "error": error.message, "error_code": error.code})
}

struct IdleTracker {
    manager: Manager,
    started: Arc<AtomicBool>,
    done: Arc<AtomicBool>,
    p2p_active: Arc<AtomicBool>,
    worker: Option<std::thread::JoinHandle<()>>,
}

impl IdleTracker {
    fn new(manager: &Manager, stopped: &Arc<AtomicBool>, timeout: Option<Duration>) -> Self {
        let started = Arc::new(AtomicBool::new(false));
        let done = Arc::new(AtomicBool::new(false));
        let p2p_active = Arc::new(AtomicBool::new(false));
        let worker = timeout.map(|timeout| {
            let manager = manager.clone();
            let stopped = stopped.clone();
            let started = started.clone();
            let done = done.clone();
            let p2p_active = p2p_active.clone();
            std::thread::spawn(move || {
                while !done.load(Ordering::SeqCst) && !stopped.load(Ordering::SeqCst) {
                    if started.load(Ordering::SeqCst)
                        && !p2p_active.load(Ordering::SeqCst)
                        && manager.idle_for() >= timeout
                    {
                        manager.reporter().message(
                            "Disconnected after 5 minutes of inactivity.",
                            "连接已因 5 分钟无操作自动断开。",
                        );
                        stopped.store(true, Ordering::SeqCst);
                        break;
                    }
                    std::thread::sleep(Duration::from_millis(50));
                }
            })
        });
        Self {
            manager: manager.clone(),
            started,
            done,
            p2p_active,
            worker,
        }
    }

    fn connected(&self) {
        // Only the network loop calls this method. Publish started after touch
        // so a long initial connection attempt cannot immediately expire it.
        if !self.started.load(Ordering::SeqCst) {
            self.manager.touch();
            self.started.store(true, Ordering::SeqCst);
        }
    }

    fn p2p_activity(&self, active: bool) {
        self.manager.touch();
        self.p2p_active.store(active, Ordering::SeqCst);
    }
}

impl Drop for IdleTracker {
    fn drop(&mut self) {
        self.done.store(true, Ordering::SeqCst);
        if let Some(worker) = self.worker.take() {
            let _ = worker.join();
        }
    }
}

pub fn run(
    t: &Token,
    manager: &Manager,
    stopped: &Arc<AtomicBool>,
    started: Instant,
    mut register_link: bool,
) -> Result<()> {
    let idle = IdleTracker::new(
        manager,
        stopped,
        manager.temporary().then_some(Duration::from_secs(300)),
    );
    let mut resume = String::new();
    let mut delay = 1;
    let mut attempt = 0;
    let mut waiting_for_slot = false;
    let mut started = started;
    while !stopped.load(Ordering::SeqCst) {
        match once(
            t,
            manager,
            stopped,
            &idle,
            &mut resume,
            started,
            &mut register_link,
        ) {
            Ok(()) => return Ok(()),
            Err(e) if stopped.load(Ordering::SeqCst) => {
                let _ = e;
                return Ok(());
            }
            Err(e) if e.kind == FailureKind::Permanent => return Err(e.describe()),
            Err(e) => {
                if e.online.as_secs() >= 60 {
                    delay = 1;
                    attempt = 0;
                }
                let was_waiting = waiting_for_slot;
                waiting_for_slot = e.kind == FailureKind::ConnectionLimit;
                let wait = if waiting_for_slot {
                    if !was_waiting {
                        manager.reporter().waiting_for_connection_slot();
                    }
                    delay.max(e.retry_after).max(CONNECTION_SLOT_RETRY_SECS)
                } else {
                    attempt += 1;
                    let wait = delay.max(e.retry_after);
                    manager.reporter().retry(
                        if ui::zh() {
                            format!("连接断开或失败（已连接 {}）：{}。第 {attempt} 次重试将在 {wait}s 后开始。", duration_text(e.online), protocol::describe_error(&e.code, &e.message))
                        } else {
                            format!("Connection lost or failed (online {}): {}. Retry #{attempt} in {wait}s.", duration_text(e.online), protocol::describe_error(&e.code, &e.message))
                        }, wait,
                    );
                    wait
                };
                let wait_started = Instant::now();
                while wait_started.elapsed() < Duration::from_secs(wait)
                    && !stopped.load(Ordering::SeqCst)
                {
                    std::thread::sleep(Duration::from_millis(50));
                }
                if !e.online.is_zero() {
                    started = Instant::now();
                }
                delay = (delay * 2).min(30);
                if !waiting_for_slot && !stopped.load(Ordering::SeqCst) {
                    manager.reporter().connecting(t);
                }
            }
        }
    }
    Ok(())
}
fn once(
    t: &Token,
    manager: &Manager,
    stopped: &Arc<AtomicBool>,
    idle: &IdleTracker,
    resume: &mut String,
    started: Instant,
    register_link: &mut bool,
) -> Attempt {
    let temporary = manager.temporary();
    let mut request = t
        .connection_url()
        .into_client_request()
        .map_err(|e| e.to_string())?;
    let headers = request.headers_mut();
    let mut add = |k: &'static str, v: &str| -> Result<()> {
        headers.insert(k, v.parse().map_err(|_| "invalid connection header")?);
        Ok(())
    };
    const TERMINAL_API: &str = "2";
    add("authorization", &format!("Bearer {}", t.secret))?;
    add("x-agenterm-version", WIRE_VERSION)?;
    add("x-agenterm-release-version", VERSION)?;
    add("x-agenterm-client-api", TERMINAL_API)?;
    add(
        "x-agenterm-platform",
        if cfg!(target_os = "macos") {
            "darwin"
        } else {
            std::env::consts::OS
        },
    )?;
    add(
        "x-agenterm-arch",
        match std::env::consts::ARCH {
            "x86_64" => "amd64",
            "aarch64" => "arm64",
            x => x,
        },
    )?;
    add(
        "x-agenterm-hostname",
        &B64.encode(crate::terminal::hostname()),
    )?;
    add(
        "x-agenterm-default-shell",
        &crate::terminal::default_shell(),
    )?;
    #[cfg(windows)]
    add(
        "x-agenterm-supported-shells",
        crate::terminal::supported_shells(),
    )?;
    add(
        "x-agenterm-default-cwd",
        &B64.encode(
            std::env::current_dir()
                .map_err(|e| e.to_string())?
                .to_string_lossy()
                .as_bytes(),
        ),
    )?;
    add(
        "x-agenterm-session-controls",
        if cfg!(unix) { "interrupt,eof" } else { "eof" },
    )?;
    if temporary {
        add(
            protocol::CONNECTION_MODE_HEADER,
            protocol::TEMPORARY_CONNECTION_MODE,
        )?;
    }
    if p2p::SUPPORTED {
        add("x-agenterm-p2p", "1")?;
    }
    if !resume.is_empty() {
        add("x-agenterm-resume-credential", resume)?;
    }
    let socket = stream(&t.address)?;
    if stopped.load(Ordering::SeqCst) {
        return Ok(());
    }
    let config = WebSocketConfig::default()
        .max_message_size(Some(2 << 20))
        .max_frame_size(Some(2 << 20));
    let (mut ws, response) = tungstenite::client::client_with_config(request, socket, Some(config))
        .map_err(|e| {
            if let tungstenite::HandshakeError::Failure(tungstenite::Error::Http(r)) = &e {
                return handshake_failure(r.status().as_u16(), r.headers());
            }
            match e {
                tungstenite::HandshakeError::Failure(tungstenite::Error::Protocol(
                    tungstenite::error::ProtocolError::HandshakeIncomplete
                    | tungstenite::error::ProtocolError::ResetWithoutClosingHandshake,
                )) => Failure::from(e.to_string()),
                tungstenite::HandshakeError::Failure(
                    tungstenite::Error::Protocol(_)
                    | tungstenite::Error::HttpFormat(_)
                    | tungstenite::Error::Url(_),
                ) => Failure::permanent(code::INVALID_RESPONSE, e.to_string()),
                _ => Failure::from(e.to_string()),
            }
        })?;
    if stopped.load(Ordering::SeqCst) {
        let _ = ws.close(None);
        return Ok(());
    }
    let header = |name: &str| {
        response
            .headers()
            .get(name)
            .and_then(|v| v.to_str().ok())
            .unwrap_or("")
    };
    let release = header("x-agenterm-release-version").trim();
    manager.reporter().send(ui::Event::WebSocketUpgraded {
        status: response.status().as_u16(),
        server_version: (!release.is_empty()).then(|| release.to_owned()),
    });
    protocol::check_version(header("x-agenterm-version"))
        .map_err(|message| Failure::permanent(code::CLIENT_VERSION_INCOMPATIBLE, message))?;
    if header("x-agenterm-client-api") != TERMINAL_API {
        return Err(Failure::permanent(
            code::CLIENT_VERSION_INCOMPATIBLE,
            "server requires a different client API",
        ));
    }
    let temporary_only =
        header(protocol::CONNECTION_MODE_HEADER) == protocol::TEMPORARY_CONNECTION_MODE;
    if (t.temporary_only && !temporary_only) || (temporary_only && !temporary) {
        return Err(Failure::permanent(
            code::TEMPORARY_MODE_REQUIRED,
            ui::tr("connection.mode.temporary.required"),
        ));
    }
    *resume = header("x-agenterm-resume-credential").into();
    let heartbeat = header("x-agenterm-heartbeat") == "1";
    match ws.get_mut() {
        MaybeTlsStream::Plain(s) => s.set_read_timeout(Some(Duration::from_millis(50))),
        MaybeTlsStream::NativeTls(s) => s
            .get_ref()
            .set_read_timeout(Some(Duration::from_millis(50))),
        _ => unreachable!(),
    }
    .map_err(|e| e.to_string())?;
    if !temporary {
        if std::mem::take(register_link)
            && let Err(error) = crate::deeplink::register()
        {
            eprintln!("Agenterm link registration: {error}");
        }
        let _ = crate::storage::remember(&t.address);
    }
    manager.reporter().connected(started.elapsed());
    let (sender, receiver) = mpsc::sync_channel::<(String, Value)>(32);
    let mut pending: HashMap<String, Arc<AtomicBool>> = HashMap::new();
    let mut bootstraps: HashMap<String, Bootstrap> = HashMap::new();
    let temporary_root = temporary.then(|| {
        manager
            .workspace()
            .map(std::path::Path::to_path_buf)
            .unwrap_or_else(std::env::temp_dir)
    });
    let mut last_frame = Instant::now();
    idle.connected();
    let online = Instant::now();
    let result = (|| -> Attempt {
        while !stopped.load(Ordering::SeqCst) {
            let completed: Vec<_> = bootstraps
                .iter()
                .filter(|(_, bootstrap)| bootstrap.is_finished())
                .map(|(id, _)| id.clone())
                .collect();
            for id in completed {
                let diagnostic = bootstraps.remove(&id).unwrap().join();
                idle.p2p_activity(!bootstraps.is_empty());
                ws.send(p2p_done(&id, diagnostic))
                    .map_err(|e| e.to_string())?;
            }
            while let Ok((id, value)) = receiver.try_recv() {
                if let Some(cancel) = pending.remove(&id)
                    && !cancel.load(Ordering::SeqCst)
                {
                    ws.send(Message::Text(value.to_string().into()))
                        .map_err(|e| e.to_string())?;
                }
            }
            if heartbeat && last_frame.elapsed() > Duration::from_secs(60) {
                return Err(Failure {
                    kind: FailureKind::Retry,
                    ..Failure::permanent(code::REQUEST_TIMEOUT, "server heartbeat timed out")
                });
            }
            match ws.read() {
                Ok(message) => {
                    last_frame = Instant::now();
                    match message {
                        Message::Text(text) => {
                            let value: Value = serde_json::from_str(&text).map_err(|e| {
                                Failure::permanent(code::INVALID_RESPONSE, e.to_string())
                            })?;
                            let id = value["id"].as_str().unwrap_or("").to_string();
                            match value["type"].as_str().unwrap_or("") {
                                "api_call" => {
                                    let rejection = if id.is_empty() {
                                        Some(ApiError::new(
                                            code::INVALID_REQUEST,
                                            "missing request ID",
                                        ))
                                    } else if pending.contains_key(&id) {
                                        Some(ApiError::new(
                                            code::DUPLICATE_REQUEST,
                                            "duplicate request ID",
                                        ))
                                    } else if pending.len() >= 32 {
                                        Some(ApiError::new(
                                            code::REQUEST_QUEUE_FULL,
                                            "too many pending requests",
                                        ))
                                    } else {
                                        None
                                    };
                                    if let Some(error) = rejection {
                                        ws.send(Message::Text(
                                            api_failure(&id, error).to_string().into(),
                                        ))
                                        .map_err(|e| e.to_string())?;
                                        continue;
                                    }
                                    let canceled = Arc::new(AtomicBool::new(false));
                                    pending.insert(id.clone(), canceled.clone());
                                    let manager = manager.clone();
                                    let sender = sender.clone();
                                    let request = value["request"].clone();
                                    std::thread::spawn(move || {
                                        let reply = match manager.dispatch(request, &canceled) {
                                            Ok(data) => {
                                                json!({"type":"api_result","id":id,"data":data})
                                            }
                                            Err(error) => api_failure(&id, error),
                                        };
                                        let _ = sender.send((id, reply));
                                    });
                                }
                                "latency" => {
                                    if let Some(ms) = value
                                        .get("latency_ms")
                                        .map_or(Some(0), serde_json::Value::as_u64)
                                    {
                                        manager.reporter().send(ui::Event::Latency(ms));
                                    }
                                }
                                "api_cancel" => {
                                    if let Some(c) = pending.get(&id) {
                                        c.store(true, Ordering::SeqCst);
                                    }
                                }
                                "p2p_start" if !id.is_empty() => {
                                    if bootstraps.contains_key(&id) {
                                        continue;
                                    }
                                    let bootstrap = if !p2p::SUPPORTED {
                                        Err(ApiError::new(
                                            code::CAPABILITY_UNSUPPORTED,
                                            "P2P is unsupported on this client platform or architecture",
                                        ))
                                    } else if bootstraps.len() >= 8 {
                                        Err(ApiError::new(
                                            code::REQUEST_QUEUE_FULL,
                                            "P2P bootstrap worker limit reached",
                                        ))
                                    } else {
                                        serde_json::from_value(value["p2p"].clone())
                                            .map_err(|_| {
                                                ApiError::new(
                                                    code::INVALID_REQUEST,
                                                    "invalid P2P launch parameters",
                                                )
                                            })
                                            .and_then(|launch| {
                                                Bootstrap::start(
                                                    id.clone(),
                                                    launch,
                                                    manager.reporter().clone(),
                                                    temporary_root.clone(),
                                                )
                                                .map_err(|error| {
                                                    let reason = if error.kind()
                                                        == io::ErrorKind::InvalidData
                                                    {
                                                        code::INVALID_REQUEST
                                                    } else {
                                                        code::P2P_BOOTSTRAP_FAILED
                                                    };
                                                    ApiError::new(
                                                        reason,
                                                        format!(
                                                            "starting P2P bootstrap worker: {error}"
                                                        ),
                                                    )
                                                })
                                            })
                                    };
                                    match bootstrap {
                                        Ok(bootstrap) => {
                                            bootstraps.insert(id, bootstrap);
                                            idle.p2p_activity(true);
                                        }
                                        Err(error) => {
                                            ws.send(p2p_done(
                                                &id,
                                                p2p::Diagnostic {
                                                    stage: "remote_launch".into(),
                                                    message: error.message,
                                                    error_code: error.code.into(),
                                                    ..p2p::Diagnostic::default()
                                                },
                                            ))
                                            .map_err(|e| e.to_string())?;
                                        }
                                    }
                                }
                                "p2p_stop" => {
                                    if let Some(bootstrap) = bootstraps.get(&id) {
                                        bootstrap.cancel();
                                    }
                                }
                                _ => {}
                            }
                        }
                        Message::Close(frame) => {
                            let status = frame.as_ref().map(|f| u16::from(f.code)).unwrap_or(1000);
                            let reason = frame.as_ref().map(|f| f.reason.as_str()).unwrap_or("");
                            let _ = ws.flush();
                            if status == 1000 || status == 1001 {
                                return Ok(());
                            }
                            if status == 1008
                                && matches!(reason, "closed by server" | code::CLIENT_CLOSED)
                            {
                                let reporter = manager.reporter();
                                reporter.message(
                                    &protocol::describe_error(
                                        code::CLIENT_CLOSED,
                                        "Closed by server.",
                                    ),
                                    &protocol::describe_error(
                                        code::CLIENT_CLOSED,
                                        "连接已由服务端关闭。",
                                    ),
                                );
                                return Ok(());
                            }
                            let (reason_code, kind) = match status {
                                1002 | 1003 => (code::INVALID_RESPONSE, FailureKind::Permanent),
                                1008 => (code::UNAUTHORIZED, FailureKind::Permanent),
                                _ => (code::CLIENT_DISCONNECTED, FailureKind::Retry),
                            };
                            return Err(Failure {
                                kind,
                                ..Failure::permanent(
                                    reason_code,
                                    format!("server closed connection ({status})"),
                                )
                            });
                        }
                        _ => {
                            ws.flush().map_err(|e| e.to_string())?;
                        }
                    }
                }
                Err(tungstenite::Error::Io(e))
                    if matches!(
                        e.kind(),
                        io::ErrorKind::WouldBlock
                            | io::ErrorKind::TimedOut
                            | io::ErrorKind::Interrupted
                    ) => {}
                Err(
                    e @ tungstenite::Error::Protocol(
                        tungstenite::error::ProtocolError::ResetWithoutClosingHandshake,
                    ),
                ) => {
                    return Err(e.to_string().into());
                }
                Err(
                    e @ (tungstenite::Error::Protocol(_)
                    | tungstenite::Error::Utf8(_)
                    | tungstenite::Error::Capacity(_)),
                ) => {
                    return Err(Failure::permanent(code::INVALID_RESPONSE, e.to_string()));
                }
                Err(e) => return Err(e.to_string().into()),
            }
        }
        Ok(())
    })();
    for canceled in pending.values() {
        canceled.store(true, Ordering::SeqCst);
    }
    let _ = ws.close(None);
    if !bootstraps.is_empty() {
        for bootstrap in bootstraps.values() {
            bootstrap.cancel();
        }
        for bootstrap in bootstraps.into_values() {
            bootstrap.join();
        }
        idle.p2p_activity(false);
    }
    result.map_err(|mut error: Failure| {
        error.online = online.elapsed();
        error
    })
}

fn p2p_done(id: &str, diagnostic: p2p::Diagnostic) -> Message {
    Message::Text(
        json!({"type": "p2p_done", "id": id, "p2p_diagnostic": diagnostic})
            .to_string()
            .into(),
    )
}

fn duration_text(duration: Duration) -> String {
    let seconds = duration.as_secs() + u64::from(duration.subsec_millis() >= 500);
    if seconds >= 3600 {
        format!(
            "{}h{}m{}s",
            seconds / 3600,
            seconds % 3600 / 60,
            seconds % 60
        )
    } else if seconds >= 60 {
        format!("{}m{}s", seconds / 60, seconds % 60)
    } else {
        format!("{seconds}s")
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn chunked() {
        assert_eq!(unchunk(b"2\r\n{}\r\n0\r\n\r\n").unwrap(), b"{}");
        assert!(unchunk(b"ffff\r\nx").is_err());
    }

    #[test]
    fn handshake_distinguishes_connection_limits_from_other_rejections() {
        let mut headers = HeaderMap::new();
        headers.insert("retry-after", "45".parse().unwrap());
        let failure = handshake_failure(429, &headers);
        assert_eq!(failure.kind, FailureKind::Retry);
        assert_eq!(failure.retry_after, 45);

        headers.insert(
            protocol::ERROR_CODE_HEADER,
            code::CONNECTION_LIMIT_REACHED.parse().unwrap(),
        );
        let failure = handshake_failure(429, &headers);
        assert_eq!(failure.kind, FailureKind::ConnectionLimit);
        assert_eq!(failure.retry_after, 45);
        assert_eq!(
            handshake_failure(401, &headers).kind,
            FailureKind::Permanent
        );
    }

    #[test]
    fn invitation_and_websocket_failures_share_version_and_cooldown_details() {
        let mut headers = HeaderMap::new();
        headers.insert("x-agenterm-version", "99.0.0".parse().unwrap());
        let websocket = handshake_failure(426, &headers);
        let invitation = http_failure(
            426,
            |key| (key == "x-agenterm-version").then_some("99.0.0"),
            true,
        );
        assert_eq!(invitation.code, code::CLIENT_VERSION_INCOMPATIBLE);
        assert_eq!(websocket.describe(), invitation.describe());
        assert!(invitation.describe().contains("99.0.0"));

        let date = httpdate::fmt_http_date(SystemTime::now() + Duration::from_secs(45));
        let limited = http_failure(
            429,
            |key| match key {
                protocol::ERROR_CODE_HEADER => Some(code::AUTH_RATE_LIMITED),
                "retry-after" => Some(&date),
                _ => None,
            },
            true,
        );
        assert_eq!(limited.code, code::AUTH_RATE_LIMITED);
        assert!((43..=45).contains(&limited.retry_after));
        assert!(limited.describe().contains("auth_rate_limited"));
    }

    #[test]
    fn idle_timeout_starts_at_first_connection_and_survives_reconnects() {
        let stopped = Arc::new(AtomicBool::new(false));
        let manager = Manager::new(stopped.clone());
        let idle = IdleTracker::new(&manager, &stopped, Some(Duration::from_millis(40)));
        std::thread::sleep(Duration::from_millis(80));
        assert!(!stopped.load(Ordering::SeqCst));
        idle.connected();
        assert!(!stopped.load(Ordering::SeqCst));
        let deadline = Instant::now() + Duration::from_millis(400);
        // Frequent reconnections must not extend the original idle deadline.
        while !stopped.load(Ordering::SeqCst) && Instant::now() < deadline {
            idle.connected();
            std::thread::sleep(Duration::from_millis(5));
        }
        assert!(stopped.load(Ordering::SeqCst));
        drop(idle);
        manager.close();
    }

    #[test]
    fn dropping_idle_tracker_cancels_its_timer() {
        let stopped = Arc::new(AtomicBool::new(false));
        let manager = Manager::new(stopped.clone());
        let idle = IdleTracker::new(&manager, &stopped, Some(Duration::from_millis(40)));
        idle.connected();
        drop(idle);
        std::thread::sleep(Duration::from_millis(80));
        assert!(!stopped.load(Ordering::SeqCst));
        manager.close();
    }
}
