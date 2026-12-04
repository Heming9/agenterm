use crate::ui::{Event, Reporter, reporter_timestamp};
use serde::{Deserialize, Serialize};
use std::{
    fs,
    io::{self, Read},
    path::{Path, PathBuf},
    process::{Child, Command, ExitStatus, Stdio},
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    },
    thread::{self, JoinHandle},
    time::{Duration, Instant},
};

pub const SUPPORTED: bool = cfg!(any(
    target_os = "macos",
    target_os = "linux",
    target_os = "windows"
)) && cfg!(any(target_arch = "aarch64", target_arch = "x86_64"));

const CONFIG: &str = "AGENTERM_P2P_CONFIG_B64";
const POLL: Duration = Duration::from_millis(25);
const STOP_TIMEOUT: Duration = Duration::from_secs(3);
const OUTPUT_READS_PER_POLL: usize = 4;
const FINAL_OUTPUT_READS: usize = 16;

#[derive(Deserialize)]
pub struct Launch {
    script: String,
    stop_script: String,
    #[serde(rename = "config_base64")]
    config_b64: String,
}

pub struct Bootstrap {
    canceled: Arc<AtomicBool>,
    worker: JoinHandle<Diagnostic>,
}

#[derive(Default, Serialize)]
pub struct Diagnostic {
    pub stage: String,
    pub message: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub error_code: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub exit_code: Option<i32>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub output_tail: String,
    pub output_truncated: bool,
}

struct Capture {
    stage: String,
    tail: Vec<u8>,
    truncated: bool,
    error_code: String,
    secrets: Vec<String>,
}

impl Capture {
    fn new(config: &str) -> Self {
        use base64::{Engine, engine::general_purpose::STANDARD};
        let mut secrets = vec![config.to_owned()];
        if let Ok(bytes) = STANDARD.decode(config) {
            if let Ok(value) = serde_json::from_slice::<serde_json::Value>(&bytes)
                && let Some(token) = value["token"].as_str()
            {
                secrets.push(token.to_owned());
            }
            secrets.push(String::from_utf8_lossy(&bytes).into_owned());
        }
        Self {
            stage: "prepare_workspace".into(),
            tail: Vec::new(),
            truncated: false,
            error_code: String::new(),
            secrets,
        }
    }

    fn push(&mut self, data: &[u8]) {
        self.tail.extend_from_slice(data);
        for line in String::from_utf8_lossy(&self.tail).lines() {
            if line.starts_with('{')
                && let Ok(event) = serde_json::from_str::<serde_json::Value>(line)
                && event["event"] == "connection_failed"
                && let Some(code) = event["error_code"].as_str()
                && !code.is_empty()
                && code.len() <= 64
                && code
                    .bytes()
                    .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_')
            {
                self.error_code = code.to_owned();
            }
            if let Some(stage) = line.trim().strip_prefix("AGENTERM_P2P_STAGE=")
                && matches!(
                    stage,
                    "detect_platform"
                        | "prepare_cache"
                        | "download"
                        | "verify_archive"
                        | "extract"
                        | "verify_binary"
                        | "remote_launch"
                        | "remote_registration"
                )
            {
                self.stage = stage.to_owned();
            }
        }
        if self.tail.len() > 16 * 1024 {
            // Drop the boundary line too, so truncation cannot leave half of
            // a credential that would no longer match the redactor.
            let start = self.tail.len() - 16 * 1024;
            let cut = self.tail[start..]
                .iter()
                .position(|b| *b == b'\n')
                .map_or(self.tail.len(), |end| start + end + 1);
            self.tail.drain(..cut);
            self.truncated = true;
        }
    }

    fn finish(self, code: i32, message: String) -> Diagnostic {
        let redact = |mut text: String| {
            for secret in &self.secrets {
                if !secret.is_empty() {
                    text = text.replace(secret, "[redacted]");
                }
            }
            text
        };
        Diagnostic {
            stage: self.stage,
            message: redact(message),
            error_code: if code != 0 {
                self.error_code
            } else {
                String::new()
            },
            exit_code: Some(code),
            output_tail: redact(String::from_utf8_lossy(&self.tail).into_owned()),
            output_truncated: self.truncated,
        }
    }
}

