mod identity;
mod process;
mod session;
mod shell;
#[cfg(test)]
mod tests;

use crate::{
    protocol::{Result, error_code as code},
    ui,
};
#[cfg(windows)]
pub(crate) use identity::system_executable;
pub(crate) use identity::{hostname, username};
#[cfg(windows)]
pub(crate) use process::Job;
use serde::Deserialize;
use serde_json::{Value, json};
use shell::Shell;
#[cfg(windows)]
pub(crate) use shell::supported_shells;
use std::{
    collections::{BTreeMap, HashMap},
    fs,
    path::{Path, PathBuf},
    sync::{
        Arc, Condvar, Mutex,
        atomic::{AtomicBool, Ordering},
    },
    time::{Duration, Instant},
};

const CAPACITY: usize = 1 << 20;

#[derive(Debug)]
pub struct ApiError {
    pub code: &'static str,
    pub message: String,
}

impl ApiError {
    pub fn new(code: &'static str, message: impl Into<String>) -> Self {
        Self {
            code,
            message: message.into(),
        }
    }
}

impl From<String> for ApiError {
    fn from(message: String) -> Self {
        Self::new(code::CLIENT_OPERATION_FAILED, message)
    }
}

type ApiResult<T> = std::result::Result<T, ApiError>;

pub fn default_shell() -> String {
    Shell::platform_default().name().to_owned()
}

pub fn random(n: usize) -> Result<String> {
    let mut b = vec![0; n];
    getrandom::fill(&mut b).map_err(|e| e.to_string())?;
    Ok(b.iter().map(|b| format!("{b:02x}")).collect())
}

