use super::*;
use std::io::Read;

impl Terminal {
    pub(super) fn spawn(
        id: String,
        setup: Option<&Setup>,
        retained: bool,
        deadline: Instant,
        manager: &ManagerInner,
    ) -> ApiResult<Arc<Self>> {
        let shell = Shell::select(setup.and_then(|s| s.shell))?;
        let marker = shell.marker()?;
        let default_root = std::env::temp_dir();
        let directory = manager
            .workspace
            .as_deref()
            .unwrap_or(&default_root)
            .join(format!(
                "agenterm-rust-{}-{}",
                std::process::id(),
                random(12)?
            ));
        crate::storage::private_dir(&directory)?;
        let spawned = match shell.spawn(setup, &marker, &directory, manager.temporary) {
            Ok(p) => p,
            Err(e) => {
                let _ = fs::remove_dir_all(&directory);
                return Err(e.into());
            }
        };
        let t = Arc::new(Self {
            id,
            state: Mutex::new(State {
                ready: false,
                submitted: false,
                active: false,
                closed: false,
                stopping: false,
                retained,
                command: String::new(),
                command_id: String::new(),
                code: None,
                error: None,
                shell_code: 0,
                output: vec![],
                offset: 0,
                started: Instant::now(),
                ended: None,
                retention_deadline: deadline,
            }),
            changed: Condvar::new(),
            process: spawned.process,
            shell,
            directory,
            marker,
            activity: manager.activity.clone(),
            reporter: manager.reporter.clone(),
            exited: AtomicBool::new(false),
        });
        let reader = t.clone();
        std::thread::spawn(move || reader.read_output(spawned.output));
        let waiter = t.clone();
        std::thread::spawn(move || {
            let code = waiter.process.wait();
            waiter.state.lock().unwrap().shell_code = code;
            waiter.exited.store(true, Ordering::SeqCst);
            // A nonblocking PTY reader drains queued bytes before finalizing.
        });
        Ok(t)
    }
    pub(super) fn submit(&self, command: &str) -> Result<()> {
        let mut state = self.state.lock().unwrap();
        let deadline = Instant::now() + Duration::from_secs(10);
        while !state.ready && !state.closed && Instant::now() < deadline {
            state = self
                .changed
                .wait_timeout(state, Duration::from_millis(20))
                .unwrap()
                .0;
        }
        if !state.ready || state.closed {
            return Err("shell did not become ready".into());
        }
        drop(state);
        let submission = self.shell.submit(&self.directory, command)?;
        self.process.write(&submission)?;
        self.state.lock().unwrap().submitted = true;
        self.changed.notify_all();
        Ok(())
    }
    pub(super) fn stop(&self) {
        {
            let mut s = self.state.lock().unwrap();
            if s.closed {
                return;
            }
            s.stopping = true;
        }
        self.process.stop();
        self.changed.notify_all();
    }
    fn append(&self, bytes: &[u8]) {
        if bytes.is_empty() {
            return;
        }
        let mut state = self.state.lock().unwrap();
        state.output.extend_from_slice(bytes);
        if state.output.len() > CAPACITY {
            let mut n = state.output.len() - CAPACITY;
            while n < state.output.len() && (state.output[n] & 0xc0) == 0x80 {
                n += 1;
            }
            state.output.drain(..n);
            state.offset += n as u64;
        }
        self.changed.notify_all();
        self.reporter.output(&state.command_id, bytes);
        drop(state);
    }
    fn prompt(&self, code: i32) {
        let mut state = self.state.lock().unwrap();
        if !state.ready {
            state.ready = true;
            self.changed.notify_all();
            return;
        }
        if !state.active {
            return;
        }
        state.active = false;
        state.code = Some(code);
        if Instant::now() >= state.retention_deadline {
            state.retained = true;
        }
        let close = !state.retained;
        *self.activity.lock().unwrap() = Instant::now();
        self.changed.notify_all();
        self.reporter.finished(&state.command_id, code);
        drop(state);
        if close {
            self.stop();
        }
    }
    fn read_output(&self, mut output: Box<dyn Read + Send>) {
        let mut pending = vec![];
        let mut utf8 = vec![];
        let mut block = [0; 8192];
        loop {
            match output.read(&mut block) {
                Ok(0) => break,
                Ok(n) => {
                    utf8.extend_from_slice(&block[..n]);
                    // Preserve incomplete UTF-8 sequences across OS reads.
                    let (valid, left) = match std::str::from_utf8(&utf8) {
                        Ok(_) => (utf8.len(), 0),
                        Err(e) if e.error_len().is_none() => {
                            (e.valid_up_to(), utf8.len() - e.valid_up_to())
                        }
                        Err(_) => (utf8.len(), 0),
                    };
                    let converted = String::from_utf8_lossy(&utf8[..valid]);
                    pending.extend_from_slice(converted.as_bytes());
                    if left > 0 {
                        utf8.drain(..valid);
                    } else {
                        utf8.clear();
                    }
                    self.parse_output(&mut pending);
                }
                Err(e)
                    if matches!(
                        e.kind(),
                        std::io::ErrorKind::WouldBlock | std::io::ErrorKind::Interrupted
                    ) =>
                {
                    if self.exited.load(Ordering::SeqCst) {
                        break;
                    }
                    std::thread::sleep(Duration::from_millis(5));
                }
                Err(_) => break,
            }
        }
        self.append(&pending);
        if !utf8.is_empty() {
            self.append(String::from_utf8_lossy(&utf8).as_bytes());
        }
        while !self.exited.load(Ordering::SeqCst) {
            std::thread::sleep(Duration::from_millis(5));
        }
        let mut state = self.state.lock().unwrap();
        let interrupted = state.active && state.code.is_none();
        state.closed = true;
        state.active = false;
        if state.code.is_none() {
            state.code = Some(state.shell_code);
        }
        state.ended = Some(Instant::now());
        *self.activity.lock().unwrap() = Instant::now();
        self.changed.notify_all();
        if interrupted {
            self.reporter.finished(&state.command_id, state.shell_code);
        }
        drop(state);
        let _ = fs::remove_dir_all(&self.directory);
    }
    fn parse_output(&self, pending: &mut Vec<u8>) {
        loop {
            if let Some(at) = pending
                .windows(self.marker.len())
                .position(|w| w == self.marker)
            {
                if at > 0 {
                    self.append(&pending[..at]);
                    pending.drain(..at);
                }
                let rest = &pending[self.marker.len()..];
                let Some(end) = rest.iter().position(|b| *b == 31) else {
                    if rest.len() > 16 {
                        self.append(&pending[..1]);
                        pending.remove(0);
                        continue;
                    }
                    break;
                };
                let code = std::str::from_utf8(&rest[..end])
                    .ok()
                    .and_then(|s| s.parse::<i32>().ok());
                if let Some(code) = code {
                    pending.drain(..self.marker.len() + end + 1);
                    self.prompt(code);
                } else {
                    self.append(&pending[..1]);
                    pending.remove(0);
                }
            } else {
                let keep = (1..self.marker.len().min(pending.len() + 1))
                    .rev()
                    .find(|n| pending.ends_with(&self.marker[..*n]))
                    .unwrap_or(0);
                let n = pending.len() - keep;
                self.append(&pending[..n]);
                pending.drain(..n);
                break;
            }
        }
    }
    pub(super) fn snapshot(
        &self,
        s: &State,
        cursor: u64,
        limit: usize,
        pin: &str,
    ) -> ApiResult<Value> {
        if !pin.is_empty() && pin != s.command_id {
            return Err(ApiError::new(
                code::SESSION_COMMAND_CHANGED,
                "session command changed",
            ));
        }
        let total = s.offset + s.output.len() as u64;
        if cursor > total {
            return Err(ApiError::new(
                code::INVALID_CURSOR,
                "cursor is beyond available output",
            ));
        }
        let begin = cursor.max(s.offset);
        let start = (begin - s.offset) as usize;
        if start < s.output.len() && (s.output[start] & 0xc0) == 0x80 {
            return Err(ApiError::new(
                code::INVALID_CURSOR,
                "cursor is not a UTF-8 boundary",
            ));
        }
        let mut end = (start + limit).min(s.output.len());
        while end < s.output.len() && (s.output[end] & 0xc0) == 0x80 {
            end -= 1;
        }
        let mut result = json!({"session_id":self.id,"command_id":s.command_id,"status":s.status(),"output":String::from_utf8_lossy(&s.output[start..end]),"next_cursor":s.offset+end as u64,"has_more":end<s.output.len()});
        if let Some(code) = s.code {
            result["exit_code"] = json!(code);
        }
        if let Some(error) = &s.error {
            result["error"] = json!(error.message);
            result["error_code"] = json!(error.code);
        }
        if cursor < s.offset {
            result["truncated"] = json!(true);
        }
        Ok(result)
    }
}