impl Bootstrap {
    pub fn start(
        id: String,
        launch: Launch,
        reporter: Reporter,
        temporary_root: Option<PathBuf>,
    ) -> io::Result<Self> {
        if launch.script.is_empty()
            || launch.script.len() > 64 << 10
            || launch.stop_script.is_empty()
            || launch.stop_script.len() > 64 << 10
            || launch.config_b64.is_empty()
            || launch.config_b64.len() > 32 << 10
        {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "invalid P2P bootstrap: script, stop script or negotiation config is empty or exceeds its size limit",
            ));
        }
        let canceled = Arc::new(AtomicBool::new(false));
        let worker_canceled = canceled.clone();
        let worker = thread::Builder::new().spawn(move || {
            let mut capture = Capture::new(&launch.config_b64);
            reporter.p2p(Event::Started {
                id: id.clone(),
                command: "p2p-cli start".into(),
                time: reporter_timestamp(),
            });
            let (code, message) = match run(
                launch,
                &worker_canceled,
                &reporter,
                &id,
                temporary_root.as_deref(),
                &mut capture,
            ) {
                Ok(code) => (
                    code,
                    format!("remote bootstrap exited with code {code}; inspect the output tail"),
                ),
                Err(error) => {
                    reporter.p2p(Event::Output {
                        id: id.clone(),
                        data: format!("P2P bootstrap: {error}\n"),
                    });
                    (-1, error.to_string())
                }
            };
            reporter.p2p(Event::Finished { id, code });
            capture.finish(code, message)
        })?;
        Ok(Self { canceled, worker })
    }

    pub fn cancel(&self) {
        self.canceled.store(true, Ordering::SeqCst);
    }

    pub fn is_finished(&self) -> bool {
        self.worker.is_finished()
    }

    pub fn join(self) -> Diagnostic {
        self.worker.join().unwrap_or_else(|_| Diagnostic {
            stage: "remote_launch".into(),
            message: "P2P bootstrap worker terminated unexpectedly".into(),
            ..Diagnostic::default()
        })
    }
}

struct TemporaryWorkspace(PathBuf);

impl TemporaryWorkspace {
    fn create(root: &Path) -> io::Result<Self> {
        let suffix = crate::terminal::random(12).map_err(io::Error::other)?;
        let path = root.join(format!("agenterm-p2p-{suffix}"));
        #[cfg(unix)]
        {
            use std::os::unix::fs::DirBuilderExt;
            fs::DirBuilder::new().mode(0o700).create(&path)?;
        }
        #[cfg(windows)]
        fs::create_dir(&path)?;
        Ok(Self(path))
    }
}

