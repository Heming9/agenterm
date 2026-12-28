use super::{AtomicBool, Child, Command, Mutex, Ordering, Process, Result, Spawned, Stdio};

pub struct Job(windows_sys::Win32::Foundation::HANDLE);
unsafe impl Send for Job {}
unsafe impl Sync for Job {}
impl Drop for Job {
    fn drop(&mut self) {
        unsafe {
            windows_sys::Win32::Foundation::CloseHandle(self.0);
        }
    }
}
impl Job {
    pub(crate) fn assign(child: &Child) -> Result<Self> {
        use std::os::windows::io::AsRawHandle;
        use windows_sys::Win32::{Foundation::CloseHandle, System::JobObjects::*};
        unsafe {
            let handle = CreateJobObjectW(std::ptr::null(), std::ptr::null());
            if handle.is_null() {
                return Err(std::io::Error::last_os_error().to_string());
            }
            let mut info: JOBOBJECT_EXTENDED_LIMIT_INFORMATION = std::mem::zeroed();
            info.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE;
            if SetInformationJobObject(
                handle,
                JobObjectExtendedLimitInformation,
                (&info as *const JOBOBJECT_EXTENDED_LIMIT_INFORMATION).cast(),
                std::mem::size_of_val(&info) as u32,
            ) == 0
                || AssignProcessToJobObject(handle, child.as_raw_handle()) == 0
            {
                let err = std::io::Error::last_os_error().to_string();
                CloseHandle(handle);
                return Err(err);
            }
            Ok(Self(handle))
        }
    }
}

pub(in crate::terminal) fn spawn(mut cmd: Command) -> Result<Spawned> {
    use std::os::windows::process::CommandExt;
    let (reader, writer) = std::io::pipe().map_err(|e| e.to_string())?;
    cmd.stdin(Stdio::piped())
        .stdout(Stdio::from(writer.try_clone().map_err(|e| e.to_string())?))
        .stderr(Stdio::from(writer));
    cmd.creation_flags(windows_sys::Win32::System::Threading::CREATE_NO_WINDOW);
    let mut child = cmd.spawn().map_err(|e| e.to_string())?;
    let job = match Job::assign(&child) {
        Ok(j) => j,
        Err(e) => {
            let _ = child.kill();
            let _ = child.wait();
            return Err(e);
        }
    };

    Ok(Spawned {
        process: Process {
            input: Mutex::new(Some(Box::new(
                child.stdin.take().ok_or("missing shell stdin")?,
            ))),
            child: Mutex::new(child),
            job,
            stopping: AtomicBool::new(false),
        },
        output: Box::new(reader),
    })
}

impl Process {
    pub(in crate::terminal) fn control(&self, action: &str) -> Result<()> {
        if action != "eof" {
            return Err("unsupported session control".into());
        }
        self.input.lock().unwrap().take();
        Ok(())
    }

    pub(in crate::terminal) fn stop(&self) {
        self.stopping.store(true, Ordering::SeqCst);
        unsafe {
            windows_sys::Win32::System::JobObjects::TerminateJobObject(self.job.0, 1);
        }
    }
}
