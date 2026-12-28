//! Own the OS resources for a terminal independently of the interpreter.
#[cfg(unix)]
mod unix;
#[cfg(unix)]
pub(super) use unix::spawn;
#[cfg(windows)]
mod windows;
use super::Result;
use std::{
    io::{Read, Write},
    process::{Child, Command, Stdio},
    sync::{
        Mutex,
        atomic::{AtomicBool, Ordering},
    },
    time::Duration,
};
#[cfg(windows)]
pub(crate) use windows::Job;
#[cfg(windows)]
pub(super) use windows::spawn;

pub(super) struct Spawned {
    pub process: Process,
    pub output: Box<dyn Read + Send>,
}

pub(super) struct Process {
    input: Mutex<Option<Box<dyn Write + Send>>>,
    child: Mutex<Child>,
    stopping: AtomicBool,
    #[cfg(unix)]
    pty: std::fs::File,
    #[cfg(windows)]
    job: Job,
}

impl Process {
    pub(super) fn wait(&self) -> i32 {
        let code = loop {
            let result = self.child.lock().unwrap().try_wait();
            match result {
                Ok(Some(s)) => break s.code().unwrap_or(-1),
                Ok(None) => std::thread::sleep(Duration::from_millis(10)),
                Err(_) => break -1,
            }
        };
        self.stopping.store(true, Ordering::SeqCst);
        // Descendants can keep the Windows output pipe open after the shell exits.
        #[cfg(windows)]
        self.stop();
        code
    }

    pub(super) fn write(&self, bytes: &[u8]) -> Result<()> {
        let mut input = self.input.lock().unwrap();
        let input = input.as_mut().ok_or("session input is closed")?;
        let mut rest = bytes;
        while !rest.is_empty() {
            match input.write(rest) {
                Ok(0) => return Err("session input is closed".into()),
                Ok(n) => rest = &rest[n..],
                Err(e)
                    if matches!(
                        e.kind(),
                        std::io::ErrorKind::WouldBlock | std::io::ErrorKind::Interrupted
                    ) =>
                {
                    if self.stopping.load(Ordering::SeqCst) {
                        return Err("session is stopping".into());
                    }
                    std::thread::sleep(Duration::from_millis(5));
                }
                Err(e) => return Err(e.to_string()),
            }
        }
        input.flush().map_err(|e| e.to_string())
    }
}