impl Drop for TemporaryWorkspace {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

fn run(
    launch: Launch,
    canceled: &AtomicBool,
    reporter: &Reporter,
    id: &str,
    temporary_root: Option<&Path>,
    capture: &mut Capture,
) -> io::Result<i32> {
    if canceled.load(Ordering::SeqCst) {
        return Ok(-1);
    }
    let workspace = temporary_root.map(TemporaryWorkspace::create).transpose()?;
    let directory = workspace.as_ref().map(|workspace| workspace.0.as_path());
    capture.stage = "remote_launch".into();
    let (mut reader, writer) = io::pipe()?;
    let mut process = Process::spawn(
        &launch.script,
        Some(&launch.config_b64),
        Stdio::from(writer.try_clone()?),
        Stdio::from(writer),
        directory,
    )?;
    let result = (|| -> io::Result<bool> {
        while !canceled.load(Ordering::SeqCst) {
            drain_output(&mut reader, reporter, id, capture, OUTPUT_READS_PER_POLL);
            if !process.running()? {
                return Ok(true);
            }
            thread::sleep(POLL);
        }
        Ok(false)
    })();
    stop(&launch.stop_script, directory);
    let status = process.finish();
    drain_output(&mut reader, reporter, id, capture, FINAL_OUTPUT_READS);
    if result? {
        Ok(status?.code().unwrap_or(-1))
    } else {
        Ok(-1)
    }
}

fn drain_output(
    reader: &mut io::PipeReader,
    reporter: &Reporter,
    id: &str,
    capture: &mut Capture,
    read_limit: usize,
) {
    // Poll may report a closed pipe as readable. A zero-byte read ends the
    // drain, and a read budget bounds work even if a descendant keeps writing.
    let mut buffer = [0; 4096];
    for _ in 0..read_limit {
        let ready = ready_bytes(reader).min(buffer.len());
        if ready == 0 {
            break;
        }
        match reader.read(&mut buffer[..ready]) {
            Ok(n) if n > 0 => {
                capture.push(&buffer[..n]);
                reporter.p2p(Event::Output {
                    id: id.into(),
                    data: String::from_utf8_lossy(&buffer[..n]).into_owned(),
                });
            }
            _ => break,
        }
    }
}

#[cfg(unix)]
fn ready_bytes(reader: &io::PipeReader) -> usize {
    use std::os::fd::AsRawFd;
    let mut fd = libc::pollfd {
        fd: reader.as_raw_fd(),
        events: libc::POLLIN,
        revents: 0,
    };
    // There is one pipe reader, so POLLIN remains readable until this worker
    // consumes the data or sees EOF.
    if unsafe { libc::poll(&mut fd, 1, 0) } == 1 && fd.revents & libc::POLLIN != 0 {
        4096
    } else {
        0
    }
}

#[cfg(windows)]
fn ready_bytes(reader: &io::PipeReader) -> usize {
    use std::{os::windows::io::AsRawHandle, ptr::null_mut};
    use windows_sys::Win32::System::Pipes::PeekNamedPipe;
    let mut available = 0;
    if unsafe {
        PeekNamedPipe(
            reader.as_raw_handle(),
            null_mut(),
            0,
            null_mut(),
            &mut available,
            null_mut(),
        )
    } == 0
    {
        return 0;
    }
    available as usize
}

fn stop(script: &str, directory: Option<&Path>) {
    let Ok(mut process) = Process::spawn(script, None, Stdio::null(), Stdio::null(), directory)
    else {
        return;
    };
    let deadline = Instant::now() + STOP_TIMEOUT;
    while Instant::now() < deadline {
        if !matches!(process.running(), Ok(true)) {
            return;
        }
        thread::sleep(POLL);
    }
}

struct Process {
    child: Child,
    finished: bool,
    #[cfg(windows)]
    job: Option<crate::terminal::Job>,
}

#[cfg(windows)]
fn powershell_path(path: &Path) -> PathBuf {
    use std::{
        ffi::OsString,
        path::{Component, Prefix},
    };

    let mut components = path.components();
    let Some(Component::Prefix(prefix)) = components.next() else {
        return path.to_owned();
    };
    // canonicalize() returns verbatim paths on Windows. PowerShell 5.1's
    // filesystem provider rejects those in Join-Path and other path cmdlets.
    // Convert only filesystem prefixes, preserving non-Unicode path names.
    let root = match prefix.kind() {
        Prefix::VerbatimDisk(drive) => OsString::from(format!("{}:", char::from(drive))),
        Prefix::VerbatimUNC(server, share) => {
            let mut root = OsString::from(r"\\");
            root.push(server);
            root.push(r"\");
            root.push(share);
            root
        }
        _ => return path.to_owned(),
    };
    let mut ordinary = PathBuf::from(root);
    ordinary.extend(components);
    ordinary
}

impl Process {
    fn spawn(
        script: &str,
        config: Option<&str>,
        stdout: Stdio,
        stderr: Stdio,
        directory: Option<&Path>,
    ) -> io::Result<Self> {
        #[cfg(unix)]
        let mut command = {
            use std::os::unix::process::CommandExt;
            let mut command = Command::new("/bin/sh");
            command
                .args(["-c", script])
                .stdin(Stdio::null())
                .process_group(0);
            command
        };
        #[cfg(windows)]
        let mut command = {
            use std::os::windows::process::CommandExt;
            let mut command = Command::new("powershell.exe");
            // A client launched from pwsh inherits PowerShell 7's module path.
            // Let Windows PowerShell rebuild its own default module search
            // path, otherwise even Get-FileHash can fail to auto-load. This
            // changes only the bootstrap child, for both start and stop.
            command.env_remove("PSModulePath");
            // Feed the script after assigning PowerShell to the Job. This
            // keeps native children contained even when cancellation races
            // with startup and avoids Windows command-line size limits.
            command
                .args([
                    "-NoLogo",
                    "-NoProfile",
                    "-NonInteractive",
                    "-Command",
                    "& ([ScriptBlock]::Create([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String([Console]::In.ReadToEnd()))))",
                ])
                .stdin(Stdio::piped())
                .creation_flags(0x08000000); // CREATE_NO_WINDOW
            command
        };
        command.stdout(stdout).stderr(stderr).env_remove(CONFIG);
        if let Some(config) = config {
            command.env(CONFIG, config);
        }
        if let Some(directory) = directory {
            // Scope both scripts to this workspace using the cache and state
            // locations supported by already deployed bootstrap scripts.
            let cache = if cfg!(windows) {
                "LOCALAPPDATA"
            } else {
                "XDG_CACHE_HOME"
            };
            #[cfg(windows)]
            let shell_directory = powershell_path(directory);
            #[cfg(windows)]
            let directory = shell_directory.as_path();
            command
                .env(cache, directory)
                .env("P2P_CLI_STATE_DIR", directory.join("state"));
        }
        #[allow(unused_mut)]
        let mut child = command.spawn()?;
        #[cfg(windows)]
        {
            use base64::{Engine, engine::general_purpose::STANDARD};
            use std::io::Write;

            let job = match crate::terminal::Job::assign(&child) {
                Ok(job) => job,
                Err(error) => {
                    let _ = child.kill();
                    let _ = child.wait();
                    return Err(io::Error::other(error));
                }
            };
            if let Some(mut stdin) = child.stdin.take() {
                let script = STANDARD.encode(script);
                thread::spawn(move || {
                    let _ = stdin.write_all(script.as_bytes());
                });
            }
            Ok(Self {
                child,
                finished: false,
                job: Some(job),
            })
        }
        #[cfg(unix)]
        Ok(Self {
            child,
            finished: false,
        })
    }

    fn running(&mut self) -> io::Result<bool> {
        #[cfg(any(target_os = "macos", target_os = "linux"))]
        {
            // Observe the exit without reaping the group leader. It remains
            // safe to signal this group if a descendant survives its shell.
            let mut info: libc::siginfo_t = unsafe { std::mem::zeroed() };
            let result = unsafe {
                libc::waitid(
                    libc::P_PID,
                    self.child.id(),
                    &mut info,
                    libc::WEXITED | libc::WNOHANG | libc::WNOWAIT,
                )
            };
            if result == 0 {
                Ok(unsafe { info.si_pid() } == 0)
            } else {
                let error = io::Error::last_os_error();
                if error.kind() == io::ErrorKind::Interrupted {
                    return Ok(true);
                }
                Err(error)
            }
        }
        #[cfg(not(any(target_os = "macos", target_os = "linux")))]
        Ok(self.child.try_wait()?.is_none())
    }

    fn finish(&mut self) -> io::Result<ExitStatus> {
        #[cfg(any(target_os = "macos", target_os = "linux"))]
        {
            unsafe {
                libc::kill(-(self.child.id() as libc::pid_t), libc::SIGKILL);
            }
        }
        #[cfg(windows)]
        drop(self.job.take());
        let _ = self.child.kill();
        let status = self.child.wait();
        self.finished = true;
        status
    }
}

impl Drop for Process {
    fn drop(&mut self) {
        if !self.finished {
            let _ = self.finish();
        }
    }
}

#[cfg(test)]
mod diagnostic_tests {
    use super::*;
    use base64::{Engine, engine::general_purpose::STANDARD};

    #[test]
    fn diagnostic_tracks_split_stages_and_redacts_credentials() {
        let config = r#"{"token":"private-token","session":"test-session"}"#;
        let encoded = STANDARD.encode(config);
        let mut capture = Capture::new(&encoded);
        capture.push(b"AGENTERM_P2P_STAGE=verify_");
        capture.push(b"binary\nGet-FileHash failed: private-");
        capture.push(b"token\n");
        capture.push(encoded.as_bytes());
        let result = capture.finish(1, "failed private-token".into());
        assert_eq!(result.stage, "verify_binary");
        assert_eq!(result.exit_code, Some(1));
        assert!(result.output_tail.contains("Get-FileHash failed"));
        assert!(!result.output_tail.contains("private-token"));
        assert!(!result.output_tail.contains(&encoded));
        assert!(!result.message.contains("private-token"));
    }

    #[test]
    fn diagnostic_bounds_output_and_keeps_the_last_error() {
        let mut capture = Capture::new("");
        capture.push(b"AGENTERM_P2P_STAGE=download\n");
        for _ in 0..1000 {
            capture.push(b"progress output line\n");
        }
        capture.push("\n下载失败\n".as_bytes());
        let result = capture.finish(1, "failed".into());
        assert!(result.output_truncated);
        assert!(result.output_tail.len() <= 16 * 1024);
        assert!(result.output_tail.ends_with("下载失败\n"));
        assert_eq!(result.stage, "download");
    }
}

#[cfg(all(test, windows))]
mod tests {
    use super::*;

    #[test]
    fn powershell_bootstrap_loads_its_own_builtin_modules() {
        let parent_modules = std::env::var_os("PSModulePath");
        let script = r#"
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
$null = Get-FileHash -LiteralPath ([IO.Path]::Combine($PSHOME, 'powershell.exe')) -Algorithm SHA256
foreach ($name in @('Get-FileHash', 'Expand-Archive', 'Get-ExecutionPolicy')) {
    $module = (Get-Command $name -ErrorAction Stop).Module.Path
    if (-not $module.StartsWith($PSHOME, [StringComparison]::OrdinalIgnoreCase)) {
        throw "Wrong module for $name : $module"
    }
}
[Console]::Out.Write('BUILTIN_MODULES_OK')
"#;
        let mut process =
            Process::spawn(script, None, Stdio::piped(), Stdio::piped(), None).unwrap();
        let deadline = Instant::now() + Duration::from_secs(15);
        while process.running().unwrap() {
            assert!(
                Instant::now() < deadline,
                "PowerShell module loading timed out"
            );
            thread::sleep(POLL);
        }
        let mut stdout = Vec::new();
        let mut stderr = Vec::new();
        process
            .child
            .stdout
            .take()
            .unwrap()
            .read_to_end(&mut stdout)
            .unwrap();
        process
            .child
            .stderr
            .take()
            .unwrap()
            .read_to_end(&mut stderr)
            .unwrap();
        assert!(
            process.finish().unwrap().success(),
            "{}",
            String::from_utf8_lossy(&stderr)
        );
        assert_eq!(String::from_utf8_lossy(&stdout), "BUILTIN_MODULES_OK");
        assert_eq!(std::env::var_os("PSModulePath"), parent_modules);
    }

    #[test]
    fn powershell_paths_preserve_disk_unc_and_other_prefixes() {
        for (input, expected) in [
            (
                r"\\?\C:\cache\路径 with spaces",
                r"C:\cache\路径 with spaces",
            ),
            (r"\\?\UNC\server\share\cache", r"\\server\share\cache"),
            (r"C:\cache", r"C:\cache"),
            (r"\\server\share\cache", r"\\server\share\cache"),
            (r"relative\cache", r"relative\cache"),
            (r"\\.\pipe\agenterm", r"\\.\pipe\agenterm"),
            (r"\\?\Volume{test}\cache", r"\\?\Volume{test}\cache"),
        ] {
            assert_eq!(
                powershell_path(Path::new(input)).as_os_str(),
                Path::new(expected).as_os_str()
            );
        }
    }

    #[test]
    fn powershell_can_use_canonicalized_temporary_workspace() {
        let temporary = TemporaryWorkspace::create(&std::env::temp_dir()).unwrap();
        let directory = temporary.0.join("P2P 路径 ' $ space");
        fs::create_dir(&directory).unwrap();
        let canonical = directory.canonicalize().unwrap();
        // installer_workspace() supplies a canonicalized (verbatim) Windows path.
        assert!(canonical.as_os_str().to_string_lossy().starts_with(r"\\?\"));
        for action in ["start", "stop"] {
            let script = format!(
                r#"$ErrorActionPreference = 'Stop'
$cache = Join-Path $env:LOCALAPPDATA 'agenterm\p2p-cli'
$state = Join-Path $env:P2P_CLI_STATE_DIR '{action}.txt'
New-Item -ItemType Directory -Force -Path $cache, $env:P2P_CLI_STATE_DIR | Out-Null
[IO.File]::WriteAllText((Join-Path $cache '{action}.txt'), '{action}')
[IO.File]::WriteAllText($state, '{action}')
"#
            );
            let mut process = Process::spawn(
                &script,
                None,
                Stdio::piped(),
                Stdio::piped(),
                Some(&canonical),
            )
            .unwrap();
            let deadline = Instant::now() + Duration::from_secs(15);
            while process.running().unwrap() {
                assert!(Instant::now() < deadline, "PowerShell bootstrap timed out");
                thread::sleep(POLL);
            }
            let mut stderr = Vec::new();
            process
                .child
                .stderr
                .take()
                .unwrap()
                .read_to_end(&mut stderr)
                .unwrap();
            assert!(
                process.finish().unwrap().success(),
                "{action}: {}",
                String::from_utf8_lossy(&stderr)
            );
            for folder in [directory.join("agenterm/p2p-cli"), directory.join("state")] {
                assert_eq!(
                    fs::read_to_string(folder.join(format!("{action}.txt"))).unwrap(),
                    action
                );
            }
        }
    }
}