#[derive(Clone)]
pub struct Manager {
    inner: Arc<ManagerInner>,
}
struct ManagerInner {
    sessions: Mutex<BTreeMap<String, Arc<Terminal>>>,
    stopped: Arc<AtomicBool>,
    closed: AtomicBool,
    activity: Arc<Mutex<Instant>>,
    reporter: ui::Reporter,
    temporary: bool,
    workspace: Option<PathBuf>,
}
struct Terminal {
    id: String,
    state: Mutex<State>,
    changed: Condvar,
    process: process::Process,
    shell: Shell,
    directory: PathBuf,
    marker: Vec<u8>,
    activity: Arc<Mutex<Instant>>,
    exited: AtomicBool,
    reporter: ui::Reporter,
}
struct State {
    ready: bool,
    submitted: bool,
    active: bool,
    closed: bool,
    stopping: bool,
    retained: bool,
    command: String,
    command_id: String,
    code: Option<i32>,
    error: Option<ApiError>,
    shell_code: i32,
    output: Vec<u8>,
    offset: u64,
    started: Instant,
    ended: Option<Instant>,
    retention_deadline: Instant,
}
impl State {
    fn status(&self) -> &'static str {
        if self.closed {
            "closed"
        } else if !self.active && self.retained && !self.stopping {
            "idle"
        } else {
            "running"
        }
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request {
    method: String,
    params: Value,
}
#[derive(Default, Deserialize)]
#[serde(deny_unknown_fields)]
struct Setup {
    shell: Option<shell::Selection>,
    #[serde(default)]
    session_id: String,
    #[serde(default)]
    cwd: String,
    #[serde(default)]
    env: HashMap<String, String>,
}
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Execute {
    command: String,
    #[serde(default)]
    session_id: String,
    setup: Option<Setup>,
    wait_ms: Option<u64>,
}
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ReadRequest {
    session_id: String,
    #[serde(default)]
    command_id: String,
    #[serde(default)]
    cursor: u64,
    #[serde(default)]
    wait_ms: u64,
    max_bytes: Option<usize>,
}
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Control {
    session_id: String,
    action: String,
    input: Option<String>,
    wait_ms: Option<u64>,
}
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Empty {}

fn parse<T: serde::de::DeserializeOwned>(v: Value) -> ApiResult<T> {
    serde_json::from_value(v).map_err(|e| ApiError::new(code::INVALID_REQUEST, e.to_string()))
}
fn valid_id(s: &str) -> ApiResult<()> {
    if !s.is_empty()
        && (s.trim().is_empty() || s.chars().count() > 64 || s.chars().any(char::is_control))
    {
        return Err(ApiError::new(
            code::INVALID_REQUEST,
            "invalid session_id: use 1–64 printable characters",
        ));
    }
    Ok(())
}
fn wait_ms(n: u64) -> ApiResult<Duration> {
    if n > 20000 {
        Err(ApiError::new(
            code::INVALID_REQUEST,
            "wait_ms must be between 0 and 20000",
        ))
    } else {
        Ok(Duration::from_millis(n))
    }
}

impl Manager {
    #[cfg(test)]
    pub fn new(stopped: Arc<AtomicBool>) -> Self {
        Self::with_reporter(stopped, ui::Reporter::default(), false, None)
    }
    pub fn reporter(&self) -> &ui::Reporter {
        &self.inner.reporter
    }
    pub fn temporary(&self) -> bool {
        self.inner.temporary
    }
    pub fn workspace(&self) -> Option<&Path> {
        self.inner.workspace.as_deref()
    }
    pub fn with_reporter(
        stopped: Arc<AtomicBool>,
        reporter: ui::Reporter,
        temporary: bool,
        workspace: Option<PathBuf>,
    ) -> Self {
        Self {
            inner: Arc::new(ManagerInner {
                sessions: Mutex::new(BTreeMap::new()),
                stopped,
                reporter,
                temporary,
                workspace,
                closed: AtomicBool::new(false),
                activity: Arc::new(Mutex::new(Instant::now())),
            }),
        }
    }
    pub fn touch(&self) {
        *self.inner.activity.lock().unwrap() = Instant::now();
    }
    pub fn idle_for(&self) -> Duration {
        if self
            .inner
            .sessions
            .lock()
            .unwrap()
            .values()
            .any(|t| t.state.lock().unwrap().active)
        {
            return Duration::ZERO;
        }
        self.inner.activity.lock().unwrap().elapsed()
    }
    fn canceled(&self, cancel: &AtomicBool) -> bool {
        cancel.load(Ordering::SeqCst)
            || self.inner.stopped.load(Ordering::SeqCst)
            || self.inner.closed.load(Ordering::SeqCst)
    }
    pub fn dispatch(&self, value: Value, cancel: &AtomicBool) -> ApiResult<Value> {
        if self.canceled(cancel) {
            return Err(ApiError::new(code::REQUEST_CANCELED, "request canceled"));
        }
        let r: Request = parse(value)?;
        match r.method.as_str() {
            "execute" => self.execute(parse(r.params)?, cancel),
            "read" => self.read(parse(r.params)?, cancel),
            "control" => self.control(parse(r.params)?, cancel),
            "list" => {
                let _: Empty = parse(r.params)?;
                self.list()
            }
            _ => Err(ApiError::new(
                code::CAPABILITY_UNSUPPORTED,
                format!("unknown client API method: {}", r.method),
            )),
        }
    }
    fn prune(sessions: &mut BTreeMap<String, Arc<Terminal>>) {
        let mut closed: Vec<_> = sessions
            .iter()
            .filter_map(|(id, t)| t.state.lock().unwrap().ended.map(|e| (id.clone(), e)))
            .collect();
        closed.sort_by_key(|(_, e)| *e);
        let count = closed.len();
        for (i, (id, e)) in closed.into_iter().enumerate() {
            if i < count.saturating_sub(10) || e.elapsed() > Duration::from_secs(1800) {
                sessions.remove(&id);
            }
        }
    }
    fn lookup(&self, id: &str) -> ApiResult<Arc<Terminal>> {
        if id.is_empty() {
            return Err(ApiError::new(
                code::INVALID_REQUEST,
                "session_id is required",
            ));
        }
        valid_id(id)?;
        let mut sessions = self.inner.sessions.lock().unwrap();
        Self::prune(&mut sessions);
        sessions
            .get(id)
            .cloned()
            .ok_or_else(|| ApiError::new(code::SESSION_NOT_FOUND, "unknown session"))
    }
    fn execute(&self, a: Execute, cancel: &AtomicBool) -> ApiResult<Value> {
        if a.command.trim().is_empty() {
            return Err(ApiError::new(code::INVALID_REQUEST, "command is required"));
        }
        valid_id(&a.session_id)?;
        let wait = wait_ms(a.wait_ms.unwrap_or(10000))?;
        let deadline = Instant::now() + wait;
        if let Some(setup) = &a.setup {
            valid_id(&setup.session_id)?;
            if !a.session_id.is_empty() {
                return Err(ApiError::new(
                    code::INVALID_REQUEST,
                    "setup and session_id cannot be combined",
                ));
            }
            if setup.cwd.contains('\0')
                || setup
                    .env
                    .iter()
                    .any(|(k, v)| k.is_empty() || k.contains(['=', '\0']) || v.contains('\0'))
            {
                return Err(ApiError::new(
                    code::INVALID_REQUEST,
                    "invalid cwd or environment",
                ));
            }
        }
        let mut sessions = self.inner.sessions.lock().unwrap();
        Self::prune(&mut sessions);
        // Close races cannot admit a terminal after shutdown's cleanup pass.
        if self.inner.closed.load(Ordering::SeqCst) {
            return Err(ApiError::new(
                code::CLIENT_DISCONNECTED,
                "client is shutting down",
            ));
        }
        let mut id = a
            .setup
            .as_ref()
            .map(|s| s.session_id.clone())
            .unwrap_or_else(|| a.session_id.clone());
        if !a.session_id.is_empty()
            && sessions
                .get(&id)
                .is_some_and(|t| t.state.lock().unwrap().closed)
        {
            return Err(ApiError::new(code::SESSION_CLOSED, "session already ended"));
        }
        let t = if let Some(t) = sessions
            .get(&id)
            .filter(|t| !t.state.lock().unwrap().closed)
        {
            if a.setup.is_some() {
                return Err(ApiError::new(
                    code::SESSION_EXISTS,
                    "session already exists",
                ));
            }
            t.clone()
        } else {
            if !a.session_id.is_empty() {
                return Err(ApiError::new(code::SESSION_NOT_FOUND, "unknown session"));
            }
            if sessions
                .values()
                .filter(|t| !t.state.lock().unwrap().closed)
                .count()
                >= 10
            {
                return Err(ApiError::new(
                    code::SESSION_LIMIT_REACHED,
                    "session limit reached; try again later",
                ));
            }
            if id.is_empty() {
                loop {
                    id = random(3)?;
                    if !sessions.contains_key(&id) {
                        break;
                    }
                }
            }
            let setup = a.setup.as_ref();
            let retained = setup.is_some_and(|s| !s.session_id.is_empty()) || wait.is_zero();
            let t = Terminal::spawn(id.clone(), setup, retained, deadline, &self.inner)?;
            sessions.insert(id.clone(), t.clone());
            t
        };
        let command_id = loop {
            let candidate = random(4)?;
            if sessions
                .values()
                .all(|s| s.state.lock().unwrap().command_id != candidate)
            {
                break candidate;
            }
        };
        let mut state = t.state.lock().unwrap();
        if state.closed {
            return Err(ApiError::new(code::SESSION_CLOSED, "session already ended"));
        }
        if state.active || state.stopping {
            return Err(ApiError::new(
                code::SESSION_BUSY,
                "session is busy or stopping",
            ));
        }
        state.active = true;
        state.submitted = false;
        state.command = a.command.clone();
        state.command_id = command_id;
        state.code = None;
        state.error = None;
        let command_id = state.command_id.clone();
        let cursor = state.offset + state.output.len() as u64;
        self.inner.reporter.started(&command_id, &a.command);
        drop(state);
        drop(sessions);
        self.touch();
        let worker = t.clone();
        std::thread::spawn(move || {
            if let Err(e) = worker.submit(&a.command) {
                let mut state = worker.state.lock().unwrap();
                worker
                    .reporter
                    .output(&state.command_id, format!("[Agenterm] {e}\n").as_bytes());
                state.error = Some(e.into());
                drop(state);
                worker.stop();
            }
        });
        let mut state = t.state.lock().unwrap();
        loop {
            let now = Instant::now();
            if !state.retained && now >= state.retention_deadline && !state.closed {
                state.retained = true;
            }
            let finished = if state.retained {
                !state.active
            } else {
                state.closed
            };
            if finished || now >= deadline {
                break;
            }
            if self.canceled(cancel) {
                return Err(ApiError::new(code::REQUEST_CANCELED, "request canceled"));
            }
            state = t
                .changed
                .wait_timeout(
                    state,
                    Duration::from_millis(20).min(deadline.saturating_duration_since(now)),
                )
                .unwrap()
                .0;
        }
        if !state.retained && Instant::now() >= deadline && !state.closed {
            state.retained = true;
        }
        let mut result = t.snapshot(&state, cursor, 16384, &command_id)?;
        if !state.retained
            && state.closed
            && result["has_more"] == false
            && result.get("truncated").is_none()
        {
            result.as_object_mut().unwrap().remove("session_id");
        }
        Ok(result)
    }
    fn read(&self, a: ReadRequest, cancel: &AtomicBool) -> ApiResult<Value> {
        let wait = wait_ms(a.wait_ms)?;
        let limit = a.max_bytes.unwrap_or(16384);
        if !(4..=65536).contains(&limit) {
            return Err(ApiError::new(
                code::INVALID_REQUEST,
                "max_bytes must be between 4 and 65536",
            ));
        }
        let t = self.lookup(&a.session_id)?;
        let deadline = Instant::now() + wait;
        let mut state = t.state.lock().unwrap();
        loop {
            if self.canceled(cancel) {
                return Err(ApiError::new(code::REQUEST_CANCELED, "request canceled"));
            }
            if !a.command_id.is_empty() && a.command_id != state.command_id {
                return Err(ApiError::new(
                    code::SESSION_COMMAND_CHANGED,
                    "session command changed",
                ));
            }
            if a.cursor > state.offset + state.output.len() as u64 {
                return Err(ApiError::new(
                    code::INVALID_CURSOR,
                    "cursor is beyond available output",
                ));
            }
            if a.cursor < state.offset + state.output.len() as u64
                || !state.active
                || state.closed
                || Instant::now() >= deadline
            {
                return t.snapshot(&state, a.cursor, limit, &a.command_id);
            }
            state = t
                .changed
                .wait_timeout(state, Duration::from_millis(20))
                .unwrap()
                .0;
        }
    }
    fn list(&self) -> ApiResult<Value> {
        let mut sessions = self.inner.sessions.lock().unwrap();
        Self::prune(&mut sessions);
        let mut items = vec![];
        for t in sessions.values() {
            let state = t.state.lock().unwrap();
            let command = if state.command.chars().count() > 160 {
                state.command.chars().take(157).collect::<String>() + "..."
            } else {
                state.command.clone()
            };
            let mut info = json!({"session_id":t.id,"shell":t.shell.name(),"command_id":state.command_id,"command":command,"status":state.status()});
            if let Some(code) = state.code {
                info["exit_code"] = json!(code);
            }
            items.push((state.started, info));
        }
        items.sort_by_key(|(time, _)| *time);
        Ok(json!({"sessions":items.into_iter().map(|(_,v)|v).collect::<Vec<_>>()}))
    }
    fn control(&self, a: Control, cancel: &AtomicBool) -> ApiResult<Value> {
        if a.session_id.is_empty() {
            return Err(ApiError::new(
                code::INVALID_REQUEST,
                "session_id is required",
            ));
        }
        let wait = wait_ms(a.wait_ms.unwrap_or(1000))?;
        if (a.action == "input" && (a.input.is_none() || a.wait_ms.is_some()))
            || (a.action != "input" && a.input.is_some())
            || (a.action != "stop" && a.wait_ms.is_some())
        {
            return Err(ApiError::new(
                code::INVALID_REQUEST,
                "invalid control arguments",
            ));
        }
        let t = self.lookup(&a.session_id)?;
        if cfg!(windows) && a.action == "interrupt" {
            return Err(ApiError::new(
                code::CAPABILITY_UNSUPPORTED,
                "unsupported session control",
            ));
        }
        match a.action.as_str() {
            "stop" => {
                self.touch();
                t.stop();
                let deadline = Instant::now() + wait;
                let mut state = t.state.lock().unwrap();
                while !state.closed && Instant::now() < deadline && !self.canceled(cancel) {
                    state = t
                        .changed
                        .wait_timeout(state, Duration::from_millis(20))
                        .unwrap()
                        .0;
                }
                Ok(if state.closed {
                    json!({"status":"closed","exit_code":state.shell_code})
                } else {
                    json!({"status":"running"})
                })
            }
            "input" | "interrupt" | "eof" => {
                {
                    let mut state = t.state.lock().unwrap();
                    while !state.submitted && !state.closed && !self.canceled(cancel) {
                        state = t
                            .changed
                            .wait_timeout(state, Duration::from_millis(20))
                            .unwrap()
                            .0;
                    }
                    if self.canceled(cancel) {
                        return Err(ApiError::new(code::REQUEST_CANCELED, "request canceled"));
                    }
                    if state.closed {
                        return Err(ApiError::new(code::SESSION_CLOSED, "session already ended"));
                    }
                    if !state.active {
                        return Err(ApiError::new(
                            code::NO_COMMAND_RUNNING,
                            "no command is running",
                        ));
                    }
                }
                self.touch();
                if a.action == "input" {
                    t.process.write(a.input.unwrap().as_bytes())?;
                } else {
                    t.process.control(&a.action)?;
                }
                Ok(json!({"ok":true}))
            }
            _ => Err(ApiError::new(
                code::CAPABILITY_UNSUPPORTED,
                "unsupported session control",
            )),
        }
    }
    pub fn close(&self) {
        self.inner.closed.store(true, Ordering::SeqCst);
        let sessions: Vec<_> = self
            .inner
            .sessions
            .lock()
            .unwrap()
            .values()
            .cloned()
            .collect();
        for t in &sessions {
            t.stop();
        }
        let deadline = Instant::now() + Duration::from_secs(3);
        while sessions.iter().any(|t| !t.state.lock().unwrap().closed) && Instant::now() < deadline
        {
            std::thread::sleep(Duration::from_millis(10));
        }
    }
}
